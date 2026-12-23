package installer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"nixmox/internal/features/power"
	"nixmox/internal/records"
	"nixmox/internal/sysexec"
)

const target = "/mnt"

// plan is what the NixOS module publishes about an installable configuration
// (config.system.build.nixmoxInstall).
type plan struct {
	System     string   `json:"system"`
	Disko      string   `json:"disko"` // formats and mounts the disks
	Disks      []string `json:"disks"`
	EFI        bool     `json:"efi"`      // installs an EFI boot loader
	Extlinux   bool     `json:"extlinux"` // writes extlinux files for U-Boot
	PiFirmware bool     `json:"piFirmware"`
	StateDir   string   `json:"stateDir"`
	SSHHostKey string   `json:"sshHostKey"`
}

// finalize makes an installed system bootable and starts it. before runs when
// the disks are mounted and nothing is installed yet; start performs the
// transition.
type finalize struct {
	records.Method
	check  func(f facts, p plan) (compatible bool, preference int, reason string)
	before func(ctx context.Context, e entry, p plan) error
	start  func(ctx context.Context, e entry, system string) error
}

var finalizes = []finalize{
	{
		Method: records.Method{ID: "finalize-efi", Name: "Boot the installed system with EFI", Method: "efi"},
		check: func(f facts, p plan) (bool, int, string) {
			switch {
			case f.Firmware != "efi":
				return false, 0, "this host does not boot with EFI"
			case !p.EFI:
				return false, 0, "the configuration installs no EFI boot loader"
			}
			return true, 80, ""
		},
		start: func(ctx context.Context, e entry, _ string) error {
			// The boot loader installation already put itself first in the boot order.
			if err := dropEFI(ctx, e.d.Exec); err != nil {
				return err
			}
			return leave(ctx, e, "systemctl", "reboot")
		},
	},
	{
		Method: records.Method{ID: "finalize-kexec", Name: "Start the installed kernel directly", Method: "kexec"},
		check: func(f facts, _ plan) (bool, int, string) {
			if !f.Kexec {
				return false, 0, "kexec is missing or disabled in this kernel"
			}
			return true, 40, ""
		},
		start: startKexec,
	},
	{
		Method: records.Method{ID: "finalize-pi-uboot-sd", Name: "Boot from SD with U-Boot, root on another disk", Method: "uboot-sd"},
		check: func(f facts, p plan) (bool, int, string) {
			switch {
			case !pi(f):
				return false, 0, "this host is not a Raspberry Pi"
			case f.SDCard == "":
				return false, 0, "no SD card is inserted"
			case !p.Extlinux:
				return false, 0, "the configuration does not write extlinux boot files"
			case onDisk(f.SDCard, p.Disks):
				return false, 0, "the configuration formats the SD card that holds the firmware"
			}
			return true, 90, ""
		},
		before: mountSDBoot,
		start: func(ctx context.Context, e entry, _ string) error {
			os.RemoveAll(filepath.Join(target, "boot", "nixmox"))
			if _, err := os.Stat(filepath.Join(target, "boot", "extlinux", "extlinux.conf")); err != nil {
				return errors.New("the installed system wrote no extlinux boot files")
			}
			return leave(ctx, e, "systemctl", "reboot")
		},
	},
	{
		Method: records.Method{ID: "finalize-pi-eeprom", Name: "Boot from NVMe, selected in the EEPROM", Method: "pi-eeprom"},
		check: func(f facts, p plan) (bool, int, string) {
			switch {
			case !pi(f):
				return false, 0, "this host is not a Raspberry Pi"
			case !p.PiFirmware:
				return false, 0, "the configuration installs no Raspberry Pi firmware"
			case !sysexec.Exists("rpi-eeprom-config"):
				return false, 0, "rpi-eeprom-config is not installed"
			}
			return true, 85, ""
		},
		start: func(ctx context.Context, e entry, _ string) error {
			if err := setBootOrder(ctx, e, bootNVMeFirst); err != nil {
				return err
			}
			return leave(ctx, e, "systemctl", "reboot")
		},
	},
}

func findFinalize(id string) (finalize, error) {
	for _, f := range finalizes {
		if f.ID == id {
			return f, nil
		}
	}
	return finalize{}, fmt.Errorf("unknown install-finalize method %q", id)
}

// leave makes the installation durable before the machine goes down.
func leave(ctx context.Context, e entry, command ...string) error {
	if err := e.run(ctx, "sync"); err != nil {
		return err
	}
	if err := e.run(ctx, "umount", "--recursive", target); err != nil {
		return err
	}
	return power.Schedule(ctx, e.d, 2*time.Second, command...)
}

func startKexec(ctx context.Context, e entry, system string) error {
	root := filepath.Join(target, system)
	params, err := os.ReadFile(filepath.Join(root, "kernel-params"))
	if err != nil {
		return err
	}
	kernel, err := inTarget(filepath.Join(root, "kernel"))
	if err != nil {
		return err
	}
	initrd, err := inTarget(filepath.Join(root, "initrd"))
	if err != nil {
		return err
	}
	if err := e.run(ctx, "kexec", "--load", kernel, "--initrd="+initrd,
		"--command-line=init="+system+"/init "+strings.TrimSpace(string(params))); err != nil {
		return err
	}
	return leave(ctx, e, "systemctl", "kexec")
}

// inTarget resolves a store link of the installed system, which is absolute from
// its own root.
func inTarget(link string) (string, error) {
	to, err := os.Readlink(link)
	if err != nil {
		return "", err
	}
	if filepath.IsAbs(to) {
		return filepath.Join(target, to), nil
	}
	return filepath.Join(filepath.Dir(link), to), nil
}

// mountSDBoot keeps firmware and U-Boot on the card and lets the installed
// system write its boot files next to them.
func mountSDBoot(ctx context.Context, e entry, _ plan) error {
	out, err := sysexec.Text(ctx, e.d.Exec, "lsblk", "--noheadings", "--paths", "--list", "--output", "NAME,TYPE,FSTYPE", e.f.SDCard)
	if err != nil {
		return err
	}
	dir := filepath.Join(target, "boot")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, line := range strings.Split(out, "\n") {
		w := strings.Fields(line)
		if len(w) != 3 || w[1] != "part" {
			continue
		}
		if err := e.run(ctx, "mount", w[0], dir); err != nil {
			continue
		}
		for _, name := range []string{"extlinux", "boot/extlinux"} {
			if _, err := os.Stat(filepath.Join(dir, name, "extlinux.conf")); err != nil {
				continue
			}
			if name == "boot/extlinux" { // a whole root file system: use its /boot
				return e.run(ctx, "mount", "--bind", filepath.Join(dir, "boot"), dir)
			}
			return nil
		}
		if err := e.run(ctx, "umount", dir); err != nil {
			return err
		}
	}
	return errors.New("the SD card has no partition with extlinux boot files")
}

func onDisk(disk string, list []string) bool {
	want, _ := filepath.EvalSymlinks(disk)
	for _, d := range list {
		if p, err := filepath.EvalSymlinks(d); err == nil && p == want {
			return true
		}
	}
	return false
}
