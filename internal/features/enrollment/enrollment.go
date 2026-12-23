// Package enrollment brings unjoined nodes into a cluster. One shared record
// moves from pending to completed; the contact host does all HTTP with the node
// and the leader alone admits members.
package enrollment

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"nixmox/internal/ctl"
	"nixmox/internal/daemon"
	"nixmox/internal/features/discovery"
	"nixmox/internal/httpx"
	"nixmox/internal/localstate"
	"nixmox/internal/loop"
	"nixmox/internal/netinfo"
	"nixmox/internal/records"
	"nixmox/internal/store"
	"nixmox/internal/wire"
)

func Components() []daemon.Component {
	return []daemon.Component{
		{Name: "enrollment/contact", When: daemon.Joined, Run: contact},
		{Name: "enrollment/admission", When: daemon.Leader, Run: admission},
		{Name: "enrollment/joining", When: daemon.Unjoined, Run: joining},
		{Name: "enrollment/removal-check", When: daemon.InCluster, Run: removalCheck},
	}
}

var (
	httpClient = &http.Client{Timeout: 10 * time.Second}
	// ErrRefused marks requests the caller must change.
	ErrRefused = errors.New("enrollment refused")
)

// Request is the body of every enrollment request, from interfaces and nodes.
type Request = wire.EnrollmentRequest

// NodeRequest is sent by an unjoined node to the contact host.
type NodeRequest struct {
	NodeID    string `json:"nodeId"`
	Name      string `json:"name"`
	Endpoint  string `json:"endpoint"`
	SeedToken string `json:"seedToken,omitempty"`
}

// Invite is sent by the contact host to an unjoined node.
type Invite struct {
	RequestID string `json:"requestId"`
	ClusterID string `json:"clusterId"`
	Contact   string `json:"contact"`
}

// Confirm tells the node that it is a member.
type Confirm struct {
	RequestID string                    `json:"requestId"`
	Cluster   records.EnrollmentCluster `json:"cluster"`
}

func normalize(address string) (string, error) {
	if !strings.Contains(address, "://") {
		address = "http://" + address
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("%w: %q is not an http address", ErrRefused, address)
	}
	if u.Port() == "" {
		u.Host = net.JoinHostPort(u.Hostname(), "8080")
	}
	return "http://" + u.Host, nil
}

// reach returns the first endpoint that answers /health.
func reach(ctx context.Context, endpoints []string) (string, error) {
	err := errors.New("no endpoint")
	for _, e := range endpoints {
		c, cancel := context.WithTimeout(ctx, 3*time.Second)
		err = httpx.Do(c, httpClient, http.MethodGet, e+"/health", nil, nil)
		cancel()
		if err == nil {
			return e, nil
		}
	}
	return "", err
}

// ---- unjoined side ----

// Join asks a cluster to admit this node.
func Join(ctx context.Context, d *daemon.Daemon, r Request, seedToken string) (records.Enrollment, error) {
	var e records.Enrollment
	if d.State().InCluster {
		return e, fmt.Errorf("%w: this node is already in a cluster", ErrRefused)
	}
	var candidates []string
	switch {
	case r.Address != "":
		a, err := normalize(r.Address)
		if err != nil {
			return e, err
		}
		candidates = []string{a}
	case r.DiscoveryID != "":
		o, err := discovery.Find(ctx, d, r.DiscoveryID)
		if err != nil {
			return e, err
		}
		candidates = o.Advertisement.Endpoints
	default:
		return e, fmt.Errorf("%w: a discovery id or address is required", ErrRefused)
	}
	contact, err := reach(ctx, candidates)
	if err != nil {
		return e, fmt.Errorf("cluster node is not reachable: %w", err)
	}
	own, err := netinfo.HTTPFor(d.Config, strings.TrimPrefix(contact, "http://"))
	if err != nil {
		return e, err
	}
	req := NodeRequest{NodeID: d.HostID, Name: d.Local.Get().Name, Endpoint: own, SeedToken: seedToken}
	if err := httpx.Do(ctx, httpClient, http.MethodPost, contact+"/internal/enrollment/request", req, &e); err != nil {
		return e, err
	}
	return e, d.Local.Update(func(s *localstate.State) {
		s.Enrollment = &localstate.PendingEnrollment{RequestID: e.ID, Contact: contact, ClusterID: e.Cluster.ID}
	})
}

// Accept handles an invitation. A cluster's decision needs no confirmation here.
func Accept(d *daemon.Daemon, i Invite) (NodeRequest, error) {
	if c := d.Local.Get().Cluster; c != nil && c.ID != i.ClusterID {
		return NodeRequest{}, fmt.Errorf("%w: this node is already in a cluster", ErrRefused)
	}
	err := d.Local.Update(func(s *localstate.State) {
		s.Enrollment = &localstate.PendingEnrollment{RequestID: i.RequestID, Contact: i.Contact, ClusterID: i.ClusterID}
	})
	return NodeRequest{NodeID: d.HostID, Name: d.Local.Get().Name}, err
}

// Confirmed joins the cluster if the confirmation matches the saved request.
func Confirmed(d *daemon.Daemon, c Confirm) error {
	s := d.Local.Get()
	if s.Cluster != nil && s.Cluster.ID == c.Cluster.ID {
		return nil // repeated confirmation
	}
	if s.Cluster != nil || s.Enrollment == nil || s.Enrollment.RequestID != c.RequestID || s.Enrollment.ClusterID != c.Cluster.ID {
		return fmt.Errorf("%w: confirmation does not match a pending request", ErrRefused)
	}
	if len(c.Cluster.Peers) == 0 {
		return fmt.Errorf("%w: confirmation carries no NATS endpoints", ErrRefused)
	}
	slog.Info("enrolled", "cluster", c.Cluster.ID)
	return d.Enter(localstate.Cluster{ID: c.Cluster.ID, Name: c.Cluster.Name, Status: records.StatusMember, StableCount: len(c.Cluster.Peers), Peers: c.Cluster.Peers})
}

// Status asks the contact host about this node's request.
func Status(ctx context.Context, d *daemon.Daemon, id string) (records.Enrollment, error) {
	var e records.Enrollment
	p := d.Local.Get().Enrollment
	if p == nil || id != "" && p.RequestID != id {
		return e, store.ErrNotFound
	}
	err := httpx.Do(ctx, httpClient, http.MethodGet, p.Contact+"/enrollment/"+p.RequestID, nil, &e)
	return e, err
}

// joining polls the contact host, in case its confirmation was missed, and uses
// the configured cluster seed.
func joining(ctx context.Context, d *daemon.Daemon) error {
	return loop.Every(ctx, 3*time.Second, func(ctx context.Context) error {
		p := d.Local.Get().Enrollment
		if p == nil {
			if contact, token, ok := strings.Cut(d.Config.ClusterSeed, "#"); ok {
				if _, err := Join(ctx, d, Request{Address: contact}, token); err != nil {
					slog.Warn("cluster seed", "error", err)
				}
			}
			return nil
		}
		e, err := Status(ctx, d, p.RequestID)
		var refused *httpx.Error
		if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
			e.Status = records.EnrollmentFailed
		} else if err != nil {
			return nil
		}
		switch e.Status {
		case records.EnrollmentCompleted:
			if err := Confirmed(d, Confirm{RequestID: e.ID, Cluster: e.Cluster}); err != nil {
				slog.Warn("enrollment confirmation", "error", err)
			}
		case records.EnrollmentRejected, records.EnrollmentFailed:
			slog.Warn("enrollment ended", "status", e.Status, "error", e.Error)
			return d.Local.Update(func(s *localstate.State) { s.Enrollment = nil })
		}
		return nil
	})
}

// removalCheck asks other daemons whether this node was force removed while it
// cannot reach NATS.
func removalCheck(ctx context.Context, d *daemon.Daemon) error {
	var since time.Time
	return loop.Every(ctx, 5*time.Second, func(ctx context.Context) error {
		if l := d.Link(); l != nil && l.NC.IsConnected() {
			since = time.Time{}
			return nil
		}
		if since.IsZero() {
			since = time.Now()
		}
		c := d.Local.Get().Cluster
		if c == nil || c.Creating || time.Since(since) < 10*time.Second {
			return nil
		}
		for _, p := range c.Peers {
			for _, e := range p.Endpoints {
				var r records.Removal
				rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
				err := httpx.Do(rctx, httpClient, http.MethodGet, e.HTTP+"/removals/"+d.HostID, nil, &r)
				cancel()
				if err == nil && r.Removed && r.ClusterID == c.ID && r.NodeID == d.HostID {
					return d.Leave("force removed at " + r.RemovedAt.Format(time.RFC3339))
				}
			}
		}
		return nil
	})
}

// ---- cluster side ----

func newRecord(ctx context.Context, d *daemon.Daemon, contactID, reachable string) (records.Enrollment, error) {
	s, err := d.Stores()
	if err != nil {
		return records.Enrollment{}, err
	}
	c, err := s.Cluster.Get(ctx, store.KeyIdentity)
	if err != nil {
		return records.Enrollment{}, err
	}
	e := records.Enrollment{ID: records.NewID(), Status: records.EnrollmentPending, CreatedAt: time.Now().UTC(), Initiator: d.HostID}
	e.Cluster.ID, e.Cluster.Name = c.Value.ID, c.Value.Name
	h, err := s.Hosts.Get(ctx, contactID)
	if err != nil {
		return e, fmt.Errorf("contact host %s: %w", contactID, err)
	}
	e.Cluster.ContactNode.NodeID = contactID
	for _, ep := range h.Value.Endpoints {
		if ep.Network == "lan" || e.Cluster.ContactNode.Endpoint == "" {
			e.Cluster.ContactNode.Endpoint = ep.HTTP
		}
	}
	if contactID == d.HostID && reachable != "" {
		if own, err := netinfo.HTTPFor(d.Config, strings.TrimPrefix(reachable, "http://")); err == nil {
			e.Cluster.ContactNode.Endpoint = own
		}
	}
	return e, nil
}

// Add starts an enrollment from the cluster side. Starting it authorizes it.
func Add(ctx context.Context, d *daemon.Daemon, r Request) (records.Enrollment, error) {
	contactID := r.ContactHost
	var joining records.JoiningNode
	switch {
	case r.DiscoveryID != "":
		o, err := discovery.Find(ctx, d, r.DiscoveryID)
		if err != nil {
			return records.Enrollment{}, err
		}
		if contactID == "" {
			contactID = o.ObservedByHostID
		}
		s := d.S()
		if o, err := s.Discovery.Get(ctx, contactID+"."+r.DiscoveryID); err != nil {
			return records.Enrollment{}, fmt.Errorf("%w: contact host %s has not observed this node", ErrRefused, contactID)
		} else {
			joining = records.JoiningNode{DiscoveryID: r.DiscoveryID, Endpoint: o.Value.Advertisement.Endpoints[0]}
		}
	case r.Address != "":
		a, err := normalize(r.Address)
		if err != nil {
			return records.Enrollment{}, err
		}
		joining = records.JoiningNode{Endpoint: a}
		if contactID == "" {
			contactID = d.HostID
		}
	default:
		return records.Enrollment{}, fmt.Errorf("%w: a discovery id or address is required", ErrRefused)
	}
	e, err := newRecord(ctx, d, contactID, joining.Endpoint)
	if err != nil {
		return e, err
	}
	e.JoiningNode = joining
	e.Decision = &records.Decision{Result: "approved", ByNodeID: d.HostID, DecidedAt: time.Now().UTC()}
	_, err = d.S().Enrollments.Create(ctx, e.ID, e)
	return e, err
}

// Receive records a request sent by an unjoined node to this contact host.
func Receive(ctx context.Context, d *daemon.Daemon, r NodeRequest) (records.Enrollment, error) {
	endpoint, err := normalize(r.Endpoint)
	if err != nil {
		return records.Enrollment{}, err
	}
	if r.NodeID == "" || strings.ContainsAny(r.NodeID, ".*> ") {
		return records.Enrollment{}, fmt.Errorf("%w: invalid node id", ErrRefused)
	}
	s, err := d.Stores()
	if err != nil {
		return records.Enrollment{}, err
	}
	if _, err := s.Members.Get(ctx, r.NodeID); err == nil {
		return records.Enrollment{}, fmt.Errorf("%w: node is already a member", ErrRefused)
	}
	if err := checkRemoved(ctx, s, r.NodeID); err != nil {
		return records.Enrollment{}, err
	}
	e, err := newRecord(ctx, d, d.HostID, endpoint)
	if err != nil {
		return e, err
	}
	e.Initiator = r.NodeID
	e.JoiningNode = records.JoiningNode{NodeID: r.NodeID, Name: r.Name, Endpoint: endpoint}
	if r.SeedToken != "" {
		if _, err := s.Seeds.Get(ctx, store.SeedPrefix+hash(r.SeedToken)); err != nil {
			return e, fmt.Errorf("%w: unknown cluster seed", ErrRefused)
		}
		e.Decision = &records.Decision{Result: "approved", ByNodeID: d.HostID, DecidedAt: time.Now().UTC()}
	}
	_, err = s.Enrollments.Create(ctx, e.ID, e)
	return e, err
}

func checkRemoved(ctx context.Context, s *store.Stores, id string) error {
	_, err := s.Removals.Get(ctx, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil
	case err != nil:
		return err
	}
	return fmt.Errorf("%w: node was force removed; clear its removal record first", ErrRefused)
}

// Decide approves or rejects a pending request from any member.
func Decide(ctx context.Context, d *daemon.Daemon, id string, approve bool) (records.Enrollment, error) {
	s, err := d.Stores()
	if err != nil {
		return records.Enrollment{}, err
	}
	e, err := s.Enrollments.Update(ctx, id, func(e *records.Enrollment) error {
		if e.Decision != nil || e.Status != records.EnrollmentPending {
			return fmt.Errorf("%w: request was already decided", ErrRefused)
		}
		e.Decision = &records.Decision{Result: "approved", ByNodeID: d.HostID, DecidedAt: time.Now().UTC()}
		if !approve {
			e.Decision.Result, e.Status = "rejected", records.EnrollmentRejected
		}
		return nil
	})
	return e.Value, err
}

// Seed creates a reusable token that enrolls nodes without approval.
func Seed(ctx context.Context, d *daemon.Daemon) (string, error) {
	s, err := d.Stores()
	if err != nil {
		return "", err
	}
	token := records.NewID() + records.NewID()
	_, err = s.Seeds.Create(ctx, store.SeedPrefix+hash(token), records.ClusterSeed{Token: hash(token), CreatedAt: time.Now().UTC()})
	if err != nil {
		return "", err
	}
	eps := netinfo.Endpoints(d.Config, false)
	if len(eps) == 0 {
		return "", errors.New("no network endpoint")
	}
	return eps[len(eps)-1].HTTP + "#" + token, nil
}

// admission runs on the leader, the only writer of new members.
func admission(ctx context.Context, d *daemon.Daemon) error {
	s := d.S()
	return ctl.Run(ctx, "enrollment/admission", 20*time.Second, func(ctx context.Context, key string) error {
		e, err := s.Enrollments.Get(ctx, key)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		} else if err != nil {
			return err
		}
		n := e.Value.JoiningNode
		if e.Value.Status != records.EnrollmentPending || !e.Value.Approved() || n.NodeID == "" {
			return nil
		}
		if err := checkRemoved(ctx, s, n.NodeID); errors.Is(err, ErrRefused) {
			return finish(ctx, s, key, records.EnrollmentFailed, err.Error())
		} else if err != nil {
			return err
		}
		_, err = s.Members.Create(ctx, n.NodeID, records.Member{
			NodeID: n.NodeID, Name: n.Name, ClusterID: e.Value.Cluster.ID, Status: records.StatusMember, JoinedAt: time.Now().UTC(),
		})
		if errors.Is(err, store.ErrExists) {
			return nil
		}
		return err
	}, ctl.Watch(s.Enrollments, ">", ctl.RecordKey), ctl.Resync(2*time.Minute))
}

func finish(ctx context.Context, s *store.Stores, id string, status records.EnrollmentStatus, message string) error {
	_, err := s.Enrollments.Update(ctx, id, func(e *records.Enrollment) error {
		if e.Status != records.EnrollmentPending {
			return store.ErrSkip
		}
		e.Status, e.Error = status, message
		return nil
	})
	return err
}

// contact performs the HTTP side of enrollments assigned to this host.
func contact(ctx context.Context, d *daemon.Daemon) error {
	s := d.S()
	reconcile := func(ctx context.Context, key string) error {
		entry, err := s.Enrollments.Get(ctx, key)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		} else if err != nil {
			return err
		}
		e := entry.Value
		if e.Cluster.ContactNode.NodeID != d.HostID || e.Status != records.EnrollmentPending || !e.Approved() {
			return nil
		}
		if e.JoiningNode.NodeID == "" {
			if time.Since(e.CreatedAt) > 10*time.Minute {
				return finish(ctx, s, key, records.EnrollmentFailed, "node did not answer in time")
			}
			var node NodeRequest
			invite := Invite{RequestID: e.ID, ClusterID: e.Cluster.ID, Contact: e.Cluster.ContactNode.Endpoint}
			err := httpx.Do(ctx, httpClient, http.MethodPost, e.JoiningNode.Endpoint+"/internal/enrollment/add", invite, &node)
			var refused *httpx.Error
			if errors.As(err, &refused) && refused.Status < 500 {
				return finish(ctx, s, key, records.EnrollmentFailed, refused.Message)
			} else if err != nil {
				return err
			}
			_, err = s.Enrollments.Update(ctx, key, func(e *records.Enrollment) error {
				e.JoiningNode.NodeID, e.JoiningNode.Name = node.NodeID, node.Name
				return nil
			})
			return err // the leader now admits the node
		}
		if _, err := s.Members.Get(ctx, e.JoiningNode.NodeID); errors.Is(err, store.ErrNotFound) {
			return ctl.ErrRecheck
		} else if err != nil {
			return err
		}
		peers, err := stablePeers(ctx, s)
		if err != nil {
			return err
		}
		// Completed is written first: from here the node can also learn the result by polling.
		done, err := s.Enrollments.Update(ctx, key, func(e *records.Enrollment) error {
			e.Status, e.Cluster.Peers = records.EnrollmentCompleted, peers
			return nil
		})
		if err != nil {
			return err
		}
		confirm := Confirm{RequestID: e.ID, Cluster: done.Value.Cluster}
		if err := httpx.Do(ctx, httpClient, http.MethodPost, e.JoiningNode.Endpoint+"/internal/enrollment/confirm", confirm, nil); err != nil {
			slog.Warn("enrollment confirmation not delivered; the node will poll", "node", e.JoiningNode.NodeID, "error", err)
		}
		return nil
	}
	return ctl.Run(ctx, "enrollment/contact", 30*time.Second, reconcile,
		ctl.Watch(s.Enrollments, ">", ctl.RecordKey), ctl.Resync(2*time.Minute))
}

func stablePeers(ctx context.Context, s *store.Stores) ([]records.Peer, error) {
	members, err := s.Members.List(ctx)
	if err != nil {
		return nil, err
	}
	var out []records.Peer
	for _, m := range store.Values(members) {
		if !m.IsStable() {
			continue
		}
		h, err := s.Hosts.Get(ctx, m.NodeID)
		if err != nil {
			return nil, err
		}
		out = append(out, records.Peer{NodeID: m.NodeID, Name: m.Name, Stable: true, Endpoints: h.Value.Endpoints})
	}
	if len(out) == 0 {
		return nil, errors.New("no member-stable endpoints known")
	}
	return out, nil
}
