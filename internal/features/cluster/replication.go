package cluster

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"nixmox/internal/ctl"
	"nixmox/internal/daemon"
	"nixmox/internal/records"
	"nixmox/internal/store"
)

// Topology is the server set derived from intent and observation.
type Topology struct {
	StableHosts int
	Placeable   []string // servers that should hold replicas
	Known       []string // every server reported by a host
}

// ReadTopology combines member intents with the server names hosts reported.
// A host that sleeps keeps its place, so going offline moves no data; a server
// that left the metadata group does not.
func ReadTopology(ctx context.Context, d *daemon.Daemon) (Topology, error) {
	var t Topology
	s := d.S()
	inGroup := func(string) bool { return true }
	if meta, err := d.NATS.Meta(); err == nil {
		inGroup = meta.Has
	}
	members, err := s.Members.List(ctx)
	if err != nil {
		return t, err
	}
	hosts, err := s.Hosts.List(ctx)
	if err != nil {
		return t, err
	}
	observed := map[string]records.Host{}
	for _, h := range hosts {
		observed[h.Key] = h.Value
	}
	for _, m := range members {
		if m.Value.IsStable() {
			t.StableHosts++
		}
		h := observed[m.Key]
		for _, k := range records.ServerKinds {
			st := h.Servers.Of(k)
			if st.Name == "" {
				continue
			}
			t.Known = append(t.Known, st.Name)
			if m.Value.Servers.Get(k) == records.ServerRun && st.State == records.StateHealthy && inGroup(st.Name) {
				t.Placeable = append(t.Placeable, st.Name)
			}
		}
	}
	return t, nil
}

// Replicas is the replication policy.
func (t Topology) Replicas(critical bool) int {
	want := 3
	if critical && t.StableHosts >= 5 {
		want = 5
	}
	return max(1, min(want, len(t.Placeable)))
}

func isCritical(stream string) bool {
	return slices.ContainsFunc(store.Buckets, func(b store.Bucket) bool { return b.Critical && "KV_"+b.Name == stream })
}

type placement struct {
	config  jetstream.StreamConfig
	servers []string
	current bool
}

func streamPlacements(ctx context.Context, js jetstream.JetStream) ([]placement, error) {
	var out []placement
	list := js.ListStreams(ctx)
	for info := range list.Info() {
		p := placement{config: info.Config}
		if c := info.Cluster; c != nil {
			online := 0
			p.current = c.Leader != ""
			if c.Leader != "" {
				p.servers = append(p.servers, c.Leader)
				online++
			}
			for _, r := range c.Replicas {
				p.servers = append(p.servers, r.Name)
				// A sleeping host's replica may lag, as long as a majority is present.
				p.current = p.current && (r.Current || r.Offline)
				if !r.Offline {
					online++
				}
			}
			p.current = p.current && online > info.Config.Replicas/2
		}
		out = append(out, p)
	}
	if err := list.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("no streams visible")
	}
	return out, nil
}

// PlacementReady returns nil once every stream has its target replica count, all
// online replicas are current, and none is on an excluded server.
func PlacementReady(ctx context.Context, d *daemon.Daemon, exclude ...string) error {
	t, err := ReadTopology(ctx, d)
	if err != nil {
		return err
	}
	streams, err := streamPlacements(ctx, d.S().JS)
	if err != nil {
		return err
	}
	var waiting []string
	for _, p := range streams {
		name := p.config.Name
		switch {
		case slices.ContainsFunc(p.servers, func(n string) bool { return slices.Contains(exclude, n) }):
			waiting = append(waiting, name+" must move")
		case p.config.Replicas != t.Replicas(isCritical(name)), len(p.servers) != p.config.Replicas:
			waiting = append(waiting, fmt.Sprintf("%s has %d of %d replicas", name, len(p.servers), t.Replicas(isCritical(name))))
		case !p.current:
			waiting = append(waiting, name+" is catching up")
		}
	}
	if len(waiting) > 0 {
		return fmt.Errorf("replicas not settled: %s", strings.Join(waiting, ", "))
	}
	return nil
}

// replication converges replica counts and moves replicas off servers that are
// draining. Membership handlers only change intents and wait for the result.
func replication(ctx context.Context, d *daemon.Daemon) error {
	s := d.S()
	settled := "" // topology the last complete pass agreed with
	checked := time.Time{}
	reconcile := func(ctx context.Context, _ string) error {
		t, err := ReadTopology(ctx, d)
		if err != nil {
			return err
		}
		// A server without a route to another one cannot start a new replica group, so
		// changing replicas now would stop every stream. This happens after a disaster,
		// until the bootstrap server runs.
		if len(t.Placeable) < 2 {
			return nil
		}
		// Heartbeats wake this often. Only a changed topology needs a full pass.
		if fmt.Sprint(t) == settled && time.Since(checked) < 2*time.Minute {
			return nil
		}
		streams, err := streamPlacements(ctx, s.JS)
		if err != nil {
			return ctl.ErrRecheck // some stream has no leader yet
		}
		moving := false
		for _, p := range streams {
			busy, err := place(ctx, d, t, p)
			if err != nil {
				slog.Debug("replica placement", "stream", p.config.Name, "error", err)
			}
			moving = moving || busy || err != nil
		}
		if moving {
			settled = ""
			return ctl.ErrRecheck
		}
		settled, checked = fmt.Sprint(t), time.Now()
		return nil
	}
	return ctl.Run(ctx, "replication", 30*time.Second, reconcile,
		ctl.Watch(s.Members, ">", ctl.ToKey("streams")),
		ctl.Watch(s.Hosts, ">", ctl.ToKey("streams")),
		ctl.Resync(time.Minute),
	)
}

// place takes one step for one stream and reports whether it is still moving.
func place(ctx context.Context, d *daemon.Daemon, t Topology, p placement) (busy bool, err error) {
	want := t.Replicas(isCritical(p.config.Name))
	if p.config.Replicas != want {
		cfg := p.config
		cfg.Replicas = want
		_, err := d.S().JS.UpdateStream(ctx, cfg)
		return true, err
	}
	if len(p.servers) != want {
		return true, nil // a move is in flight; asking again would restart it
	}
	for _, server := range p.servers {
		if slices.Contains(t.Known, server) && !slices.Contains(t.Placeable, server) {
			// One replica at a time keeps the group available.
			return true, d.Link().EvacuateStream(ctx, p.config.Name, server)
		}
	}
	return false, nil
}
