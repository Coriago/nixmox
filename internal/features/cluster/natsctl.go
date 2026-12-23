package cluster

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"nixmox/internal/ctl"
	"nixmox/internal/daemon"
	"nixmox/internal/localstate"
	"nixmox/internal/loop"
	"nixmox/internal/natsrv"
	"nixmox/internal/records"
	"nixmox/internal/store"
)

func probe(hostID string) *nats.Msg {
	m := nats.NewMsg("logs.probe." + hostID)
	return m
}

// startServer runs one server under its persisted incarnation name.
func startServer(ctx context.Context, d *daemon.Daemon, k records.ServerKind) error {
	c := d.Local.Get().Cluster
	if c == nil {
		return errors.New("not in a cluster")
	}
	name := *c.ServerNames.Of(k)
	if name == "" {
		name = d.HostID + "-" + records.NewID()[:8]
		if k == records.Bootstrap {
			name = "bootstrap-" + name
		}
		if err := d.Local.UpdateCluster(func(c *localstate.Cluster) { *c.ServerNames.Of(k) = name }); err != nil {
			return err
		}
	}
	return d.NATS.Start(ctx, natsrv.Spec{Kind: k, Name: name, Cluster: c.ID, Routes: routes(d)})
}

// natsctl makes the local servers match this host's member record and reports
// what it did, naming the revision it acted on.
func natsctl(ctx context.Context, d *daemon.Daemon) error {
	s := d.S()
	reconcile := func(ctx context.Context, _ string) error {
		m, err := s.Members.Get(ctx, d.HostID)
		if errors.Is(err, store.ErrNotFound) {
			return nil // mirror decides whether this node was removed
		} else if err != nil {
			return err
		}
		var failed error
		for _, k := range records.ServerKinds {
			if err := ensureServer(ctx, d, k, m.Value.Servers.Get(k), m.Revision); err != nil {
				failed = errors.Join(failed, fmt.Errorf("%s server: %w", k, err))
			}
		}
		return failed
	}
	return ctl.Run(ctx, "natsctl", 3*time.Minute, reconcile,
		ctl.Watch(s.Members, d.HostID, ctl.ToKey("servers")),
		ctl.Local(d.NATS.Events, "servers"),
		ctl.Resync(time.Minute),
	)
}

func ensureServer(ctx context.Context, d *daemon.Daemon, k records.ServerKind, want records.ServerIntent, revision uint64) error {
	report := func(state records.ServerState, name string, cause error) error {
		_, err := d.S().Hosts.Update(ctx, d.HostID, func(h *records.Host) error {
			next := records.ServerStatus{State: state, Name: name, ForRevision: revision}
			if cause != nil {
				next.Error = cause.Error()
			}
			if *h.Servers.Of(k) == next {
				return store.ErrSkip
			}
			*h.Servers.Of(k) = next
			if k == records.Primary {
				h.Endpoints = endpoints(d)
			}
			return nil
		})
		return errors.Join(cause, err)
	}
	c := d.Local.Get().Cluster
	if c == nil {
		return nil
	}
	if !want.Running() {
		if d.NATS.Running(k) || *c.ServerNames.Of(k) != "" {
			// Forget the server first: after a crash here it must not start again.
			err := d.Local.UpdateCluster(func(c *localstate.Cluster) {
				c.Servers.Set(k, records.ServerStopped)
				*c.ServerNames.Of(k) = ""
			})
			if err != nil {
				return err
			}
			if err := d.NATS.Stop(k, true); err != nil {
				return report(records.StateFailed, "", err)
			}
		}
		return report(records.StateStopped, "", nil)
	}
	if !d.NATS.Running(k) {
		if err := d.Local.UpdateCluster(func(c *localstate.Cluster) { c.Servers.Set(k, want) }); err != nil {
			return err
		}
		if err := startServer(ctx, d, k); err != nil {
			return report(records.StateFailed, "", err)
		}
	}
	name := *d.Local.Get().Cluster.ServerNames.Of(k)
	hctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if err := loop.Until(hctx, 250*time.Millisecond, func(context.Context) (bool, error) { return true, d.NATS.Healthy(k) }); err != nil {
		return report(records.StateStarting, name, fmt.Errorf("not healthy: %w", err))
	}
	if k == records.Primary && d.Link().NC.ConnectedServerName() != name {
		if err := d.Link().Rehome(); err != nil {
			return err
		}
	}
	return report(records.StateHealthy, name, nil)
}
