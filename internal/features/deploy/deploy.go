// Package deploy activates configurations on running hosts.
package deploy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"nixmox/internal/features/builds"
	"nixmox/internal/features/catalog"
	"nixmox/internal/nix"
	"nixmox/internal/records"
	"nixmox/internal/tasks"
)

type Deployer struct{ Catalog *catalog.Catalog }

func (d Deployer) Handlers() []tasks.Handler {
	return []tasks.Handler{
		{Type: records.TaskDeployment, Persist: true, Run: d.deploy},
		{Type: records.TaskRollback, Persist: true, Run: rollback},
	}
}

// Assigned checks that this host is still meant to run the version of a task.
// The assignment can change while a task is queued or waits for review.
func Assigned(ctx context.Context, r *tasks.Run, want records.VersionRef) error {
	m, err := r.D().S().Members.Get(ctx, r.D().HostID)
	if err != nil {
		return err
	}
	if got := m.Value.Configuration; got == nil || *got != want {
		return errors.New("the host was assigned another configuration version in the meantime")
	}
	return nil
}

func (d Deployer) deploy(ctx context.Context, r *tasks.Run) (any, error) {
	in, err := tasks.Input[records.DeployInput](r)
	if err != nil {
		return nil, err
	}
	host := r.D()
	if host.Config.Environment == records.Installer {
		return nil, errors.New("this host runs an installer; use a fresh deployment")
	}
	cfg, err := d.Catalog.Configuration(ctx, in.Configuration)
	if err != nil {
		return nil, err
	}
	if err := Assigned(ctx, r, in.Configuration); err != nil {
		return nil, err
	}
	path, err := tasks.Once(ctx, r, "storePath", func() (string, error) {
		paths, err := builds.Run(ctx, r, in.BuildHostID, "build", records.BuildInput{
			Configuration: &in.Configuration, TargetRepo: cfg.TargetRepo, FlakeDir: cfg.FlakeDir, Installables: []string{catalog.SystemAttr(cfg, "toplevel")},
		}, 0)
		if err != nil {
			return "", err
		}
		return paths[0], nil
	})
	if err != nil {
		return nil, err
	}
	// Activating a system without the daemon would cut this host off for good.
	if _, err := os.Stat(filepath.Join(path, "etc/systemd/system/nixmox.service")); err != nil {
		return nil, fmt.Errorf("configuration %s does not enable services.nixmox", cfg.Name)
	}
	client, flush := builds.Client(ctx, r, "activating")
	defer flush()
	current, err := nix.Current()
	if err != nil {
		return nil, err
	}
	if !r.Load("activating", new(bool)) {
		if err := d.review(ctx, r, client, current, path, in.AutoApprove); err != nil {
			return nil, err
		}
		if err := Assigned(ctx, r, in.Configuration); err != nil {
			return nil, err
		}
		if now, err := nix.Current(); err != nil || now.StorePath != current.StorePath {
			return nil, errors.New("the running system changed after the review; deploy again")
		}
		if err := r.Checkpoint(ctx, "activating", true); err != nil {
			return nil, err
		}
	} else if current.StorePath == path {
		return records.DeployResult{Generation: current.Generation, StorePath: path}, nil
	}
	r.Progress("activating", nil)
	r.Log.Info("activating", "path", path)
	now, err := client.Activate(ctx, "nixmox-switch-"+r.Task().ID, records.Generation{StorePath: path})
	return records.DeployResult{Generation: now.Generation, StorePath: now.StorePath}, err
}

func (d Deployer) review(ctx context.Context, r *tasks.Run, client nix.Client, current records.Generation, path string, approve bool) error {
	before, err := client.Closure(ctx, current.StorePath)
	if err != nil {
		return err
	}
	after, err := client.Closure(ctx, path)
	if err != nil {
		return err
	}
	out := records.Output{ID: "review-" + r.Task().ID, Kind: "deployment-diff", Current: current,
		Proposed: records.Generation{StorePath: path}, Packages: nix.Diff(before, after)}
	if approve {
		return r.AttachOutput(ctx, out)
	}
	return r.AwaitReview(ctx, out)
}

func rollback(ctx context.Context, r *tasks.Run) (any, error) {
	if r.D().Config.Environment == records.Installer {
		return nil, errors.New("this host runs an installer")
	}
	// The target is fixed once, so an interrupted rollback does not go back twice.
	target, err := tasks.Once(ctx, r, "target", nix.Previous)
	if err != nil {
		return nil, err
	}
	current, err := nix.Current()
	if err != nil {
		return nil, err
	}
	if current != target {
		if _, err := os.Stat(filepath.Join(target.StorePath, "etc/systemd/system/nixmox.service")); err != nil {
			return nil, errors.New("the previous generation does not run nixmox; this host would leave the cluster")
		}
		client, flush := builds.Client(ctx, r, "activating")
		defer flush()
		r.Log.Info("rolling back", "generation", target.Generation, "path", target.StorePath)
		if current, err = client.Activate(ctx, "nixmox-switch-"+r.Task().ID, target); err != nil {
			return nil, err
		}
	}
	return records.DeployResult{Generation: current.Generation, StorePath: current.StorePath}, nil
}
