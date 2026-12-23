package installer

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"nixmox/internal/daemon"
	"nixmox/internal/features/cluster"
	"nixmox/internal/records"
	"nixmox/internal/sysexec"
)

// facts describes the hardware and boot layout that methods check against.
type facts struct {
	System   string
	Board    string   // first device tree name without vendor, such as raspberry-pi-cm4
	Boards   []string // every compatible board name
	Firmware string   // efi, bios or uboot
	Kexec    bool
	ESP      string // mounted EFI system partition
	ESPFree  uint64
	SDCard   string // SD card disk, if there is one
	SDBoot   string // mount point of extlinux files on the SD card
	RootDisk string // disk holding the root file system
}

var boardNames = map[string]string{
	"raspberrypi,4-compute-module":   "raspberry-pi-cm4",
	"raspberrypi,4-model-b":          "raspberry-pi-4",
	"raspberrypi,5-model-b":          "raspberry-pi-5",
	"raspberrypi,5-compute-module":   "raspberry-pi-cm5",
	"raspberrypi,3-model-b":          "raspberry-pi-3",
	"raspberrypi,3-model-b-plus":     "raspberry-pi-3",
	"raspberrypi,3-compute-module":   "raspberry-pi-cm3",
	"raspberrypi,4-compute-module-s": "raspberry-pi-cm4",
}

func survey(ctx context.Context, d *daemon.Daemon) facts {
	f := facts{System: cluster.NixSystem(), Firmware: "bios", Kexec: kexecAllowed()}
	if raw, err := os.ReadFile("/proc/device-tree/compatible"); err == nil {
		for _, n := range bytes.Split(raw, []byte{0}) {
			if name := boardNames[string(n)]; name != "" {
				f.Boards = append(f.Boards, name)
			} else if len(n) > 0 {
				f.Boards = append(f.Boards, string(n))
			}
		}
		if len(f.Boards) > 0 {
			f.Board, f.Firmware = f.Boards[0], "uboot"
		}
	}
	if _, err := os.Stat("/sys/firmware/efi"); err == nil {
		f.Firmware = "efi"
	}
	mounts := func(target, field string) string {
		out, err := sysexec.Text(ctx, d.Exec, "findmnt", "--noheadings", "--first-only", "--output", field, "--mountpoint", target)
		if err != nil {
			return ""
		}
		return out
	}
	parent := func(dev string) string {
		out, err := sysexec.Text(ctx, d.Exec, "lsblk", "--noheadings", "--inverse", "--paths", "--output", "NAME,TYPE", "--list", dev)
		if err != nil {
			return ""
		}
		for _, line := range strings.Split(out, "\n") {
			if w := strings.Fields(line); len(w) == 2 && w[1] == "disk" {
				return w[0]
			}
		}
		return ""
	}
	if root := mounts("/", "SOURCE"); strings.HasPrefix(root, "/dev/") {
		f.RootDisk = parent(strings.SplitN(root, "[", 2)[0])
	}
	for _, m := range []string{"/boot", "/boot/efi", "/efi"} {
		if mounts(m, "FSTYPE") == "vfat" && f.Firmware == "efi" {
			f.ESP, f.ESPFree = m, freeSpace(m)
			break
		}
	}
	if cards, _ := filepath.Glob("/sys/block/mmcblk*/device/type"); len(cards) > 0 {
		for _, c := range cards {
			if raw, _ := os.ReadFile(c); strings.TrimSpace(string(raw)) == "SD" {
				f.SDCard = "/dev/" + strings.Split(c, "/")[3]
			}
		}
	}
	if _, err := os.Stat("/boot/extlinux/extlinux.conf"); err == nil && f.SDCard != "" {
		for _, m := range []string{"/boot", "/"} {
			if src := mounts(m, "SOURCE"); src != "" {
				if parent(src) == f.SDCard {
					f.SDBoot = "/boot"
				}
				break
			}
		}
	}
	return f
}

func kexecAllowed() bool {
	raw, err := os.ReadFile("/proc/sys/kernel/kexec_load_disabled")
	return err == nil && strings.TrimSpace(string(raw)) == "0" && sysexec.Exists("kexec")
}

func pi(f facts) bool {
	return slices.ContainsFunc(f.Boards, func(b string) bool { return strings.HasPrefix(b, "raspberry-pi") })
}

// checkInstaller compares a definition with this hardware. A definition for the
// exact board ranks above a general one.
func checkInstaller(f facts, d records.InstallerDef) records.Check {
	c := records.Check{ID: d.ID, Preference: d.Preference}
	r := d.Requirements
	switch {
	case !slices.Contains(r.Systems, f.System):
		c.Reason = "built for " + strings.Join(r.Systems, ", ")
	case len(r.Boards) > 0 && !slices.ContainsFunc(r.Boards, func(b string) bool { return slices.Contains(f.Boards, b) }):
		c.Reason = "made for " + strings.Join(r.Boards, ", ")
	case r.Firmware != "" && r.Firmware != f.Firmware:
		c.Reason = "needs " + r.Firmware + " firmware, this host has " + f.Firmware
	default:
		c.Compatible = true
		if len(r.Boards) > 0 {
			c.Preference += 100
		}
	}
	return c
}

func rank(list []records.Check) {
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Compatible != list[j].Compatible {
			return list[i].Compatible
		}
		if list[i].Preference != list[j].Preference {
			return list[i].Preference > list[j].Preference
		}
		return list[i].ID < list[j].ID
	})
}
