package installer

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The kernel unpacks what combined writes; cpio reads the same format.
func TestCombinedInitrd(t *testing.T) {
	if _, err := exec.LookPath("cpio"); err != nil {
		t.Skip("needs cpio")
	}
	dir := t.TempDir()
	initrd := filepath.Join(dir, "initrd")
	original := []byte("12345") // not a multiple of four
	if err := os.WriteFile(initrd, original, 0o600); err != nil {
		t.Fatal(err)
	}
	files := []file{
		{path: "etc/ssh/key", mode: 0o600, data: []byte("secret")},
		{path: "var/lib/nixmox/state.json", mode: 0o600, data: []byte("{}")},
	}
	target := filepath.Join(dir, "combined")
	if err := combined(target, initrd, files); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(raw, original) || !bytes.HasPrefix(raw[8:], []byte("070701")) {
		t.Fatal("the archive does not start on the next multiple of four")
	}
	out := filepath.Join(dir, "out")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("cpio", "-idm", "--quiet")
	cmd.Dir, cmd.Stdin = out, bytes.NewReader(raw[8:])
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cpio: %v\n%s", err, msg)
	}
	for _, f := range files {
		name := filepath.Join(out, handoffDir, f.path)
		got, err := os.ReadFile(name)
		if err != nil || !bytes.Equal(got, f.data) {
			t.Errorf("%s = %q, %v", f.path, got, err)
		}
		if st, err := os.Stat(name); err == nil && st.Mode().Perm() != f.mode {
			t.Errorf("%s has mode %v", f.path, st.Mode())
		}
	}
}

func TestPlace(t *testing.T) {
	root := t.TempDir()
	files := []file{{path: "etc/ssh/key", mode: 0o600, data: []byte("new")}}
	if err := os.MkdirAll(filepath.Join(root, "etc/ssh"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(outside, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "etc/ssh/key")); err != nil {
		t.Fatal(err)
	}
	if err := place(root, files); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(outside); string(got) != "keep" {
		t.Error("a symlink in the target led outside of it")
	}
	st, err := os.Lstat(filepath.Join(root, "etc/ssh/key"))
	if err != nil || st.Mode() != 0o600 {
		t.Errorf("placed file: %v, %v", st, err)
	}
}
