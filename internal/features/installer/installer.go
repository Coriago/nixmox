// Package installer turns running hosts into installers and installers into
// installed hosts, keeping the node's identity across both transitions.
package installer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"nixmox/internal/daemon"
	"nixmox/internal/features/builds"
	"nixmox/internal/features/catalog"
	"nixmox/internal/features/deploy"
	"nixmox/internal/features/power"
	"nixmox/internal/loop"
	"nixmox/internal/records"
	"nixmox/internal/store"
	"nixmox/internal/sysexec"
	"nixmox/internal/tasks"
)

type Installer struct{ Catalog *catalog.Catalog }

func (i Installer) Handlers() []tasks.Handler {
	return []tasks.Handler{
		{Type: records.TaskInstallerCheck, Run: i.checks},
		{Type: records.TaskLaunch, Persist: true, Run: i.launch},
		{Type: records.TaskFreshDeploy, Persist: true, Run: i.install},
		{Type: records.TaskMedia, Run: i.media},
	}
}

// Methods lists the implementations in this program.
func Methods() (prepare, finalize []records.Method) {
	for _, p := range prepares {
		prepare = append(prepare, p.Method)
	}
	for _, f := range finalizes {
		finalize = append(finalize, f.Method)
	}
	return prepare, finalize
}

func (i Installer) checks(ctx context.Context, r *tasks.Run) (any, error) {
	return i.compare(ctx, r.D(), survey(ctx, r.D()))
}

func (i Installer) compare(ctx context.Context, d *daemon.Daemon, f facts) (records.CheckResult, error) {
	out := records.CheckResult{System: f.System, Board: f.Board, Firmware: f.Firmware, Installers: []records.Check{}, Prepare: []records.Check{}, Finalize: []records.Check{}}
	defs, err := d.S().Installers.List(ctx)
	if err != nil {
		return out, err
	}
	for _, def := range store.Values(defs) {
		out.Installers = append(out.Installers, checkInstaller(f, def))
	}
	for _, p := range prepares {
		c := records.Check{ID: p.ID}
		c.Compatible, c.Preference, c.Reason = p.check(f, "")
		if d.Config.Environment == records.Installer {
			c.Compatible, c.Reason = false, "this host already runs an installer"
		}
		out.Prepare = append(out.Prepare, c)
	}
	// Without a configuration, only the hardware side can be judged.
	for _, m := range finalizes {
		c := records.Check{ID: m.ID}
		c.Compatible, c.Preference, c.Reason = m.check(f, plan{EFI: true, Extlinux: true, PiFirmware: true})
		out.Finalize = append(out.Finalize, c)
	}
	rank(out.Installers)
	rank(out.Prepare)
	rank(out.Finalize)
	return out, nil
}

// choose takes the operator's choice, or the best compatible one.
func choose(what, chosen string, list []records.Check) (string, error) {
	var reasons []string
	for _, c := range list {
		if chosen != "" && c.ID != chosen {
			continue
		}
		if c.Compatible {
			return c.ID, nil
		}
		reasons = append(reasons, c.ID+": "+c.Reason)
	}
	if chosen != "" && len(reasons) == 0 {
		return "", fmt.Errorf("unknown %s %q", what, chosen)
	}
	if len(reasons) == 0 {
		return "", fmt.Errorf("no %s is defined", what)
	}
	return "", fmt.Errorf("no compatible %s: %s", what, strings.Join(reasons, "; "))
}

// ---- entering an installer ----

type choice struct {
	InstallerID string `json:"installerId"`
	PrepareID   string `json:"prepareId"`
}

func (i Installer) launch(ctx context.Context, r *tasks.Run) (any, error) {
	in, err := tasks.Input[records.LaunchInput](r)
	if err != nil {
		return nil, err
	}
	d := r.D()
	var pick choice
	var previous string
	if r.Load("previousBootId", &previous) && previous != d.BootID {
		if !r.Load("choice", &pick) || d.Config.Environment != records.Installer {
			return nil, errors.New("the host restarted, but not into the installer")
		}
		p, err := findPrepare(pick.PrepareID)
		if err != nil {
			return nil, err
		}
		return records.LaunchResult{Method: p.Method.Method, Environment: d.Config.Environment, BootID: d.BootID, MembershipStatus: d.Local.Get().Cluster.Status}, nil
	}
	if d.Config.Environment == records.Installer {
		return nil, errors.New("this host already runs an installer")
	}
	if previous != "" {
		return nil, errors.New("the daemon restarted without entering the installer")
	}
	f := survey(ctx, d)
	pick, err = tasks.Once(ctx, r, "choice", func() (choice, error) {
		c, err := i.compare(ctx, d, f)
		if err != nil {
			return pick, err
		}
		if pick.InstallerID, err = choose("installer", in.InstallerID, c.Installers); err != nil {
			return pick, err
		}
		pick.PrepareID, err = choose("install-prepare method", in.PrepareID, c.Prepare)
		return pick, err
	})
	if err != nil {
		return nil, err
	}
	r.Log.Info("selected", "installer", pick.InstallerID, "prepare", pick.PrepareID)
	p, err := findPrepare(pick.PrepareID)
	if err != nil {
		return nil, err
	}
	def, err := d.S().Installers.Get(ctx, pick.InstallerID)
	if err != nil {
		return nil, err
	}
	b := def.Value.Build
	paths, err := builds.Run(ctx, r, in.BuildHostID, "build", records.BuildInput{TargetRepo: b.TargetRepo, FlakeDir: b.FlakeDir, Installables: []string{b.Installable}}, 0)
	if err != nil {
		return nil, err
	}
	if err := i.becomeMember(ctx, r); err != nil {
		return nil, err
	}
	stay, err := power.Leave(ctx, r, records.PowerInput{Force: true}) // demotion already moved everything away
	if err == nil {
		err = i.enter(ctx, r, p, f, bootTree{paths[0]})
	}
	if power.Staying(ctx) {
		stay()
	}
	return nil, err
}

// becomeMember retires this host's servers: an installer keeps no replicas.
func (i Installer) becomeMember(ctx context.Context, r *tasks.Run) error {
	d := r.D()
	m, err := d.S().Members.Get(ctx, d.HostID)
	if err != nil {
		return err
	}
	if m.Value.IsStable() || m.Value.Transition != records.Settled {
		in := records.MembershipInput{NodeID: d.HostID, ToStatus: records.StatusMember}
		if err := r.RunChild(ctx, records.ClusterOwner, "demotion", records.TaskDemotion, in, nil); err != nil {
			return err
		}
	}
	// The handoff copies local state, so that must show the demotion first.
	wctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	return loop.Until(wctx, 300*time.Millisecond, func(context.Context) (bool, error) {
		c := d.Local.Get().Cluster
		if c == nil {
			return false, errors.New("this host left the cluster")
		}
		return c.Status == records.StatusMember && !c.Servers.Primary.Running() && !c.Servers.Bootstrap.Running() && len(c.Peers) > 0, nil
	})
}

func (i Installer) enter(ctx context.Context, r *tasks.Run, p prepare, f facts, tree bootTree) error {
	d := r.D()
	if err := errors.Join(r.Checkpoint(ctx, "previousBootId", d.BootID), r.ExpectRestart()); err != nil {
		return err
	}
	defaults := daemon.DefaultConfig()
	files, err := handoff(d, defaults.StateDir, defaults.SSHHostKey)
	if err != nil {
		return err
	}
	log := r.Writer()
	defer log.Close()
	r.Log.Info("entering the installer", "method", p.ID, "preserved", len(files))
	if err := p.enter(ctx, entry{d: d, f: f, tree: tree, files: files, log: log}); err != nil {
		return err
	}
	return power.AwaitTransition(ctx, "transition into the installer")
}

// ---- fresh deployment ----

func (i Installer) install(ctx context.Context, r *tasks.Run) (any, error) {
	in, err := tasks.Input[records.DeployInput](r)
	if err != nil {
		return nil, err
	}
	d := r.D()
	var system, previous string
	if r.Load("previousBootId", &previous) && previous != d.BootID {
		r.Load("storePath", &system)
		return validate(r, system)
	}
	if previous != "" {
		return nil, errors.New("the daemon restarted without booting the installed system")
	}
	if d.Config.Environment != records.Installer {
		return nil, errors.New("a fresh deployment needs an installer environment; launch the installer first")
	}
	if err := deploy.Assigned(ctx, r, in.Configuration); err != nil {
		return nil, err
	}
	cfg, err := i.Catalog.Configuration(ctx, in.Configuration)
	if err != nil {
		return nil, err
	}
	// Only the small install plan is copied into the installer's memory. The system
	// goes straight to the new disk.
	paths, err := builds.Run(ctx, r, in.BuildHostID, "build", records.BuildInput{Configuration: &in.Configuration, TargetRepo: cfg.TargetRepo, FlakeDir: cfg.FlakeDir,
		Installables: []string{catalog.SystemAttr(cfg, "toplevel"), catalog.SystemAttr(cfg, "nixmoxInstall")}}, 1)
	if err != nil {
		return nil, err
	}
	system = paths[0]
	raw, err := os.ReadFile(paths[1])
	if err != nil {
		return nil, err
	}
	var p plan
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("install plan: %w", err)
	}
	f := survey(ctx, d)
	if p.System != f.System {
		return nil, fmt.Errorf("the configuration is for %s, this host is %s", p.System, f.System)
	}
	id, err := tasks.Once(ctx, r, "finalizeId", func() (string, error) {
		var list []records.Check
		for _, m := range finalizes {
			c := records.Check{ID: m.ID}
			c.Compatible, c.Preference, c.Reason = m.check(f, p)
			list = append(list, c)
		}
		rank(list)
		return choose("install-finalize method", in.FinalizeID, list)
	})
	if err != nil {
		return nil, err
	}
	method, err := findFinalize(id)
	if err != nil {
		return nil, err
	}
	r.Log.Info("selected", "finalize", id, "disks", p.Disks)
	log := r.Writer()
	defer log.Close()
	e := entry{d: d, f: f, log: log}
	if err := i.format(ctx, r, e, p, method); err != nil {
		return nil, err
	}
	if err := i.copySystem(ctx, r, e, system); err != nil {
		return nil, err
	}
	if err := errors.Join(r.Checkpoint(ctx, "storePath", system), r.Checkpoint(ctx, "sshHostKey", hostKey(d)),
		r.Checkpoint(ctx, "previousBootId", d.BootID), r.ExpectRestart()); err != nil {
		return nil, err
	}
	files, err := handoff(d, p.StateDir, p.SSHHostKey)
	if err != nil {
		return nil, err
	}
	if err := place(target, files); err != nil {
		return nil, err
	}
	stay, err := power.Leave(ctx, r, records.PowerInput{Force: true}) // members run no servers
	if err == nil {
		r.Log.Info("starting the installed system")
		err = method.start(ctx, e, system)
	}
	if err == nil {
		err = power.AwaitTransition(ctx, "start of the installed system")
	}
	if power.Staying(ctx) {
		stay()
	}
	return nil, err
}

func hostKey(d *daemon.Daemon) string {
	raw, _ := os.ReadFile(d.Config.SSHHostKey + ".pub")
	return strings.TrimSpace(string(raw))
}

// format runs disko once. An interrupted run is never repeated silently, since
// it is unknown what is on the disks by then.
func (i Installer) format(ctx context.Context, r *tasks.Run, e entry, p plan, method finalize) error {
	if r.Load("formatted", new(bool)) {
		return nil
	}
	if r.Load("formatting", new([]string)) {
		return errors.New("formatting was interrupted; check the disks and start a new installation")
	}
	if len(p.Disks) == 0 || p.Disko == "" {
		return errors.New("the configuration declares no disko disks")
	}
	disks, err := catalog.Disks(ctx, e.d.Exec)
	if err != nil {
		return err
	}
	_ = e.run(ctx, "umount", "--recursive", target) // left over from an earlier attempt
	for _, want := range p.Disks {
		real, err := filepath.EvalSymlinks(want)
		if err != nil {
			return fmt.Errorf("disk %s does not exist on this host", want)
		}
		n := slices.IndexFunc(disks, func(d records.Disk) bool { return d.Device == real })
		if n < 0 {
			return fmt.Errorf("%s is not a writable disk", want)
		}
		if disks[n].InUse {
			if again, err := catalog.Disks(ctx, e.d.Exec); err != nil || slices.ContainsFunc(again, func(d records.Disk) bool { return d.Device == real && d.InUse }) {
				return fmt.Errorf("%s is in use by the installer", want)
			}
		}
	}
	if err := r.Checkpoint(ctx, "formatting", p.Disks); err != nil {
		return err
	}
	r.Progress("formatting", nil)
	r.Log.Info("formatting disks", "disks", p.Disks)
	if err := e.run(ctx, p.Disko); err != nil {
		return fmt.Errorf("format disks: %w", err)
	}
	if _, err := sysexec.Output(ctx, e.d.Exec, "mountpoint", "--quiet", target); err != nil {
		return errors.New("formatting finished, but nothing is mounted at " + target)
	}
	if method.before != nil {
		if err := method.before(ctx, e, p); err != nil {
			return err
		}
	}
	return r.Checkpoint(ctx, "formatted", true)
}

func (i Installer) copySystem(ctx context.Context, r *tasks.Run, e entry, system string) error {
	client, flush := builds.Client(ctx, r, "installing")
	defer flush()
	if _, err := os.Stat(system); err == nil {
		// It was built in the installer itself.
		if err := e.run(ctx, "nix", "--extra-experimental-features", "nix-command", "copy", "--no-check-sigs", "--to", target, system); err != nil {
			return err
		}
	} else if err := client.Realise(ctx, system, target); err != nil {
		return err
	}
	r.Log.Info("installing the boot loader")
	return e.run(ctx, "nixos-install", "--root", target, "--system", system, "--no-root-passwd", "--no-channel-copy")
}

func validate(r *tasks.Run, want string) (any, error) {
	d := r.D()
	now, err := filepath.EvalSymlinks("/run/current-system")
	if err != nil {
		return nil, err
	}
	var key string
	r.Load("sshHostKey", &key)
	v := records.InstallValidation{ClusterConnected: true, ExpectedGenerationActive: now == want, IdentityPreserved: key != "" && key == hostKey(d)}
	out := records.DeployResult{Generation: 1, StorePath: now, BootID: d.BootID, Validation: &v}
	switch {
	case d.Config.Environment != records.Installed:
		return out, errors.New("the host restarted into the installer again")
	case !v.ExpectedGenerationActive:
		return out, fmt.Errorf("the host runs %s instead of %s", now, want)
	case !v.IdentityPreserved:
		return out, errors.New("the SSH host key changed during installation")
	}
	return out, nil
}

// ---- boot media ----

func (i Installer) media(ctx context.Context, r *tasks.Run) (any, error) {
	in, err := tasks.Input[records.MediaInput](r)
	if err != nil {
		return nil, err
	}
	d := r.D()
	if d.Config.Environment == records.Installer {
		return nil, errors.New("a host in an installer environment cannot create boot media")
	}
	def, err := d.S().Installers.Get(ctx, in.InstallerID)
	if err != nil {
		return nil, err
	}
	b := def.Value.Build
	if b.Image == "" {
		return nil, fmt.Errorf("installer %s has no bootable image", in.InstallerID)
	}
	if err := checkMedia(ctx, d, in.Device); err != nil {
		return nil, err
	}
	paths, err := builds.Run(ctx, r, in.BuildHostID, "build", records.BuildInput{TargetRepo: b.TargetRepo, FlakeDir: b.FlakeDir, Installables: []string{b.Image}}, 0)
	if err != nil {
		return nil, err
	}
	image, err := findImage(paths[0])
	if err != nil {
		return nil, err
	}
	// The build took a while; the device may be another one by now.
	if err := checkMedia(ctx, d, in.Device); err != nil {
		return nil, err
	}
	r.Log.Info("writing", "image", image, "device", in.Device)
	n, err := writeImage(ctx, r, image, in.Device)
	return map[string]any{"device": in.Device, "bytes": n}, err
}

// checkMedia protects disks the host uses. Everything else is the operator's call.
func checkMedia(ctx context.Context, d *daemon.Daemon, device string) error {
	real, err := filepath.EvalSymlinks(device)
	if err != nil {
		return err
	}
	disks, err := catalog.Disks(ctx, d.Exec)
	if err != nil {
		return err
	}
	for _, k := range disks {
		if k.Device == real {
			if k.InUse {
				return fmt.Errorf("%s is in use by this host", device)
			}
			return nil
		}
	}
	return fmt.Errorf("%s is not a writable disk", device)
}

func findImage(dir string) (string, error) {
	var found []string
	err := filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
		if err == nil && !e.IsDir() && (strings.HasSuffix(p, ".iso") || strings.HasSuffix(p, ".img")) {
			found = append(found, p)
		}
		return err
	})
	if err != nil {
		return "", err
	}
	if len(found) != 1 {
		return "", fmt.Errorf("expected one .iso or .img in %s, found %d", dir, len(found))
	}
	return found[0], nil
}

func writeImage(ctx context.Context, r *tasks.Run, image, device string) (int64, error) {
	in, err := os.Open(image)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return 0, err
	}
	// O_EXCL on a block device fails while anything has it mounted.
	out, err := os.OpenFile(device, os.O_WRONLY|syscall.O_EXCL, 0)
	if err != nil {
		return 0, err
	}
	size, err := out.Seek(0, io.SeekEnd)
	if err == nil && size < st.Size() {
		err = fmt.Errorf("the device holds %d MB, the image needs %d MB", size>>20, st.Size()>>20)
	}
	if err == nil {
		_, err = out.Seek(0, io.SeekStart)
	}
	var n int64
	buf := make([]byte, 4<<20)
	for last := time.Now(); err == nil; {
		if ctx.Err() != nil {
			err = context.Cause(ctx)
			break
		}
		k, rerr := in.Read(buf)
		if k > 0 {
			var w int
			w, err = out.Write(buf[:k])
			n += int64(w)
		}
		if err == nil && rerr != nil {
			if rerr != io.EOF {
				err = rerr
			}
			break
		}
		if time.Since(last) > time.Second {
			last = time.Now()
			r.Progress("writing", &records.BuildProgress{DownloadedBytes: n, DownloadsCompleted: n >> 20, DownloadsTotal: st.Size() >> 20})
		}
	}
	if err == nil {
		err = out.Sync()
		_ = unix.IoctlSetInt(int(out.Fd()), unix.BLKRRPART, 0) // show the new partitions
	}
	return n, errors.Join(err, out.Close())
}
