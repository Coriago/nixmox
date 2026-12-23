// Package cluster connects a node to its cluster and keeps local NATS servers,
// host records and replica placement in line with the shared records.
package cluster

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"nixmox/internal/ctl"
	"nixmox/internal/daemon"
	"nixmox/internal/localstate"
	"nixmox/internal/loop"
	"nixmox/internal/nixkey"
	"nixmox/internal/records"
	"nixmox/internal/safe"
	"nixmox/internal/store"
)

func Components() []daemon.Component {
	return []daemon.Component{
		// Registered first, so it is stopped last and the connection outlives its users.
		{Name: "cluster/connect", When: daemon.InCluster, Run: connect},
		{Name: "cluster/leadership", When: daemon.Joined, Run: leadership},
		{Name: "cluster/natsctl", When: daemon.Joined, Run: natsctl},
		{Name: "cluster/mirror", When: daemon.Joined, Run: mirror},
		{Name: "cluster/reporter", When: daemon.Joined, Run: reporter},
		{Name: "cluster/replication", When: daemon.Leader, Run: replication},
	}
}

// Create makes this unjoined node the first member of a new cluster.
func Create(d *daemon.Daemon, name string) error {
	if d.State().InCluster {
		return errors.New("this node is already in a cluster")
	}
	if name == "" {
		return errors.New("a cluster name is required")
	}
	return d.Enter(localstate.Cluster{
		ID: records.NewID(), Name: name, Status: records.Stable, StableCount: 1, Creating: true,
		Servers: records.ServerIntents{Primary: records.ServerRun, Bootstrap: records.ServerRun},
	})
}

// connect starts the servers this node ran before, connects the client, and holds
// both until the node leaves the cluster or the daemon stops.
func connect(ctx context.Context, d *daemon.Daemon) error {
	defer func() {
		if l := d.Link(); l != nil {
			d.SetState(func(s *daemon.State) { s.Joined, s.Leader = false, false })
			d.SetConnection(nil, nil)
			l.Close()
		}
		left := d.Local.Get().Cluster == nil
		if err := d.NATS.StopAll(left); err != nil {
			slog.Error("stop NATS servers", "error", err)
		}
	}()
	c := *d.Local.Get().Cluster
	// Startup bootstrap election: a lone member-stable host always owns the
	// bootstrap; otherwise ownership is whatever was persisted.
	if c.Status == records.Stable && c.StableCount <= 1 {
		c.Servers.Bootstrap = records.ServerRun
		if err := d.Local.UpdateCluster(func(p *localstate.Cluster) { p.Servers.Bootstrap = records.ServerRun }); err != nil {
			return err
		}
	}
	for _, k := range records.ServerKinds {
		if c.Servers.Get(k).Running() {
			if err := startServer(ctx, d, k); err != nil {
				return err
			}
		}
	}
	link, err := d.NATS.Connect(ctx, d.HostID, func() []string { return natsCandidates(d) })
	if err != nil {
		return err
	}
	stores, err := store.New(link.NC)
	if err != nil {
		link.Close()
		return err
	}
	if c.Creating {
		if err := loop.Until(ctx, time.Second, func(ctx context.Context) (bool, error) { return true, initialize(ctx, d, stores) }); err != nil {
			link.Close()
			return err
		}
		if err := d.Local.UpdateCluster(func(p *localstate.Cluster) { p.Creating = false }); err != nil {
			link.Close()
			return err
		}
	}
	// Components assume the records are readable.
	err = loop.Until(ctx, time.Second, func(ctx context.Context) (bool, error) {
		e, err := stores.Cluster.Get(ctx, store.KeyIdentity)
		if err == nil && e.Value.ID != c.ID {
			return false, fmt.Errorf("connected to cluster %s, expected %s", e.Value.ID, c.ID)
		}
		return err == nil, err
	})
	if err != nil {
		link.Close()
		return err
	}
	d.SetConnection(link, stores)
	d.SetState(func(s *daemon.State) { s.Joined = s.InCluster })
	<-ctx.Done()
	return nil
}

// initialize writes the first records of a new cluster. It can be repeated.
func initialize(ctx context.Context, d *daemon.Daemon, s *store.Stores) error {
	c := d.Local.Get().Cluster
	if err := s.Create(ctx, 2); err != nil {
		return err
	}
	secret, public, err := nixkey.Generate("nixmox-" + c.ID)
	if err != nil {
		return err
	}
	if _, err := s.Secrets.Create(ctx, store.KeySecrets, records.ClusterSecrets{CacheSigningKey: secret}); errors.Is(err, store.ErrExists) {
		e, err := s.Secrets.Get(ctx, store.KeySecrets)
		if err != nil {
			return err
		}
		if public, err = nixkey.Public(e.Value.CacheSigningKey); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	now := time.Now().UTC()
	_, err = s.Members.Create(ctx, d.HostID, records.Member{
		NodeID: d.HostID, Name: d.Local.Get().Name, ClusterID: c.ID, Status: records.Stable, Servers: c.Servers, JoinedAt: now,
	})
	if err != nil && !errors.Is(err, store.ErrExists) {
		return err
	}
	_, err = s.Cluster.Create(ctx, store.KeyIdentity, records.Cluster{
		ID: c.ID, Name: c.Name, CreatedByNodeID: d.HostID, CreatedAt: now, CachePublicKey: public,
	})
	if err != nil && !errors.Is(err, store.ErrExists) {
		return err
	}
	return nil
}

// natsCandidates lists client URLs of member-stable hosts, overlay first.
func natsCandidates(d *daemon.Daemon) []string {
	c := d.Local.Get().Cluster
	if c == nil {
		return nil
	}
	var overlay, lan []string
	for _, p := range c.Peers {
		for _, e := range p.Endpoints {
			if !p.Stable || p.NodeID == d.HostID || e.NATSClient == "" {
				continue
			}
			if e.Network == "overlay" {
				overlay = append(overlay, e.NATSClient)
			} else {
				lan = append(lan, e.NATSClient)
			}
		}
	}
	return append(overlay, lan...)
}

func routes(d *daemon.Daemon) []string {
	var out []string
	if c := d.Local.Get().Cluster; c != nil {
		for _, p := range c.Peers {
			for _, e := range p.Endpoints {
				if p.Stable && p.NodeID != d.HostID && e.NATSRoute != "" {
					out = append(out, e.NATSRoute)
				}
			}
		}
	}
	return out
}

// leadership follows JetStream metadata leadership of the local servers. This
// reads in-process state, so it costs nothing on the network.
func leadership(ctx context.Context, d *daemon.Daemon) error {
	defer d.SetState(func(s *daemon.State) { s.Leader = false })
	return loop.Every(ctx, 500*time.Millisecond, func(context.Context) error {
		if leader := d.NATS.Leader(); leader != d.State().Leader {
			d.SetState(func(s *daemon.State) { s.Leader = leader })
		}
		return nil
	})
}

// mirror copies what this node needs at its next start into local state, and
// leaves the cluster when its member record has been removed.
func mirror(ctx context.Context, d *daemon.Daemon) error {
	s := d.S()
	missing := 0
	reconcile := func(ctx context.Context, _ string) error {
		self, err := s.Members.Get(ctx, d.HostID)
		if errors.Is(err, store.ErrNotFound) {
			// Only a readable cluster that lists other members proves removal.
			members, lerr := s.Members.List(ctx)
			if lerr != nil {
				return lerr
			}
			if missing++; len(members) > 0 && missing >= 3 {
				return d.Leave("member record was removed")
			}
			return errors.New("own member record is missing")
		} else if err != nil {
			return err
		}
		missing = 0
		members, err := s.Members.List(ctx)
		if err != nil {
			return err
		}
		hosts, err := s.Hosts.List(ctx)
		if err != nil {
			return err
		}
		stable := 0
		peers := []records.Peer{}
		for _, m := range members {
			if m.Value.IsStable() {
				stable++
			}
			for _, h := range hosts {
				if h.Key == m.Key && h.Key != d.HostID {
					p := records.Peer{NodeID: m.Key, Name: m.Value.Name, Stable: m.Value.IsStable(), Endpoints: h.Value.Endpoints}
					for _, k := range records.ServerKinds {
						if n := h.Value.Servers.Of(k).Name; n != "" {
							p.Servers = append(p.Servers, n)
						}
					}
					peers = append(peers, p)
				}
			}
		}
		have := d.Local.Get().Cluster
		if have == nil {
			return nil
		}
		if len(peers) == 0 && len(members) > 1 {
			return nil // host records are not written yet; keep what enrollment provided
		}
		if have.Status == self.Value.Status && have.StableCount == stable && have.Servers == self.Value.Servers && peersEqual(have.Peers, peers) {
			return nil
		}
		err = d.Local.UpdateCluster(func(c *localstate.Cluster) {
			c.Status, c.StableCount, c.Servers, c.Peers = self.Value.Status, stable, self.Value.Servers, peers
		})
		if err == nil {
			repairRoutes(d)
		}
		return err
	}
	return ctl.Run(ctx, "mirror", 20*time.Second, reconcile,
		ctl.Watch(s.Members, ">", ctl.ToKey("self")),
		ctl.Watch(s.Hosts, ">", ctl.ToKey("self")),
		ctl.Resync(2*time.Minute),
	)
}

func peersEqual(a, b []records.Peer) bool {
	return slices.EqualFunc(a, b, func(x, y records.Peer) bool {
		return x.NodeID == y.NodeID && x.Name == y.Name && x.Stable == y.Stable && slices.Equal(x.Servers, y.Servers) && slices.Equal(x.Endpoints, y.Endpoints)
	})
}

// repairRoutes adds routes only when a member-stable peer is not connected.
func repairRoutes(d *daemon.Daemon) {
	stable := 0
	for _, p := range d.Local.Get().Cluster.Peers {
		if p.Stable {
			stable++
		}
	}
	if !d.NATS.Running(records.Primary) || len(d.NATS.ConnectedServers()) >= stable {
		return
	}
	if err := d.NATS.EnsureRoutes(routes(d)); err != nil {
		slog.Warn("update NATS routes", "error", err)
	}
}

// Reachable probes whether the cluster answers, for /health.
func Reachable(ctx context.Context, d *daemon.Daemon) error {
	s, err := d.Stores()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return safe.Call(func() error {
		// A write needs quorum; a read could be answered by a lone replica.
		_, err := s.JS.PublishMsg(ctx, probe(d.HostID))
		return err
	})
}
