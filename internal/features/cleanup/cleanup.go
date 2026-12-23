// Package cleanup closes tasks whose host has been gone too long to report.
package cleanup

import (
	"context"
	"errors"
	"time"

	"nixmox/internal/daemon"
	"nixmox/internal/loop"
	"nixmox/internal/records"
	"nixmox/internal/store"
	"nixmox/internal/tasks"
)

const (
	grace = 30 * time.Minute
	every = time.Minute
)

func Components() []daemon.Component {
	return []daemon.Component{{Name: "cleanup", When: daemon.Leader, Run: func(ctx context.Context, d *daemon.Daemon) error {
		return loop.Every(ctx, every, func(ctx context.Context) error {
			err := sweep(ctx, d.S(), time.Now(), grace)
			if ctx.Err() != nil {
				return nil
			}
			return err
		})
	}}}
}

func sweep(ctx context.Context, s *store.Stores, now time.Time, grace time.Duration) error {
	all, err := s.Tasks.List(ctx)
	if err != nil {
		return err
	}
	for _, t := range store.Values(all) {
		if t.Status.Done() || t.Owner() == records.ClusterOwner {
			continue
		}
		h, err := s.Hosts.Get(ctx, t.HostID)
		gone := errors.Is(err, store.ErrNotFound) // removed from the cluster
		if err != nil && !gone {
			return err
		}
		if gone && now.Sub(t.CreatedAt) > grace || !gone && now.Sub(h.Value.SeenAt) > grace {
			if err := tasks.Close(ctx, s, t.ID, records.Unknown, "the host has been offline for more than "+grace.String()); err != nil {
				return err
			}
		}
	}
	return nil
}
