package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	sshage "github.com/Mic92/ssh-to-age"

	"nixmox/internal/recipe"
	"nixmox/internal/records"
	"nixmox/internal/store"
	"nixmox/internal/sysexec"
	"nixmox/internal/tasks"
)

// Handlers returns the task handlers of this package.
func (c *Catalog) Handlers() []tasks.Handler {
	return []tasks.Handler{
		{Type: records.TaskObserve, Run: observeHost},
		{Type: records.TaskConfigObserve, Persist: true, Run: c.observe},
		{Type: records.TaskPublish, Run: c.publish},
	}
}

// ---- host observations ----

func observeHost(ctx context.Context, r *tasks.Run) (any, error) {
	in, err := tasks.Input[records.ObserveInput](r)
	if err != nil {
		return nil, err
	}
	d := r.D()
	switch in.Kind {
	case "disks":
		return Disks(ctx, d.Exec)
	case "hardware":
		args := []string{"--show-hardware-config"}
		if in.NoFileSystems {
			args = append(args, "--no-filesystems")
		}
		return sysexec.Text(ctx, d.Exec, "nixos-generate-config", args...)
	case "age-key":
		pub, err := os.ReadFile(d.Config.SSHHostKey + ".pub")
		if err != nil {
			return nil, err
		}
		key, err := sshage.SSHPublicKeyToAge(pub)
		if err != nil {
			return nil, err
		}
		return *key, nil
	}
	return nil, fmt.Errorf("unknown observation kind %q", in.Kind)
}

type blockDevice struct {
	Path        string        `json:"path"`
	Size        int64         `json:"size"`
	Type        string        `json:"type"`
	Model       string        `json:"model"`
	Serial      string        `json:"serial"`
	ReadOnly    bool          `json:"ro"`
	Mountpoints []string      `json:"mountpoints"`
	Children    []blockDevice `json:"children"`
}

func (b blockDevice) mounted() bool {
	for _, m := range b.Mountpoints {
		if m != "" {
			return true
		}
	}
	for _, c := range b.Children {
		if c.mounted() {
			return true
		}
	}
	return false
}

// Disks lists the writable disks of this host.
func Disks(ctx context.Context, exec sysexec.Runner) ([]records.Disk, error) {
	raw, err := sysexec.Output(ctx, exec, "lsblk", "--json", "--bytes", "--output", "PATH,SIZE,TYPE,MODEL,SERIAL,RO,MOUNTPOINTS")
	if err != nil {
		return nil, err
	}
	return parseDisks(raw, stableNames())
}

func parseDisks(raw []byte, stable map[string]string) ([]records.Disk, error) {
	var list struct {
		Devices []blockDevice `json:"blockdevices"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("lsblk: %w", err)
	}
	out := []records.Disk{}
	for _, b := range list.Devices {
		if b.Type != "disk" || b.ReadOnly || b.Size == 0 || strings.HasPrefix(b.Path, "/dev/zram") || strings.HasPrefix(b.Path, "/dev/fd") {
			continue
		}
		p := stable[b.Path]
		if p == "" {
			p = b.Path
		}
		out = append(out, records.Disk{Device: b.Path, Path: p, Size: size(b.Size), Bytes: b.Size,
			Model: strings.TrimSpace(b.Model), Serial: strings.TrimSpace(b.Serial), InUse: b.mounted()})
	}
	return out, nil
}

func stableNames() map[string]string {
	const dir = "/dev/disk/by-id"
	out := map[string]string{}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		target, err := os.Readlink(path.Join(dir, e.Name()))
		if err != nil || strings.HasPrefix(e.Name(), "wwn-") || strings.HasPrefix(e.Name(), "nvme-eui") {
			continue
		}
		dev := path.Join(dir, target)
		if out[dev] == "" {
			out[dev] = path.Join(dir, e.Name())
		}
	}
	return out
}

func size(n int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	v, i := float64(n), 0
	for v >= 1000 && i < len(units)-1 {
		v /= 1000
		i++
	}
	return strconv.FormatFloat(v, 'f', -1, 64)[:min(len(strconv.FormatFloat(v, 'f', -1, 64)), 5)] + units[i]
}

// ---- configuration observations ----

const observeTimeout = 10 * time.Minute

// observe collects what the newest version of a configuration is missing, until
// only operator input is left, and stores the result as one new version.
func (c *Catalog) observe(ctx context.Context, r *tasks.Run) (any, error) {
	in, err := tasks.Input[records.ConfigObserveInput](r)
	if err != nil {
		return nil, err
	}
	result := records.ConfigObserveResult{Collected: []string{}, Failed: map[string]string{}}
	have := map[string]records.Observation{}
	refresh := in.Names
	for round := 0; ; round++ {
		cfg, err := c.Configuration(ctx, records.VersionRef{ID: in.Configuration.ID})
		if err != nil {
			return nil, err
		}
		if cfg.Recipe == nil {
			return nil, errors.New("only recipe configurations have observations")
		}
		work := clone(cfg)
		for _, n := range refresh {
			delete(work.Collected.Observations, n)
		}
		missing, input, rec, err := c.missing(ctx, work)
		if err != nil {
			return nil, err
		}
		for n, o := range have {
			if req, ok := missing[n]; ok && req.Hash() == o.InputHash {
				input.Collected.Observations[n] = o
			}
		}
		missing = input.Missing()
		names := make([]string, 0, len(missing))
		for n := range missing {
			if result.Failed[n] == "" {
				names = append(names, n)
			}
		}
		if len(names) == 0 {
			break
		}
		sort.Strings(names)
		for _, n := range names {
			r.Log.Info("collecting observation", "name", n, "type", missing[n].Type)
			octx, cancel := context.WithTimeout(ctx, observeTimeout)
			o, err := c.collect(octx, r, rec, n, missing[n])
			cancel()
			if ctx.Err() != nil {
				return nil, context.Cause(ctx)
			}
			if err != nil {
				r.Log.Error("observation failed", "name", n, "error", err)
				result.Failed[n] = err.Error()
				continue
			}
			have[n] = o
			result.Collected = append(result.Collected, n)
		}
	}
	// Another version may appear while this runs; the results that still match its
	// inputs are kept.
	var next records.Configuration
	for attempt := 0; ; attempt++ {
		next, err = c.revise(ctx, in.Configuration.ID, Change{Refresh: succeeded(refresh, have)}, func(i *recipe.Input) {
			for changed := true; changed; {
				changed = false
				for n, req := range i.Missing() {
					if o, ok := have[n]; ok && o.InputHash == req.Hash() {
						i.Collected.Observations[n] = o
						changed = true
					}
				}
			}
		})
		if err == nil {
			break
		}
		if !errors.Is(err, store.ErrConflict) || attempt == 5 {
			return nil, err
		}
	}
	result.Configuration = next.VersionRef
	if len(result.Failed) > 0 {
		list := make([]string, 0, len(result.Failed))
		for n, e := range result.Failed {
			list = append(list, n+": "+e)
		}
		sort.Strings(list)
		return result, fmt.Errorf("some observations failed: %s", strings.Join(list, "; "))
	}
	return result, nil
}

// succeeded keeps an old value when refreshing it failed.
func succeeded(names []string, have map[string]records.Observation) []string {
	var out []string
	for _, n := range names {
		if _, ok := have[n]; ok {
			out = append(out, n)
		}
	}
	return out
}

func (c *Catalog) collect(ctx context.Context, r *tasks.Run, rec records.Recipe, name string, q recipe.Request) (records.Observation, error) {
	o := records.Observation{InputHash: q.Hash()}
	done := func(output any, err error) (records.Observation, error) {
		if err != nil {
			return o, err
		}
		raw, err := json.Marshal(output) // the same types as after a round trip through NATS
		if err != nil {
			return o, err
		}
		o.CollectedAt = time.Now().UTC()
		return o, json.Unmarshal(raw, &o.Output)
	}
	host := func(in records.ObserveInput) (records.Observation, error) {
		o.Host = q.Host
		var out any
		err := r.RunChild(ctx, q.Host, name+"-"+o.InputHash[:8], records.TaskObserve, in, &out)
		return done(out, err)
	}
	switch q.Type {
	case recipe.ClusterHosts:
		return done(c.clusterHosts(ctx))
	case recipe.ClusterRepos:
		list, err := c.D.S().Repos.List(ctx)
		return done(store.Values(list), err)
	case recipe.HostDisks:
		return host(records.ObserveInput{Kind: "disks"})
	case recipe.HostHardware:
		return host(records.ObserveInput{Kind: "hardware", NoFileSystems: q.NoFileSystems})
	case recipe.HostAgeKey:
		return host(records.ObserveInput{Kind: "age-key"})
	}
	pin, err := c.reference(ctx, q.Repo)
	if err != nil {
		return o, err
	}
	repo, err := c.Checkout(ctx, pin)
	if err != nil {
		return o, err
	}
	o.Repo = &pin
	if q.Type == recipe.RepoFile {
		return done(c.Git.ReadFile(repo.ID, pin.SHA, path.Join(pin.RootDir, q.Path)))
	}
	dir, cleanup, err := c.Git.Worktree(ctx, repo.ID, pin.SHA)
	if err != nil {
		return o, err
	}
	defer cleanup()
	log := r.Writer()
	defer log.Close()
	var out strings.Builder
	err = c.D.Exec.Run(ctx, sysexec.Cmd{Name: "bash", Args: []string{"-euc", q.Cmd}, Dir: path.Join(dir, pin.RootDir), Stdout: &out, Stderr: log,
		Env: []string{"NIX_CONFIG=extra-experimental-features = nix-command flakes"}})
	var v any
	if json.Unmarshal([]byte(out.String()), &v) != nil {
		v = strings.TrimSpace(out.String())
	}
	return done(v, err)
}

type clusterHost struct {
	ID          string              `json:"id"`
	Name        string              `json:"name"`
	System      string              `json:"system"`
	Environment records.Environment `json:"environment"`
}

func (c *Catalog) clusterHosts(ctx context.Context) ([]clusterHost, error) {
	members, err := c.D.S().Members.List(ctx)
	if err != nil {
		return nil, err
	}
	out := []clusterHost{}
	for _, m := range store.Values(members) {
		h, _ := c.D.S().Hosts.Get(ctx, m.NodeID)
		out = append(out, clusterHost{ID: m.NodeID, Name: m.Name, System: h.Value.System, Environment: h.Value.Environment})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// reference resolves the repository of an observation: a pin, a tracked id, or a
// url that becomes tracked.
func (c *Catalog) reference(ctx context.Context, ref map[string]any) (records.RepoPin, error) {
	text := func(k string) string { s, _ := ref[k].(string); return s }
	id := text("id")
	if id == "" {
		r, err := c.AddRepo(ctx, records.Repo{URL: text("url"), Ref: text("ref"), RootDir: text("rootDir"), Dependency: true})
		if err != nil {
			return records.RepoPin{}, err
		}
		id = r.ID
	}
	sha := text("sha")
	if sha == "" {
		if _, err := c.D.S().RepoStatus.Get(ctx, id); errors.Is(err, store.ErrNotFound) {
			// The leader has not fetched it yet; this host can.
			r, err := c.D.S().Repos.Get(ctx, id)
			if err != nil {
				return records.RepoPin{}, err
			}
			if sha, err = c.Git.Fetch(ctx, r.Value); err != nil {
				return records.RepoPin{}, err
			}
		}
	}
	return c.Pin(ctx, id, sha)
}

// ---- publication ----

func (c *Catalog) publish(ctx context.Context, r *tasks.Run) (any, error) {
	in, err := tasks.Input[records.PublishInput](r)
	if err != nil {
		return nil, err
	}
	cfg, err := c.Configuration(ctx, in.Configuration)
	if err != nil {
		return nil, err
	}
	if cfg.Recipe == nil {
		return nil, errors.New("this configuration already exists in Git")
	}
	src, rendered, err := c.Source(ctx, cfg)
	if err != nil {
		return nil, err
	}
	sha, err := c.rekey(ctx, r, src, cfg, in.Message)
	if err != nil {
		return nil, err
	}
	result := records.PublishResult{CommitSHA: sha, Branch: src.Repo.Ref}
	r.Log.Info("publishing", "commit", sha, "files", len(rendered.Files), "mode", in.Mode)
	if in.Mode == "commit" {
		if err := c.Git.Push(ctx, src.Repo, sha, src.Repo.Ref); err != nil {
			return nil, fmt.Errorf("push to %s (retarget the configuration if the branch moved): %w", src.Repo.Ref, err)
		}
		_, _ = c.D.S().Repos.Update(ctx, src.Repo.ID, func(v *records.Repo) error { v.RefreshAt = time.Now().UTC(); return nil })
		return result, nil
	}
	result.Branch = fmt.Sprintf("nixmox/%s-v%d-%s", branchName(cfg.Name), cfg.Version, sha[:8])
	if err := c.Git.Push(ctx, src.Repo, sha, result.Branch); err != nil {
		return nil, err
	}
	web, hosted := githubURL(src.Repo.URL)
	if !hosted {
		r.Log.Warn("the branch was pushed; open the pull request on the Git host", "branch", result.Branch)
		return result, nil
	}
	result.CompareURL = web + "/compare/" + src.Repo.Ref + "..." + result.Branch + "?expand=1"
	if !sysexec.Exists("gh") {
		r.Log.Warn("gh is not installed; open the pull request with the compare URL", "url", result.CompareURL)
		return result, nil
	}
	url, err := sysexec.Text(ctx, c.D.Exec, "gh", "pr", "create", "--repo", strings.TrimPrefix(web, "https://github.com/"),
		"--base", src.Repo.Ref, "--head", result.Branch, "--title", message(cfg, in.Message), "--body", "Rendered by Nixmox.")
	if err != nil {
		r.Log.Warn("the branch was pushed, but gh could not open the pull request", "url", result.CompareURL, "error", err)
		return result, nil
	}
	result.PullRequestURL, result.CompareURL = url, ""
	return result, nil
}

func message(cfg records.Configuration, custom string) string {
	if custom != "" {
		return custom
	}
	return fmt.Sprintf("%s: render version %d", cfg.Name, cfg.Version)
}

func branchName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return '-'
	}, s)
}

func githubURL(url string) (string, bool) {
	url = strings.TrimSuffix(url, ".git")
	for _, p := range []string{"https://github.com/", "git@github.com:", "ssh://git@github.com/"} {
		if rest, ok := strings.CutPrefix(url, p); ok {
			return "https://github.com/" + rest, true
		}
	}
	return "", false
}

// rekey re-encrypts the secrets named by updateSops for their new recipients, and
// applies a custom message. It needs a key on this host that can decrypt them.
func (c *Catalog) rekey(ctx context.Context, r *tasks.Run, src Source, cfg records.Configuration, custom string) (string, error) {
	rec, err := c.Recipe(ctx, *cfg.Recipe)
	if err != nil {
		return "", err
	}
	data := input(rec, cfg).Data()
	var files []string
	for _, o := range rec.SourceDefinition.Outputs {
		if o.UpdateSops == nil {
			continue
		}
		for _, rule := range o.UpdateSops.Rules {
			f, err := recipe.Text(rule, data)
			if err != nil {
				return "", err
			}
			if _, err := c.Git.ReadFile(src.Repo.ID, src.SHA, path.Join(src.Repo.RootDir, f)); err == nil {
				files = append(files, f)
			}
		}
	}
	if len(files) == 0 && custom == "" {
		return src.SHA, nil
	}
	dir, cleanup, err := c.Git.Worktree(ctx, src.Repo.ID, src.SHA)
	if err != nil {
		return "", err
	}
	defer cleanup()
	log := r.Writer()
	defer log.Close()
	for _, f := range files {
		cmd := sysexec.Cmd{Name: "sops", Args: []string{"updatekeys", "--yes", f}, Dir: path.Join(dir, src.Repo.RootDir), Stdout: log, Stderr: log,
			Env: []string{"SOPS_AGE_SSH_PRIVATE_KEY_FILE=" + c.D.Config.SSHHostKey}}
		if err := c.D.Exec.Run(ctx, cmd); err != nil {
			return "", fmt.Errorf("re-encrypt %s for the new host: %w", f, err)
		}
	}
	return c.Git.CommitAll(ctx, src.Repo.ID, dir, message(cfg, custom))
}
