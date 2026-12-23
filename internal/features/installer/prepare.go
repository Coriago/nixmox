package installer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"nixmox/internal/daemon"
	"nixmox/internal/features/power"
	"nixmox/internal/records"
	"nixmox/internal/sysexec"
)

// bootTree is a built installer: files any boot method can start from.
type bootTree struct{ dir string }

func (t bootTree) kernel() string { return filepath.Join(t.dir, "kernel") }
func (t bootTree) initrd() string { return filepath.Join(t.dir, "initrd") }
func (t bootTree) cmdline() (string, error) {
	raw, err := os.ReadFile(filepath.Join(t.dir, "cmdline"))
	return strings.TrimSpace(string(raw)), err
}
func (t bootTree) has(name string) bool {
	_, err := os.Stat(filepath.Join(t.dir, name))
	return err == nil
}

// prepare enters an installer from a running system. enter stages the boot files
// and schedules the transition; the caller then waits for the daemon to stop.
type prepare struct {
	records.Method
	check func(f facts, staged string) (compatible bool, preference int, reason string)
	enter func(ctx context.Context, e entry) error
}

type entry struct {
	d     *daemon.Daemon
	f     facts
	tree  bootTree
	files []file
	log   io.Writer
}

func (e entry) run(ctx context.Context, name string, args ...string) error {
	return e.d.Exec.Run(ctx, sysexec.Cmd{Name: name, Args: args, Stdout: e.log, Stderr: e.log})
}

var prepares = []prepare{
	{
		Method: records.Method{ID: "prepare-kexec", Name: "Start the installer directly from the running kernel", Method: "kexec"},
		check: func(f facts, _ string) (bool, int, string) {
			switch {
			case !f.Kexec:
				return false, 0, "kexec is missing or disabled in this kernel"
			case pi(f):
				return true, 10, "kexec is unreliable on Raspberry Pi firmware"
			}
			return true, 80, ""
		},
		enter: enterKexec,
	},
	{
		Method: records.Method{ID: "prepare-efi", Name: "Boot the installer once from the EFI system partition", Method: "efi"},
		check: func(f facts, _ string) (bool, int, string) {
			switch {
			case f.Firmware != "efi":
				return false, 0, "this host does not boot with EFI"
			case f.ESP == "":
				return false, 0, "no EFI system partition is mounted"
			}
			return true, 60, ""
		},
		enter: enterEFI,
	},
	{
		Method: records.Method{ID: "prepare-pi-uboot-sd", Name: "Boot the installer from the SD card with U-Boot", Method: "uboot-sd"},
		check: func(f facts, _ string) (bool, int, string) {
			switch {
			case !pi(f):
				return false, 0, "this host is not a Raspberry Pi"
			case f.SDBoot == "":
				return false, 0, "extlinux boot files are not on an SD card"
			}
			return true, 90, ""
		},
		enter: enterUBoot,
	},
	{
		Method: records.Method{ID: "prepare-pi-eeprom", Name: "Stage the installer on SD and select it in the EEPROM", Method: "pi-eeprom"},
		check: func(f facts, _ string) (bool, int, string) {
			switch {
			case !pi(f):
				return false, 0, "this host is not a Raspberry Pi"
			case f.SDCard == "":
				return false, 0, "no SD card is inserted"
			case f.SDCard == f.RootDisk || f.SDBoot != "":
				return false, 0, "this host already boots from its SD card"
			case !sysexec.Exists("rpi-eeprom-config"):
				return false, 0, "rpi-eeprom-config is not installed"
			}
			return true, 85, ""
		},
		enter: enterEEPROM,
	},
}

func findPrepare(id string) (prepare, error) {
	for _, p := range prepares {
		if p.ID == id {
			return p, nil
		}
	}
	return prepare{}, fmt.Errorf("unknown install-prepare method %q", id)
}

func reboot(ctx context.Context, d *daemon.Daemon) error {
	return power.Schedule(ctx, d, 2*time.Second, "systemctl", "reboot")
}

func enterKexec(ctx context.Context, e entry) error {
	cmdline, err := e.tree.cmdline()
	if err != nil {
		return err
	}
	// The initrd holds the SSH host key, so it stays in the private state directory.
	initrd := filepath.Join(e.d.Config.StateDir, "installer-initrd")
	if err := combined(initrd, e.tree.initrd(), e.files); err != nil {
		return err
	}
	defer os.Remove(initrd) // the kernel keeps its own copy once loaded
	if err := e.run(ctx, "kexec", "--load", e.tree.kernel(), "--initrd="+initrd, "--command-line="+cmdline); err != nil {
		return err
	}
	return power.Schedule(ctx, e.d, 2*time.Second, "systemctl", "kexec")
}

const efiLabel = "Nixmox installer"

var bootEntry = regexp.MustCompile(`(?m)^Boot([0-9A-F]{4})\*?\s+(.*)$`)

// dropEFI removes boot entries of earlier installer runs.
func dropEFI(ctx context.Context, exec sysexec.Runner) error {
	list, err := sysexec.Text(ctx, exec, "efibootmgr")
	if err != nil {
		return err
	}
	for _, m := range bootEntry.FindAllStringSubmatch(list, -1) {
		if strings.HasPrefix(m[2], efiLabel) {
			if _, err := sysexec.Output(ctx, exec, "efibootmgr", "--quiet", "--delete-bootnum", "--bootnum", m[1]); err != nil {
				return err
			}
		}
	}
	return nil
}

// enterEFI boots the kernel's own EFI stub once, through BootNext.
func enterEFI(ctx context.Context, e entry) error {
	cmdline, err := e.tree.cmdline()
	if err != nil {
		return err
	}
	var need uint64 = 16 << 20
	for _, f := range []string{e.tree.kernel(), e.tree.initrd()} {
		st, err := os.Stat(f)
		if err != nil {
			return err
		}
		need += uint64(st.Size())
	}
	dir := filepath.Join(e.f.ESP, "EFI", "nixmox")
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if free := freeSpace(e.f.ESP); free < need {
		return fmt.Errorf("the EFI system partition has %d MB free, the installer needs %d MB; use prepare-kexec", free>>20, need>>20)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := errors.Join(copyFile(filepath.Join(dir, "kernel.efi"), e.tree.kernel()), combined(filepath.Join(dir, "initrd"), e.tree.initrd(), e.files)); err != nil {
		os.RemoveAll(dir)
		return err
	}
	source, err := sysexec.Text(ctx, e.d.Exec, "findmnt", "--noheadings", "--first-only", "--output", "SOURCE", "--mountpoint", e.f.ESP)
	if err != nil {
		return err
	}
	part, err := sysexec.Text(ctx, e.d.Exec, "lsblk", "--noheadings", "--nodeps", "--paths", "--output", "PKNAME,PARTN", source)
	w := strings.Fields(part)
	if err != nil || len(w) != 2 {
		return fmt.Errorf("cannot find the disk of %s: %v", source, err)
	}
	if err := dropEFI(ctx, e.d.Exec); err != nil {
		return err
	}
	if err := e.run(ctx, "efibootmgr", "--quiet", "--create-only", "--disk", w[0], "--part", w[1], "--label", efiLabel,
		"--loader", `\EFI\nixmox\kernel.efi`, "--unicode", `initrd=\EFI\nixmox\initrd `+cmdline); err != nil {
		return err
	}
	list, err := sysexec.Text(ctx, e.d.Exec, "efibootmgr")
	if err != nil {
		return err
	}
	for _, m := range bootEntry.FindAllStringSubmatch(list, -1) {
		if strings.HasPrefix(m[2], efiLabel) {
			if err := e.run(ctx, "efibootmgr", "--quiet", "--bootnext", m[1]); err != nil {
				return err
			}
			return reboot(ctx, e.d)
		}
	}
	return errors.New("the firmware did not keep the new boot entry")
}

func copyFile(target, source string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Sync(), out.Close())
}

// enterUBoot adds the installer to the SD card's extlinux menu as its default.
// The previous menu is kept and stays selectable.
func enterUBoot(ctx context.Context, e entry) error {
	cmdline, err := e.tree.cmdline()
	if err != nil {
		return err
	}
	dir := filepath.Join(e.f.SDBoot, "nixmox")
	conf := filepath.Join(e.f.SDBoot, "extlinux", "extlinux.conf")
	old, err := os.ReadFile(conf)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := errors.Join(copyFile(filepath.Join(dir, "kernel"), e.tree.kernel()), combined(filepath.Join(dir, "initrd"), e.tree.initrd(), e.files)); err != nil {
		os.RemoveAll(dir)
		return err
	}
	fdt := ""
	if e.tree.has("dtbs") {
		if err := e.run(ctx, "cp", "-rL", "--no-preserve=mode", filepath.Join(e.tree.dir, "dtbs"), filepath.Join(dir, "dtbs")); err != nil {
			return err
		}
		fdt = "  FDTDIR ../nixmox/dtbs\n"
	}
	// U-Boot uses the first DEFAULT and TIMEOUT it reads.
	menu := "DEFAULT nixmox-installer\nTIMEOUT 30\nLABEL nixmox-installer\n  MENU LABEL " + efiLabel +
		"\n  LINUX ../nixmox/kernel\n  INITRD ../nixmox/initrd\n  APPEND " + cmdline + "\n" + fdt + "\n"
	for _, line := range strings.Split(string(old), "\n") {
		if u := strings.ToUpper(strings.TrimSpace(line)); !strings.HasPrefix(u, "DEFAULT ") && !strings.HasPrefix(u, "TIMEOUT ") {
			menu += line + "\n"
		}
	}
	if err := errors.Join(os.WriteFile(conf+".before-nixmox", old, 0o644), writeSync(conf, []byte(menu))); err != nil {
		return err
	}
	return reboot(ctx, e.d)
}

func writeSync(name string, data []byte) error {
	tmp := name + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, name)
}

// EEPROM boot orders are read from the right: 1 is SD, 6 is NVMe, f restarts.
const (
	bootSDFirst   = "0xf61"
	bootNVMeFirst = "0xf16"
)

func setBootOrder(ctx context.Context, e entry, order string) error {
	current, err := sysexec.Text(ctx, e.d.Exec, "rpi-eeprom-config")
	if err != nil {
		return err
	}
	var lines []string
	for _, l := range strings.Split(current, "\n") {
		if !strings.HasPrefix(l, "BOOT_ORDER=") {
			lines = append(lines, l)
		}
	}
	f := filepath.Join(e.d.Config.StateDir, "eeprom.conf")
	if err := os.WriteFile(f, []byte(strings.Join(append(lines, "BOOT_ORDER="+order), "\n")+"\n"), 0o600); err != nil {
		return err
	}
	defer os.Remove(f)
	return e.run(ctx, "rpi-eeprom-config", "--apply", f)
}

// enterEEPROM formats the SD card with the Pi firmware and the installer, and
// tells the boot EEPROM to try the card before NVMe.
func enterEEPROM(ctx context.Context, e entry) error {
	if !e.tree.has("firmware") {
		return errors.New("this installer has no Raspberry Pi firmware files")
	}
	cmdline, err := e.tree.cmdline()
	if err != nil {
		return err
	}
	if err := e.run(ctx, "wipefs", "--all", e.f.SDCard); err != nil {
		return err
	}
	table := strings.NewReader("label: dos\ntype=c, bootable\n")
	if err := e.d.Exec.Run(ctx, sysexec.Cmd{Name: "sfdisk", Args: []string{"--wipe", "always", e.f.SDCard}, Stdin: table, Stdout: e.log, Stderr: e.log}); err != nil {
		return err
	}
	_ = e.run(ctx, "udevadm", "settle")
	part := e.f.SDCard + "p1"
	if err := e.run(ctx, "mkfs.vfat", "-F", "32", "-n", "NIXMOX", part); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "nixmox-sd-*")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	if err := e.run(ctx, "mount", part, dir); err != nil {
		return err
	}
	stage := func() error {
		if err := e.run(ctx, "cp", "-rL", "--no-preserve=all", filepath.Join(e.tree.dir, "firmware")+"/.", dir); err != nil {
			return err
		}
		config := "arm_64bit=1\nenable_uart=1\nkernel=kernel.img\ninitramfs initrd followkernel\n"
		return errors.Join(
			copyFile(filepath.Join(dir, "kernel.img"), e.tree.kernel()),
			combined(filepath.Join(dir, "initrd"), e.tree.initrd(), e.files),
			writeSync(filepath.Join(dir, "cmdline.txt"), []byte(cmdline+"\n")),
			writeSync(filepath.Join(dir, "config.txt"), []byte(config)))
	}
	if err := errors.Join(stage(), e.run(ctx, "umount", dir)); err != nil {
		return err
	}
	if err := setBootOrder(ctx, e, bootSDFirst); err != nil {
		return err
	}
	return reboot(ctx, e.d)
}
