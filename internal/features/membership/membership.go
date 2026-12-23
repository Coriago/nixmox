// Package membership changes which hosts are member-stable. Its handlers run on
// the leader, one at a time. They write intents into member records and wait for
// hosts to report the matching state, so every step can be repeated after an
// interruption or a leadership change.
package membership

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"nixmox/internal/daemon"
	"nixmox/internal/features/cluster"
	"nixmox/internal/loop"
	"nixmox/internal/records"
	"nixmox/internal/store"
	"nixmox/internal/tasks"
)

func Handlers() []tasks.Handler {
	return []tasks.Handler{
		{Type: records.TaskPromotion, Persist: true, Run: promote},
		{Type: records.TaskDemotion, Persist: true, Run: demote},
		{Type: records.TaskRemoval, Persist: true, Run: remove},
		{Type: records.TaskEvacuation, Persist: true, Run: evacuate},
		{Type: records.TaskRestore, Persist: true, Run: restore},
		{Type: records.TaskVerifyRoutes, Run: verifyRoutes},
	}
}

const stepTimeout = 5 * time.Minute

// Elect picks the bootstrap host: the highest node id among member-stable hosts
// that are online, settled and running a primary.
func Elect(members []records.Member, hosts []records.Host, exclude ...string) (string, bool) {
	online := map[string]bool{}
	for _, h := range hosts {
		online[h.NodeID] = h.Online(time.Now())
	}
	best := ""
	for _, m := range members {
		eligible := m.IsStable() && m.Transition == records.Settled && m.Servers.Primary == records.ServerRun &&
			online[m.NodeID] && !slices.Contains(exclude, m.NodeID)
		if eligible && m.NodeID > best {
			best = m.NodeID
		}
	}
	return best, best != ""
}

// view is a consistent-enough read of members and hosts.
type view struct {
	members []records.Member
	hosts   []records.Host
}

func (v view) member(id string) *records.Member {
	for i := range v.members {
		if v.members[i].NodeID == id {
			return &v.members[i]
		}
	}
	return nil
}

func (v view) host(id string) records.Host {
	for _, h := range v.hosts {
		if h.NodeID == id {
			return h
		}
	}
	return records.Host{NodeID: id}
}

func (v view) stable() (out []records.Member) {
	for _, m := range v.members {
		if m.IsStable() {
			out = append(out, m)
		}
	}
	return out
}

func (v view) owners(exclude ...string) (out []string) {
	for _, m := range v.members {
		if m.Servers.Bootstrap == records.ServerRun && !slices.Contains(exclude, m.NodeID) {
			out = append(out, m.NodeID)
		}
	}
	return out
}

type op struct {
	*tasks.Run
	d *daemon.Daemon
	s *store.Stores
	records.MembershipInput
}

func begin(ctx context.Context, r *tasks.Run) (*op, view, error) {
	in, err := tasks.Input[records.MembershipInput](r)
	if err != nil {
		return nil, view{}, err
	}
	o := &op{Run: r, d: r.D(), s: r.D().S(), MembershipInput: in}
	v, err := o.read(ctx)
	return o, v, err
}

func (o *op) read(ctx context.Context) (view, error) {
	members, err := o.s.Members.List(ctx)
	if err != nil {
		return view{}, err
	}
	hosts, err := o.s.Hosts.List(ctx)
	return view{store.Values(members), store.Values(hosts)}, err
}

// intend updates a member record and returns the revision hosts must answer.
func (o *op) intend(ctx context.Context, id string, fn func(*records.Member)) (uint64, error) {
	e, err := o.s.Members.Update(ctx, id, func(m *records.Member) error {
		before, _ := json.Marshal(m)
		fn(m)
		after, _ := json.Marshal(m)
		if string(before) == string(after) {
			return store.ErrSkip
		}
		return nil
	})
	return e.Revision, err
}

// awaitServer waits until a host reports the server state for that revision.
func (o *op) awaitServer(ctx context.Context, id string, k records.ServerKind, want records.ServerState, revision uint64) error {
	o.Log.Info("waiting for NATS server", "host", id, "server", string(k), "state", string(want))
	ctx, cancel := context.WithTimeout(ctx, stepTimeout)
	defer cancel()
	return loop.Until(ctx, 500*time.Millisecond, func(ctx context.Context) (bool, error) {
		h, err := o.s.Hosts.Get(ctx, id)
		if err != nil {
			return false, err
		}
		st := h.Value.Servers.Of(k)
		if st.ForRevision >= revision && st.State == want {
			return true, nil
		}
		return false, fmt.Errorf("%s server on %s is %s %s", k, id, st.State, st.Error)
	})
}

func (o *op) awaitPlacement(ctx context.Context, exclude ...string) error {
	o.Log.Info("waiting for replicas to settle", "excluded", exclude)
	ctx, cancel := context.WithTimeout(ctx, stepTimeout)
	defer cancel()
	return loop.Until(ctx, time.Second, func(ctx context.Context) (bool, error) {
		return true, cluster.PlacementReady(ctx, o.d, exclude...)
	})
}

// yieldLeadership moves metadata leadership off the named servers. If this
// daemon held it, the task ends here and the new leader resumes it.
func (o *op) yieldLeadership(ctx context.Context, avoid ...string) error {
	ctx, cancel := context.WithTimeout(ctx, stepTimeout)
	defer cancel()
	return loop.Until(ctx, time.Second, func(ctx context.Context) (bool, error) {
		meta, err := o.d.NATS.Meta()
		if err != nil {
			return false, err
		}
		if meta.Leader != "" && !slices.Contains(avoid, meta.Leader) {
			return true, nil
		}
		for _, p := range meta.Peers {
			if !p.Offline && !slices.Contains(avoid, p.Name) {
				o.Log.Info("moving metadata leadership", "from", meta.Leader, "to", p.Name)
				if err := o.d.Link().StepDown(ctx, p.Name); err != nil {
					return false, err
				}
				// Give the leadership component time to stop this runner.
				_ = loop.Sleep(ctx, 2*time.Second)
				return false, nil
			}
		}
		return false, errors.New("no other server can take metadata leadership")
	})
}

// names returns the server names a host runs, remembered across restarts
// because the host stops reporting a name once the server is gone.
func (o *op) names(ctx context.Context, key string, h records.Host, kinds ...records.ServerKind) ([]string, error) {
	return tasks.Once(ctx, o.Run, key, func() ([]string, error) {
		out := []string{}
		for _, k := range kinds {
			if n := h.Servers.Of(k).Name; n != "" {
				out = append(out, n)
			}
		}
		return out, nil
	})
}

// online also asks the metadata group, which notices a dead server sooner than
// a stale host record does.
func (o *op) online(v view) bool {
	h := v.host(o.NodeID)
	if !h.Online(time.Now()) {
		return false
	}
	name := h.Servers.Primary.Name
	meta, err := o.d.NATS.Meta()
	if err != nil || name == "" {
		return true
	}
	return slices.ContainsFunc(meta.Peers, func(p natsPeer) bool { return p.Name == name && !p.Offline })
}

func (o *op) removePeers(ctx context.Context, names []string) error {
	ctx, cancel := context.WithTimeout(ctx, stepTimeout)
	defer cancel()
	for _, n := range names {
		o.Log.Info("removing metadata peer", "server", n)
		if err := loop.Until(ctx, time.Second, func(ctx context.Context) (bool, error) {
			return true, o.d.Link().RemovePeer(ctx, n)
		}); err != nil {
			return err
		}
	}
	return nil
}

// startBootstrap makes sure a host outside exclude runs a healthy bootstrap.
func (o *op) startBootstrap(ctx context.Context, exclude ...string) error {
	v, err := o.read(ctx)
	if err != nil {
		return err
	}
	owner := ""
	for _, id := range v.owners(exclude...) {
		owner = id
	}
	if owner == "" {
		var ok bool
		if owner, ok = Elect(v.members, v.hosts, exclude...); !ok {
			return errors.New("no online member-stable host can run the bootstrap server")
		}
		o.Log.Info("elected bootstrap host", "host", owner)
	}
	rev, err := o.intend(ctx, owner, func(m *records.Member) { m.Servers.Bootstrap = records.ServerRun })
	if err != nil {
		return err
	}
	if err := o.awaitServer(ctx, owner, records.Bootstrap, records.StateHealthy, rev); err != nil {
		// Put the intent back, so the previous owner stays the only one.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_, rerr := o.intend(cctx, owner, func(m *records.Member) { m.Servers.Bootstrap = records.ServerStopped })
		return errors.Join(err, rerr)
	}
	return nil
}

// retireServers retires servers of an online host strictly one at a time.
// Draining two at once would let NATS move replicas from one to the other, and
// stopping two at once can cost the metadata group its quorum.
func (o *op) retireServers(ctx context.Context, id string, kinds ...records.ServerKind) error {
	for _, k := range kinds {
		if err := o.retireServer(ctx, id, k); err != nil {
			return err
		}
	}
	return nil
}

func (o *op) retireServer(ctx context.Context, id string, k records.ServerKind) error {
	if _, err := o.intend(ctx, id, func(m *records.Member) {
		if m.Servers.Get(k) == records.ServerRun {
			m.Servers.Set(k, records.ServerDrain)
		}
	}); err != nil {
		return err
	}
	v, err := o.read(ctx)
	if err != nil {
		return err
	}
	names, err := o.names(ctx, "retired-"+string(k)+"-"+id, v.host(id), k)
	if err != nil {
		return err
	}
	if err := o.awaitPlacement(ctx, names...); err != nil {
		return err
	}
	if err := o.yieldLeadership(ctx, names...); err != nil {
		return err
	}
	rev, err := o.intend(ctx, id, func(m *records.Member) { m.Servers.Set(k, records.ServerStopped) })
	if err != nil {
		return err
	}
	if err := o.awaitServer(ctx, id, k, records.StateStopped, rev); err != nil {
		return err
	}
	// Removed after stopping: a running server would try to rejoin.
	return o.removePeers(ctx, names)
}

func promote(ctx context.Context, r *tasks.Run) (any, error) {
	o, v, err := begin(ctx, r)
	if err != nil {
		return nil, err
	}
	m := v.member(o.NodeID)
	if m == nil {
		return nil, errors.New("host is not a member of this cluster")
	}
	if _, err := tasks.Once(ctx, r, "previousStatus", func() (records.MemberStatus, error) { return m.Status, nil }); err != nil {
		return nil, err
	}
	if !m.IsStable() {
		if !v.host(o.NodeID).Online(time.Now()) {
			return nil, errors.New("host is not online")
		}
		if !o.Force {
			if err := r.RunChild(ctx, o.NodeID, "verify-routes", records.TaskVerifyRoutes, struct{}{}, nil); err != nil {
				return nil, err
			}
		}
		rev, err := o.intend(ctx, o.NodeID, func(m *records.Member) {
			m.Transition, m.Servers.Primary = records.Promoting, records.ServerRun
		})
		if err != nil {
			return nil, err
		}
		if err := o.awaitServer(ctx, o.NodeID, records.Primary, records.StateHealthy, rev); err != nil {
			return nil, errors.Join(err, o.abandonPromotion(ctx))
		}
		if _, err := o.intend(ctx, o.NodeID, func(m *records.Member) {
			m.Status, m.Transition = records.Stable, records.Settled
		}); err != nil {
			return nil, err
		}
	}
	if err := o.awaitPlacement(ctx); err != nil {
		return nil, err
	}
	// The bootstrap stays until the new server is healthy and holds data.
	if v, err = o.read(ctx); err != nil {
		return nil, err
	}
	if len(v.stable()) >= 3 {
		for _, m := range v.members {
			if m.BootstrapOwner() {
				if err := o.retireServers(ctx, m.NodeID, records.Bootstrap); err != nil {
					return nil, err
				}
			}
		}
	}
	return o.result(ctx, records.Stable)
}

func (o *op) abandonPromotion(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	v, err := o.read(ctx)
	if err != nil {
		return err
	}
	name := v.host(o.NodeID).Servers.Primary.Name
	if _, err := o.intend(ctx, o.NodeID, func(m *records.Member) {
		m.Transition, m.Servers.Primary = records.Settled, records.ServerStopped
	}); err != nil || name == "" {
		return err
	}
	return o.d.Link().RemovePeer(ctx, name)
}

func (o *op) result(ctx context.Context, status records.MemberStatus) (records.MembershipResult, error) {
	t, err := cluster.ReadTopology(ctx, o.d)
	return records.MembershipResult{MembershipStatus: status, Replicas: t.Replicas(false)}, err
}

func demote(ctx context.Context, r *tasks.Run) (any, error) {
	o, v, err := begin(ctx, r)
	if err != nil {
		return nil, err
	}
	m := v.member(o.NodeID)
	if m == nil {
		return nil, errors.New("host is not a member of this cluster")
	}
	if _, err := tasks.Once(ctx, r, "previousStatus", func() (records.MemberStatus, error) { return m.Status, nil }); err != nil {
		return nil, err
	}
	if err := o.retireHost(ctx, v, *m, records.Demoting); err != nil {
		return nil, err
	}
	if _, err := o.intend(ctx, o.NodeID, func(m *records.Member) {
		m.Status, m.Transition = records.StatusMember, records.Settled
	}); err != nil {
		return nil, err
	}
	return o.result(ctx, records.StatusMember)
}

// retireHost takes every server away from a member-stable host, keeping quorum.
func (o *op) retireHost(ctx context.Context, v view, m records.Member, t records.Transition) error {
	if !m.IsStable() && !m.Servers.Primary.Running() && !m.Servers.Bootstrap.Running() {
		return nil
	}
	if m.IsStable() && len(v.stable()) < 2 {
		return errors.New("the last member-stable host cannot be demoted or removed; promote another host or destroy the cluster")
	}
	online := o.online(v)
	if !online && !o.Force {
		return errors.New("host is offline; bring it back or use force")
	}
	if _, err := o.intend(ctx, o.NodeID, func(m *records.Member) { m.Transition = t }); err != nil {
		return err
	}
	err := func() error {
		if len(v.stable())-1 < 3 { // make before break
			if err := o.startBootstrap(ctx, o.NodeID); err != nil {
				return err
			}
		}
		if online {
			return o.retireServers(ctx, o.NodeID, records.Bootstrap, records.Primary)
		}
		names, err := o.names(ctx, "lostServers", v.host(o.NodeID), records.ServerKinds...)
		if err != nil {
			return err
		}
		if _, err := o.intend(ctx, o.NodeID, func(m *records.Member) { m.Servers = records.ServerIntents{} }); err != nil {
			return err
		}
		if err := o.removePeers(ctx, names); err != nil {
			return err
		}
		return o.awaitPlacement(ctx, names...)
	}()
	if err != nil && ctx.Err() == nil {
		// The host keeps its role; servers that already stopped are started again.
		_, rerr := o.intend(ctx, o.NodeID, func(m *records.Member) {
			m.Transition = records.Settled
			if m.IsStable() {
				m.Servers.Primary = records.ServerRun
			}
		})
		return errors.Join(err, rerr)
	}
	return err
}

func remove(ctx context.Context, r *tasks.Run) (any, error) {
	o, v, err := begin(ctx, r)
	if err != nil {
		return nil, err
	}
	m := v.member(o.NodeID)
	var previous records.MemberStatus
	if m == nil && !r.Load("previousStatus", &previous) {
		return nil, errors.New("host is not a member of this cluster")
	}
	if m != nil {
		if _, err := tasks.Once(ctx, r, "previousStatus", func() (records.MemberStatus, error) { return m.Status, nil }); err != nil {
			return nil, err
		}
		if !o.online(v) && !o.Force {
			return nil, errors.New("host is offline; bring it back or use force")
		}
		if err := o.retireHost(ctx, v, *m, records.Removing); err != nil {
			return nil, err
		}
		if o.Force {
			// The record tells the node it was removed if it ever comes back.
			if _, err := o.s.Removals.Put(ctx, o.NodeID, records.Removal{
				ClusterID: m.ClusterID, NodeID: o.NodeID, Name: m.Name, Removed: true, RemovedAt: time.Now().UTC(),
			}); err != nil {
				return nil, err
			}
		}
		if err := o.s.Members.Delete(ctx, o.NodeID); err != nil {
			return nil, err
		}
	}
	if err := o.s.Hosts.Delete(ctx, o.NodeID); err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	return o.result(ctx, records.Unjoined)
}

// evacuate prepares a member-stable host for a power transition: the cluster
// must keep quorum without it, and its bootstrap moves elsewhere first.
// Status and member-stable count do not change.
func evacuate(ctx context.Context, r *tasks.Run) (any, error) {
	o, v, err := begin(ctx, r)
	if err != nil {
		return nil, err
	}
	m := v.member(o.NodeID)
	if m == nil {
		return nil, errors.New("host is not a member of this cluster")
	}
	if !m.IsStable() || len(v.stable()) == 1 {
		return records.MembershipResult{MembershipStatus: m.Status}, nil
	}
	if m.BootstrapOwner() {
		if err := o.startBootstrap(ctx, o.NodeID); err != nil {
			return nil, err
		}
		if err := o.retireServers(ctx, o.NodeID, records.Bootstrap); err != nil {
			return nil, err
		}
	}
	name := v.host(o.NodeID).Servers.Primary.Name
	if o.Evacuate {
		if _, err := o.intend(ctx, o.NodeID, func(m *records.Member) { m.Servers.Primary = records.ServerDrain }); err != nil {
			return nil, err
		}
		if err := o.awaitPlacement(ctx, name); err != nil {
			return nil, err
		}
	}
	if err := o.yieldLeadership(ctx, name); err != nil {
		return nil, err
	}
	meta, err := o.d.NATS.Meta()
	if err != nil {
		return nil, err
	}
	left := meta.Online()
	if slices.ContainsFunc(meta.Peers, func(p natsPeer) bool { return p.Name == name && !p.Offline }) {
		left--
	}
	if left < meta.Quorum() {
		return nil, fmt.Errorf("stopping this host would lose quorum: %d of %d servers would remain, %d are needed (use force to override)", left, meta.Size, meta.Quorum())
	}
	return o.result(ctx, m.Status)
}

// restore lets a host hold replicas again after an evacuating power transition.
func restore(ctx context.Context, r *tasks.Run) (any, error) {
	o, _, err := begin(ctx, r)
	if err != nil {
		return nil, err
	}
	rev, err := o.intend(ctx, o.NodeID, func(m *records.Member) {
		if m.Servers.Primary == records.ServerDrain {
			m.Servers.Primary = records.ServerRun
		}
	})
	if err != nil {
		return nil, err
	}
	if err := o.awaitServer(ctx, o.NodeID, records.Primary, records.StateHealthy, rev); err != nil {
		return nil, err
	}
	return nil, o.awaitPlacement(ctx)
}
