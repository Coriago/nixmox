package nix

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"nixmox/internal/records"
	"nixmox/internal/sysexec"
)

const (
	SystemProfile = "/nix/var/nix/profiles/system"
	CurrentSystem = "/run/current-system"
)

var generationLink = regexp.MustCompile(`system-(\d+)-link$`)

// Current returns the running system and the generation of the system profile.
func Current() (records.Generation, error) {
	path, err := filepath.EvalSymlinks(CurrentSystem)
	if err != nil {
		return records.Generation{}, err
	}
	return records.Generation{Generation: profileGeneration(), StorePath: path}, nil
}

func profileGeneration() int {
	link, err := os.Readlink(SystemProfile)
	if err != nil {
		return 0
	}
	m := generationLink.FindStringSubmatch(link)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// Previous returns the newest generation older than the current one that still exists.
func Previous() (records.Generation, error) {
	current := profileGeneration()
	links, _ := filepath.Glob(SystemProfile + "-*-link")
	best := records.Generation{}
	for _, l := range links {
		m := generationLink.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		path, err := filepath.EvalSymlinks(l)
		if err == nil && n < current && n > best.Generation {
			best = records.Generation{Generation: n, StorePath: path}
		}
	}
	if best.Generation == 0 {
		return best, errors.New("there is no older generation to roll back to")
	}
	return best, nil
}

// Activate switches to a system. With a generation number it selects that
// existing generation, otherwise it creates a new one. The switch runs outside
// the daemon's own service, and what runs afterwards decides whether it worked.
func (c Client) Activate(ctx context.Context, unit string, target records.Generation) (records.Generation, error) {
	args := []string{"-p", SystemProfile, "--set", target.StorePath}
	if target.Generation > 0 {
		args = []string{"-p", SystemProfile, "--switch-generation", strconv.Itoa(target.Generation)}
	}
	if err := c.Exec.Run(ctx, sysexec.Cmd{Name: "nix-env", Args: args, Stderr: c.Log}); err != nil {
		return records.Generation{}, err
	}
	// An operator's cancellation must not kill a half-finished switch.
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Minute)
	defer cancel()
	serr := c.Exec.Run(sctx, sysexec.Cmd{Name: "systemd-run", Args: []string{"--unit=" + unit, "--wait", "--collect", "--pipe", "--quiet",
		target.StorePath + "/bin/switch-to-configuration", "switch"}, Stdout: c.Log, Stderr: c.Log})
	now, err := Current()
	if err != nil {
		return now, errors.Join(serr, err)
	}
	if now.StorePath != target.StorePath {
		return now, errors.Join(fmt.Errorf("the system still runs %s instead of %s", now.StorePath, target.StorePath), serr)
	}
	if serr != nil {
		return now, fmt.Errorf("the new system is active, but some units failed: %w", serr)
	}
	return now, nil
}

// Root keeps a path from being garbage collected.
func (c Client) Root(ctx context.Context, link, path string) error {
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return err
	}
	_, err := sysexec.Output(ctx, c.Exec, "nix-store", "--realise", path, "--add-root", link)
	return err
}

// Closure is everything a system consists of.
type Closure struct {
	Paths  []string // every store path it needs
	Chosen []string // the packages it installs for its users
}

func (c Client) Closure(ctx context.Context, system string) (Closure, error) {
	list := func(kind, path string) ([]string, error) {
		out, err := sysexec.Text(ctx, c.Exec, "nix-store", "--query", kind, path)
		return strings.Fields(out), err
	}
	all, err := list("--requisites", system)
	if err != nil {
		return Closure{}, err
	}
	// Nix takes a path inside of the system for the system itself.
	packages, err := os.Readlink(filepath.Join(system, "sw"))
	if err != nil {
		return Closure{}, err
	}
	chosen, err := list("--references", packages)
	return Closure{Paths: all, Chosen: chosen}, err
}

var (
	versionStart = regexp.MustCompile(`-([0-9][^-]*(?:-[0-9][^-]*)*)`)
	outputSuffix = regexp.MustCompile(`-(bin|dev|lib|out|man|doc|info|devdoc|data|debug|dist|modules|getent|static)$`)
)

// ParseName splits a store path into package name and version. The version is
// empty for generated files such as units and scripts.
func ParseName(path string) records.Package {
	name := outputSuffix.ReplaceAllString(shortName(path), "")
	loc := versionStart.FindStringSubmatchIndex(name)
	if loc == nil {
		return records.Package{Name: name}
	}
	return records.Package{Name: name[:loc[0]], Version: name[loc[2]:]}
}

// Diff compares two systems by package. Paths without a version are units and
// other generated files, unless they are installed as packages.
func Diff(before, after Closure) records.PackageDiff {
	group := func(c Closure) map[string][]string {
		out := map[string][]string{}
		add := func(paths []string, chosen bool) {
			for _, p := range paths {
				pkg := ParseName(p)
				if (pkg.Version != "" || chosen && out[pkg.Name] == nil) && !slices.Contains(out[pkg.Name], pkg.Version) {
					out[pkg.Name] = append(out[pkg.Name], pkg.Version)
				}
			}
		}
		add(c.Paths, false)
		add(c.Chosen, true)
		for _, v := range out {
			sort.Strings(v)
		}
		return out
	}
	old, new := group(before), group(after)
	d := records.PackageDiff{Added: []records.Package{}, Removed: []records.Package{}, Updated: []records.PackageUpdate{}}
	for name, v := range new {
		switch was, ok := old[name]; {
		case !ok:
			d.Added = append(d.Added, records.Package{Name: name, Version: strings.Join(v, ", ")})
		case !slices.Equal(was, v):
			d.Updated = append(d.Updated, records.PackageUpdate{Name: name, FromVersion: strings.Join(was, ", "), ToVersion: strings.Join(v, ", ")})
		}
	}
	for name, v := range old {
		if _, ok := new[name]; !ok {
			d.Removed = append(d.Removed, records.Package{Name: name, Version: strings.Join(v, ", ")})
		}
	}
	sort.Slice(d.Added, func(i, j int) bool { return d.Added[i].Name < d.Added[j].Name })
	sort.Slice(d.Removed, func(i, j int) bool { return d.Removed[i].Name < d.Removed[j].Name })
	sort.Slice(d.Updated, func(i, j int) bool { return d.Updated[i].Name < d.Updated[j].Name })
	return d
}
