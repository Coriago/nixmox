package installer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"nixmox/internal/daemon"
	"nixmox/internal/localstate"
)

// handoffDir is where the installer's initrd finds preserved files. It copies
// them onto the root file system before anything starts.
const handoffDir = "nixmox-handoff"

const networkDir = "/etc/NetworkManager/system-connections"

// file is one preserved file, by its place in the next system.
type file struct {
	path string // relative to the root of the next system
	mode os.FileMode
	data []byte
}

// handoff collects what makes the next system the same node: daemon state with
// cluster, peers and the running task, SSH host keys and Wi-Fi connections.
func handoff(d *daemon.Daemon, stateDir, sshHostKey string) ([]file, error) {
	st := d.Local.Get()
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return nil, err
	}
	out := []file{{path: path.Join(stateDir, localstate.FileName), mode: 0o600, data: raw}}
	for suffix, mode := range map[string]os.FileMode{"": 0o600, ".pub": 0o644} {
		key, err := os.ReadFile(d.Config.SSHHostKey + suffix)
		if err != nil {
			return nil, fmt.Errorf("preserve SSH host key: %w", err)
		}
		out = append(out, file{path: sshHostKey + suffix, mode: mode, data: key})
	}
	connections, _ := filepath.Glob(networkDir + "/*.nmconnection")
	for _, c := range connections {
		data, err := os.ReadFile(c)
		if err != nil {
			return nil, err
		}
		if bytes.Contains(data, []byte("type=wifi")) {
			out = append(out, file{path: c, mode: 0o600, data: data})
		}
	}
	for i := range out {
		out[i].path = strings.TrimPrefix(path.Clean(out[i].path), "/")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out, nil
}

// place writes preserved files below root.
func place(root string, files []file) error {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	for _, f := range files {
		mode := os.FileMode(0o755)
		if strings.HasPrefix(f.path, "var/lib/") || strings.HasPrefix("/"+f.path, networkDir) {
			mode = 0o700
		}
		if err := dir.MkdirAll(path.Dir(f.path), mode); err != nil {
			return err
		}
		_ = dir.Remove(f.path)
		w, err := dir.OpenFile(f.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, f.mode)
		if err != nil {
			return err
		}
		_, err = w.Write(f.data)
		if err = errors.Join(err, w.Chmod(f.mode), w.Sync(), w.Close()); err != nil {
			return err
		}
	}
	return nil
}

// archive encodes files as a "newc" cpio archive. The kernel unpacks every
// archive appended to an initrd, so preserved files travel in memory only.
func archive(files []file) []byte {
	var out bytes.Buffer
	inode := 1
	pad := func() {
		for out.Len()%4 != 0 {
			out.WriteByte(0)
		}
	}
	entry := func(name string, mode uint32, data []byte) {
		fmt.Fprintf(&out, "070701%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x",
			inode, mode, 0, 0, 1, 0, len(data), 0, 0, 0, 0, len(name)+1, 0)
		inode++
		out.WriteString(name)
		out.WriteByte(0)
		pad()
		out.Write(data)
		pad()
	}
	made := map[string]bool{}
	var dirs func(string)
	dirs = func(d string) {
		if d == "." || made[d] {
			return
		}
		dirs(path.Dir(d))
		made[d] = true
		entry(d, 0o040755, nil)
	}
	for _, f := range files {
		name := path.Join(handoffDir, f.path)
		dirs(path.Dir(name))
		entry(name, 0o100000|uint32(f.mode.Perm()), f.data)
	}
	entry("TRAILER!!!", 0, nil)
	for out.Len()%512 != 0 {
		out.WriteByte(0)
	}
	return out.Bytes()
}

// combined writes the installer's initrd followed by the preserved files.
func combined(target, initrd string, files []file) error {
	in, err := os.Open(initrd)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, in)
	if err == nil {
		_, err = out.Write(make([]byte, (4-n%4)%4))
	}
	if err == nil {
		_, err = out.Write(archive(files))
	}
	return errors.Join(err, out.Sync(), out.Close())
}
