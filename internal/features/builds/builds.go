// Package builds runs Nix builds as tasks and moves their results between hosts
// through the cluster cache.
package builds

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"nixmox/internal/daemon"
	"nixmox/internal/features/catalog"
	"nixmox/internal/nix"
	"nixmox/internal/records"
	"nixmox/internal/store"
	"nixmox/internal/tasks"
)

type Builder struct{ Catalog *catalog.Catalog }

// keepRoots is how many builds stay protected from garbage collection.
const keepRoots = 10

const rootDir = "/nix/var/nix/gcroots/nixmox"

func (b Builder) Handlers() []tasks.Handler {
	return []tasks.Handler{{Type: records.TaskBuild, Persist: true, Run: b.build}}
}

// Cache returns the cluster cache as this host's Nix should use it.
func Cache(ctx context.Context, d *daemon.Daemon) nix.Cache {
	c, err := d.S().Cluster.Get(ctx, store.KeyIdentity)
	if err != nil {
		slog.Warn("building without the cluster cache", "error", err)
		return nix.Cache{}
	}
	return nix.Cache{URL: "http://127.0.0.1:" + strconv.Itoa(d.Config.HTTPPort()) + "/cache", PublicKey: c.Value.CachePublicKey}
}

// Client returns a Nix client that logs and reports progress to a task. The
// returned function flushes the log.
func Client(ctx context.Context, r *tasks.Run, phase string) (nix.Client, func()) {
	w := r.Writer()
	return nix.Client{Exec: r.D().Exec, Cache: Cache(ctx, r.D()), Log: w,
		On: func(p *records.BuildProgress) { r.Progress(phase, p) }}, func() { w.Close() }
}

func (b Builder) build(ctx context.Context, r *tasks.Run) (any, error) {
	in, err := tasks.Input[records.BuildInput](r)
	if err != nil {
		return nil, err
	}
	if len(in.Installables) == 0 {
		return nil, errors.New("nothing to build")
	}
	var src catalog.Source
	if in.Configuration != nil {
		cfg, err := b.Catalog.Configuration(ctx, *in.Configuration)
		if err != nil {
			return nil, err
		}
		if src, _, err = b.Catalog.Source(ctx, cfg); err != nil {
			return nil, err
		}
	} else {
		repo, err := b.Catalog.Checkout(ctx, in.TargetRepo)
		if err != nil {
			return nil, err
		}
		dir := filepath.Join(in.TargetRepo.RootDir, in.FlakeDir)
		src = catalog.Source{Repo: repo, SHA: in.TargetRepo.SHA, URL: b.Catalog.Git.FlakeURL(repo.ID, in.TargetRepo.SHA, dir)}
	}
	client, flush := Client(ctx, r, "building")
	defer flush()
	out := records.BuildResult{StorePaths: []string{}}
	for i, attr := range in.Installables {
		r.Log.Info("building", "installable", attr, "commit", src.SHA)
		p, err := client.Build(ctx, src.URL, attr)
		if err != nil {
			return nil, err
		}
		if err := client.Root(ctx, filepath.Join(rootDir, r.Task().ID+"-"+strconv.Itoa(i)), p); err != nil {
			r.Log.Warn("the result is not protected from garbage collection", "error", err)
		}
		out.StorePaths = append(out.StorePaths, p)
	}
	prune()
	return out, nil
}

// prune drops the oldest roots, so builds do not fill the disk forever.
func prune() {
	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return
	}
	age := func(e os.DirEntry) int64 {
		if i, err := e.Info(); err == nil {
			return i.ModTime().UnixNano()
		}
		return 0
	}
	sort.Slice(entries, func(i, j int) bool { return age(entries[i]) > age(entries[j]) })
	for _, e := range entries[min(keepRoots, len(entries)):] {
		os.Remove(filepath.Join(rootDir, e.Name()))
	}
}

// Run builds on another host (or this one) as a child task and makes the listed
// results available here. Results that are not wanted stay on the build host.
func Run(ctx context.Context, r *tasks.Run, host, role string, in records.BuildInput, want ...int) ([]string, error) {
	if host == "" {
		host = r.D().HostID
	}
	var out records.BuildResult
	if err := r.RunChild(ctx, host, role, records.TaskBuild, in, &out); err != nil {
		return nil, err
	}
	if len(out.StorePaths) != len(in.Installables) {
		return nil, fmt.Errorf("the build returned %d of %d results", len(out.StorePaths), len(in.Installables))
	}
	if host == r.D().HostID {
		return out.StorePaths, nil
	}
	client, flush := Client(ctx, r, "copying")
	defer flush()
	for _, i := range want {
		r.Log.Info("copying from the cluster cache", "path", out.StorePaths[i])
		if err := client.Realise(ctx, out.StorePaths[i], ""); err != nil {
			return nil, err
		}
	}
	return out.StorePaths, nil
}
