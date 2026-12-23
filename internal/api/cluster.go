package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"nixmox/internal/daemon"
	"nixmox/internal/features/cluster"
	"nixmox/internal/features/discovery"
	"nixmox/internal/features/enrollment"
	"nixmox/internal/features/membership"
	"nixmox/internal/loop"
	"nixmox/internal/netinfo"
	"nixmox/internal/records"
	"nixmox/internal/store"
	"nixmox/internal/wire"
)

type HealthCheck = wire.HealthCheck

type Health = wire.Health

func (s *Server) health(c *gin.Context) {
	local := s.d.Local.Get()
	h := Health{NodeID: s.d.HostID, Name: local.Name, Membership: records.Unjoined, Environment: s.d.Config.Environment,
		Version: daemon.Version, Status: "online", CheckedAt: time.Now().UTC(), Components: s.d.ComponentHealth(), Resuming: local.ResumeTaskIDs,
		Endpoints: netinfo.Endpoints(s.d.Config, false)}
	na := HealthCheck{Status: "not-applicable"}
	h.Checks = map[string]HealthCheck{"natsClient": na, "natsServer": na, "cluster": na}
	check := func(name string, err error) {
		h.Checks[name] = HealthCheck{Status: "healthy"}
		if err != nil {
			h.Checks[name] = HealthCheck{Status: "unhealthy", Error: err.Error()}
			h.Status = "disconnected"
		}
	}
	if local.Cluster != nil {
		h.ClusterID, h.Membership = local.Cluster.ID, local.Cluster.Status
		var clientErr error
		if l := s.d.Link(); l == nil {
			clientErr = errors.New("not connected yet")
		} else if !l.NC.IsConnected() {
			clientErr = errors.New("no NATS server is reachable")
		}
		check("natsClient", clientErr)
		if local.Cluster.Servers.Primary.Running() {
			check("natsServer", s.d.NATS.Healthy(records.Primary))
		}
		check("cluster", cluster.Reachable(c, s.d))
		if s.d.Link() == nil && time.Since(s.d.StartedAt) < 30*time.Second {
			h.Status = "starting"
		}
	}
	if s.d.Stopping() {
		h.Status = "stopping"
	}
	c.JSON(http.StatusOK, h)
}

func (s *Server) clusterShow(c *gin.Context) {
	st, ok := s.stores(c)
	if !ok {
		return
	}
	e, err := st.Cluster.Get(c, store.KeyIdentity)
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, e.Value)
}

func (s *Server) clusterCreate(c *gin.Context) {
	in, ok := body[struct {
		Name string `json:"name"`
	}](c)
	if !ok {
		return
	}
	if strings.TrimSpace(in.Name) == "" {
		fail(c, bad("a cluster name is required"))
		return
	}
	if s.d.State().InCluster {
		c.AbortWithStatusJSON(http.StatusConflict, gin.H{"error": "this node is already in a cluster"})
		return
	}
	if err := cluster.Create(s.d, in.Name); err != nil {
		fail(c, err)
		return
	}
	// Creation continues even if this request is abandoned.
	if err := s.awaitState(c, daemon.Joined); err != nil {
		fail(c, err)
		return
	}
	s.clusterShow(c)
}

type ClusterConfirm = wire.ClusterConfirm

func (s *Server) confirmed(c *gin.Context) (ClusterConfirm, bool) {
	in, ok := body[ClusterConfirm](c)
	if !ok {
		return in, false
	}
	local := s.d.Local.Get().Cluster
	if local == nil {
		fail(c, daemon.ErrUnjoined)
		return in, false
	}
	if in.Confirm != local.ID {
		fail(c, bad("confirm must repeat the cluster id "+local.ID))
		return in, false
	}
	return in, true
}

func (s *Server) clusterDestroy(c *gin.Context) {
	if _, ok := s.confirmed(c); !ok {
		return
	}
	st, ok := s.stores(c)
	if !ok {
		return
	}
	members, err := st.Members.List(c)
	if err != nil {
		fail(c, err)
		return
	}
	if len(members) != 1 || members[0].Key != s.d.HostID {
		c.AbortWithStatusJSON(http.StatusConflict, gin.H{"error": "remove every other member first; only the last member-stable host can destroy the cluster"})
		return
	}
	if err := s.d.Leave("cluster destroyed"); err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"nodeId": s.d.HostID, "membershipStatus": records.Unjoined})
}

func (s *Server) clusterRecover(c *gin.Context) {
	in, ok := s.confirmed(c)
	if !ok {
		return
	}
	link := s.d.Link()
	if link == nil {
		// After a restart without quorum the node cannot finish joining.
		ctx, cancel := context.WithTimeout(c, 10*time.Second)
		defer cancel()
		l, err := s.d.NATS.Connect(ctx, s.d.HostID+"-recovery", func() []string { return nil })
		if err != nil {
			fail(c, err)
			return
		}
		defer l.Close()
		link = l
	}
	if len(in.NodeIDs) == 0 {
		fail(c, bad("nodeIds must list the hosts that are lost for good"))
		return
	}
	if slices.Contains(in.NodeIDs, s.d.HostID) {
		fail(c, bad("this host cannot be one of the lost hosts"))
		return
	}
	var lost []string
	for _, p := range s.d.Local.Get().Cluster.Peers {
		if slices.Contains(in.NodeIDs, p.NodeID) {
			lost = append(lost, p.Servers...)
		}
	}
	removed, err := membership.Recover(c, link, s.d.NATS, lost)
	if err != nil {
		fail(c, err)
		return
	}
	// With metadata quorum back, the lost hosts leave through ordinary tasks.
	if err := s.awaitState(c, daemon.Leader); err != nil {
		fail(c, err)
		return
	}
	ready, cancel := context.WithTimeout(c, 75*time.Second)
	defer cancel()
	err = loop.Until(ready, time.Second, func(ctx context.Context) (bool, error) {
		st, err := s.d.Stores()
		if err == nil {
			err = st.Ready(ctx)
		}
		if err != nil {
			slog.Info("recovery waits for the data of the cluster", "error", err)
		}
		return true, err
	})
	if err != nil {
		fail(c, err)
		return
	}
	created := []records.Task{}
	for _, id := range in.NodeIDs {
		t := records.NewTask(records.ClusterOwner, records.TaskRemoval, records.MembershipInput{NodeID: id, Force: true})
		ctx, cancel := context.WithTimeout(c, time.Minute)
		err := loop.Until(ctx, time.Second, func(ctx context.Context) (bool, error) {
			st, err := s.d.Stores()
			if err != nil {
				return false, err
			}
			if _, err = s.tasks.Submit(ctx, st, t); errors.Is(err, store.ErrExists) {
				err = nil
			}
			if err != nil {
				slog.Info("recovery waits for task storage", "error", err)
			}
			return true, err
		})
		cancel()
		if err != nil {
			fail(c, err)
			return
		}
		created = append(created, t)
	}
	c.JSON(http.StatusAccepted, gin.H{"removedServers": removed, "tasks": created})
}

func (s *Server) clusterSeed(c *gin.Context) {
	seed, err := enrollment.Seed(c, s.d)
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"seed": seed})
}

type Quorum = wire.Quorum

// clusterQuorum describes the metadata group as seen from this member-stable host.
func (s *Server) clusterQuorum(c *gin.Context) {
	meta, err := s.d.NATS.Meta()
	if err != nil {
		c.AbortWithStatusJSON(http.StatusConflict, gin.H{"error": "ask a member-stable host: " + err.Error()})
		return
	}
	q := Quorum{Leader: meta.Leader, Size: meta.Size, Needed: meta.Quorum(), Online: meta.Online()}
	for _, p := range meta.Peers {
		q.Peers = append(q.Peers, wire.QuorumPeer(p))
	}
	if _, err := s.d.Stores(); err == nil && meta.Leader != "" {
		if t, err := cluster.ReadTopology(c, s.d); err == nil {
			q.StableHosts, q.Replicas = t.StableHosts, t.Replicas(false)
		}
		if err := cluster.PlacementReady(c, s.d); err != nil {
			q.Waiting = err.Error()
		} else {
			q.Settled = true
		}
	}
	c.JSON(http.StatusOK, q)
}

// ---- hosts ----

type HostView = wire.HostView

func view(m records.Member, h *records.Host) HostView {
	v := HostView{Member: m, BootstrapOwner: m.BootstrapOwner(), Observed: h}
	if h != nil {
		v.Environment, v.Online = h.Environment, h.Online(time.Now())
		if !v.Online && h.Phase == records.PhaseOnline {
			h.Phase = records.PhaseOffline
		}
	}
	return v
}

func (s *Server) hostList(c *gin.Context) {
	st, ok := s.stores(c)
	if !ok {
		return
	}
	members, err := st.Members.List(c)
	if err != nil {
		fail(c, err)
		return
	}
	hosts, err := st.Hosts.List(c)
	if err != nil {
		fail(c, err)
		return
	}
	var out []HostView
	for _, m := range members {
		var observed *records.Host
		for i := range hosts {
			if hosts[i].Key == m.Key {
				observed = &hosts[i].Value
			}
		}
		out = append(out, view(m.Value, observed))
	}
	page(c, out, func(v HostView) string { return v.NodeID })
}

func (s *Server) hostShow(c *gin.Context) {
	st, ok := s.stores(c)
	if !ok {
		return
	}
	m, err := st.Members.Get(c, c.Param("id"))
	if err != nil {
		fail(c, err)
		return
	}
	var observed *records.Host
	if h, err := st.Hosts.Get(c, c.Param("id")); err == nil {
		observed = &h.Value
	}
	c.JSON(http.StatusOK, view(m.Value, observed))
}

func (s *Server) membership(typ string) gin.HandlerFunc {
	return func(c *gin.Context) {
		in, ok := body[records.MembershipInput](c)
		if !ok {
			return
		}
		st, ok := s.stores(c)
		if !ok {
			return
		}
		m, err := st.Members.Get(c, c.Param("id"))
		if err != nil {
			fail(c, err)
			return
		}
		in.NodeID = c.Param("id")
		in.ToStatus = map[string]records.MemberStatus{
			records.TaskPromotion: records.Stable, records.TaskDemotion: records.StatusMember, records.TaskRemoval: records.Unjoined,
		}[typ]
		if typ != records.TaskRemoval && m.Value.Status == in.ToStatus && m.Value.Transition == records.Settled {
			fail(c, bad("host already is "+string(in.ToStatus)))
			return
		}
		s.submit(c, records.NewTask(records.ClusterOwner, typ, in))
	}
}

func (s *Server) power(typ string) gin.HandlerFunc {
	return func(c *gin.Context) {
		in, ok := body[records.PowerInput](c)
		if !ok {
			return
		}
		id := c.Param("id")
		s.submit(c, records.NewTask(id, typ, in, records.SystemResource(id)))
	}
}

func (s *Server) removalList(c *gin.Context) {
	st, ok := s.stores(c)
	if !ok {
		return
	}
	list, err := st.Removals.List(c)
	if err != nil {
		fail(c, err)
		return
	}
	page(c, store.Values(list), func(r records.Removal) string { return r.NodeID })
}

func (s *Server) removalShow(c *gin.Context) {
	st, ok := s.stores(c)
	if !ok {
		return
	}
	r, err := st.Removals.Get(c, c.Param("id"))
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, r.Value)
}

func (s *Server) removalClear(c *gin.Context) {
	st, ok := s.stores(c)
	if !ok {
		return
	}
	if _, err := st.Removals.Get(c, c.Param("id")); err != nil {
		fail(c, err)
		return
	}
	if err := st.Removals.Delete(c, c.Param("id")); err != nil {
		fail(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// ---- discovery and enrollment ----

func (s *Server) discoveryList(c *gin.Context) {
	list, err := discovery.List(c, s.d)
	if err != nil {
		fail(c, err)
		return
	}
	page(c, list, func(o records.Discovery) string { return o.ID })
}

func (s *Server) enrollmentList(c *gin.Context) {
	if !s.d.State().InCluster {
		out := []records.Enrollment{}
		if e, err := enrollment.Status(c, s.d, ""); err == nil {
			out = append(out, e)
		}
		page(c, out, func(e records.Enrollment) string { return e.ID })
		return
	}
	st, ok := s.stores(c)
	if !ok {
		return
	}
	list, err := st.Enrollments.List(c)
	if err != nil {
		fail(c, err)
		return
	}
	values := store.Values(list)
	slices.SortStableFunc(values, func(a, b records.Enrollment) int { return b.CreatedAt.Compare(a.CreatedAt) })
	page(c, values, func(e records.Enrollment) string { return e.ID })
}

func (s *Server) enrollmentRequest(c *gin.Context) {
	in, ok := body[enrollment.Request](c)
	if !ok {
		return
	}
	var e records.Enrollment
	var err error
	if s.d.State().InCluster {
		if _, ok := s.stores(c); !ok {
			return
		}
		e, err = enrollment.Add(c, s.d, in)
	} else {
		e, err = enrollment.Join(c, s.d, in, "")
	}
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusAccepted, e)
}

func (s *Server) enrollmentShow(c *gin.Context) {
	if !s.d.State().InCluster {
		e, err := enrollment.Status(c, s.d, c.Param("id"))
		if err != nil {
			fail(c, err)
			return
		}
		c.JSON(http.StatusOK, e)
		return
	}
	st, ok := s.stores(c)
	if !ok {
		return
	}
	e, err := st.Enrollments.Get(c, c.Param("id"))
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, e.Value)
}

func (s *Server) enrollmentDecide(approve bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		e, err := enrollment.Decide(c, s.d, c.Param("id"), approve)
		if err != nil {
			fail(c, err)
			return
		}
		c.JSON(http.StatusOK, e)
	}
}

func (s *Server) internalRequest(c *gin.Context) {
	in, ok := body[enrollment.NodeRequest](c)
	if !ok {
		return
	}
	e, err := enrollment.Receive(c, s.d, in)
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusAccepted, e)
}

func (s *Server) internalAdd(c *gin.Context) {
	in, ok := body[enrollment.Invite](c)
	if !ok {
		return
	}
	out, err := enrollment.Accept(s.d, in)
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (s *Server) internalConfirm(c *gin.Context) {
	in, ok := body[enrollment.Confirm](c)
	if !ok {
		return
	}
	if err := enrollment.Confirmed(s.d, in); err != nil {
		fail(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
