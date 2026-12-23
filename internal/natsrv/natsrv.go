// Package natsrv runs the embedded NATS servers and the client connection. It
// contains no cluster policy.
package natsrv

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"nixmox/internal/loop"
	"nixmox/internal/records"
)

// NATS is unauthenticated on the network in v1 (docs/future.md). The named
// system user only separates administrative requests from application traffic.
const (
	appUser   = "nixmox"
	adminUser = "nixmox-system"
)

type Config struct {
	Host                string
	Dir                 string
	Port, RoutePort     int
	BootPort, BootRoute int
}

// Spec describes one server start.
type Spec struct {
	Kind    records.ServerKind
	Name    string
	Cluster string   // cluster id
	Routes  []string // routes to other hosts' primaries
}

type Manager struct {
	cfg    Config
	mu     sync.Mutex
	run    map[records.ServerKind]*instance
	Events chan struct{} // signalled when a server starts or stops
}

type instance struct {
	srv  *server.Server
	opts *server.Options
}

func NewManager(cfg Config) *Manager {
	return &Manager{cfg: cfg, run: map[records.ServerKind]*instance{}, Events: make(chan struct{}, 1)}
}

func (m *Manager) dir(k records.ServerKind) string { return filepath.Join(m.cfg.Dir, string(k)) }

func (m *Manager) routePort(k records.ServerKind) int {
	if k == records.Bootstrap {
		return m.cfg.BootRoute
	}
	return m.cfg.RoutePort
}

func (m *Manager) localRoute(k records.ServerKind) string {
	host := m.cfg.Host
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "nats-route://" + net.JoinHostPort(host, strconv.Itoa(m.routePort(k)))
}

// Start launches a server and returns once it accepts connections. JetStream
// readiness needs quorum and is observed separately with Healthy.
func (m *Manager) Start(ctx context.Context, spec Spec) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur := m.run[spec.Kind]; cur != nil && cur.srv.Running() {
		return nil
	}
	port := m.cfg.Port
	other := records.Bootstrap
	if spec.Kind == records.Bootstrap {
		port, other = m.cfg.BootPort, records.Primary
	}
	opts := &server.Options{
		ServerName: spec.Name,
		Host:       m.cfg.Host,
		Port:       port,
		JetStream:  true,
		StoreDir:   m.dir(spec.Kind),
		// A host that loses power does not close its connections. The default pings
		// need two minutes to notice.
		Cluster: server.ClusterOpts{Name: spec.Cluster, Host: m.cfg.Host, Port: m.routePort(spec.Kind),
			PingInterval: 5 * time.Second, MaxPingsOut: 3},
		Tags:       []string{string(spec.Kind)},
		NoSigs:     true,
		NoAuthUser: appUser,
	}
	sys := server.NewAccount("SYS")
	opts.Accounts = []*server.Account{sys}
	opts.SystemAccount = sys.Name
	opts.Users = []*server.User{
		{Username: appUser, Password: appUser}, // the global account, where JetStream is on by default
		{Username: adminUser, Password: adminUser, Account: sys},
	}
	// The sibling server is always listed, so two local servers find each other
	// whichever starts first.
	for _, r := range append([]string{m.localRoute(other)}, spec.Routes...) {
		u, err := url.Parse(r)
		if err != nil {
			return fmt.Errorf("route %q: %w", r, err)
		}
		opts.Routes = append(opts.Routes, u)
	}
	srv, err := server.NewServer(opts)
	if err != nil {
		return fmt.Errorf("start %s server: %w", spec.Kind, err)
	}
	fatal := make(chan string, 1)
	srv.SetLoggerV2(natsLogger{slog.With("natsServer", string(spec.Kind)), fatal}, false, false, false)
	srv.Start()
	deadline := time.Now().Add(20 * time.Second)
	for !srv.ReadyForConnections(100 * time.Millisecond) {
		cause := ""
		select {
		case cause = <-fatal:
		default:
			if ctx.Err() == nil && time.Now().Before(deadline) {
				continue
			}
			cause = "not ready in time"
		}
		srv.Shutdown()
		srv.WaitForShutdown()
		return fmt.Errorf("start %s server: %s", spec.Kind, cause)
	}
	m.run[spec.Kind] = &instance{srv, opts}
	m.signal()
	return nil
}

func (m *Manager) signal() {
	select {
	case m.Events <- struct{}{}:
	default:
	}
}

func (m *Manager) get(k records.ServerKind) *server.Server {
	m.mu.Lock()
	defer m.mu.Unlock()
	if i := m.run[k]; i != nil && i.srv.Running() {
		return i.srv
	}
	return nil
}

func (m *Manager) Running(k records.ServerKind) bool { return m.get(k) != nil }

// Healthy reports whether the server is current in the metadata group.
func (m *Manager) Healthy(k records.ServerKind) error {
	srv := m.get(k)
	if srv == nil {
		return errors.New("not running")
	}
	h := srv.Healthz(&server.HealthzOptions{JSMetaOnly: true})
	if h.Status != "ok" {
		return errors.New(h.Error)
	}
	if info, err := srv.Jsz(nil); err != nil {
		return err
	} else if info.Meta == nil || info.Meta.Leader == "" {
		return errors.New("no metadata leader")
	}
	return nil
}

// Stop shuts a server down. With wipe it also deletes storage, ending this incarnation.
func (m *Manager) Stop(k records.ServerKind, wipe bool) error {
	m.mu.Lock()
	i := m.run[k]
	delete(m.run, k)
	m.mu.Unlock()
	if i != nil {
		i.srv.Shutdown()
		i.srv.WaitForShutdown()
		m.signal()
	}
	if wipe {
		return os.RemoveAll(m.dir(k))
	}
	return nil
}

func (m *Manager) StopAll(wipe bool) error {
	return errors.Join(m.Stop(records.Bootstrap, wipe), m.Stop(records.Primary, wipe))
}

// Leader reports whether a local server holds JetStream metadata leadership.
func (m *Manager) Leader() bool {
	for _, k := range records.ServerKinds {
		if s := m.get(k); s != nil && s.JetStreamIsLeader() {
			return true
		}
	}
	return false
}

// MetaPeer is one server in the JetStream metadata group.
type MetaPeer struct {
	ID      string `json:"id"`   // stable hash of the server name
	Name    string `json:"name"` // unknown for a peer not seen since this server started
	Current bool   `json:"current"`
	Offline bool   `json:"offline"`
}

type MetaInfo struct {
	Leader string     `json:"leader"`
	Peers  []MetaPeer `json:"peers"` // includes the leader
	Size   int        `json:"size"`
}

// PeerID computes the id NATS gives a server name. Offline peers can only be
// matched by id, because their names are not stored.
func PeerID(name string) string {
	const digits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	sum := sha256.Sum256([]byte(name))
	id := make([]byte, 8)
	for i := range id {
		id[i] = digits[sum[i]%62]
	}
	return string(id)
}

func (i MetaInfo) Has(server string) bool {
	return slices.ContainsFunc(i.Peers, func(p MetaPeer) bool { return p.ID == PeerID(server) })
}

// Quorum is the number of servers the group needs.
func (i MetaInfo) Quorum() int { return i.Size/2 + 1 }

func (i MetaInfo) Online() int {
	n := 0
	for _, p := range i.Peers {
		if !p.Offline {
			n++
		}
	}
	return n
}

// Meta returns the metadata group as seen by a local server.
func (m *Manager) Meta() (MetaInfo, error) {
	for _, k := range records.ServerKinds {
		srv := m.get(k)
		if srv == nil {
			continue
		}
		info, err := srv.Jsz(nil)
		if err != nil || info.Meta == nil {
			continue
		}
		out := MetaInfo{Leader: info.Meta.Leader, Size: info.Meta.Size}
		seen := map[string]bool{}
		// NATS needs up to four minutes to call a silent peer offline. Every server has
		// a route to every other, and routes notice within seconds.
		routed := map[string]bool{}
		for _, name := range routedServers(srv) {
			routed[PeerID(name)] = true
		}
		for _, r := range info.Meta.Replicas {
			offline := r.Offline || r.Peer != PeerID(srv.Name()) && !routed[r.Peer]
			out.Peers = append(out.Peers, MetaPeer{r.Peer, r.Name, r.Current && !offline, offline})
			seen[r.Peer] = true
		}
		for _, name := range []string{srv.Name(), info.Meta.Leader} {
			if id := PeerID(name); name != "" && !seen[id] {
				out.Peers = append(out.Peers, MetaPeer{ID: id, Name: name, Current: true})
				seen[id] = true
			}
		}
		return out, nil
	}
	return MetaInfo{}, errors.New("no local NATS server")
}

// EnsureRoutes adds missing routes to a running primary. Routes normally spread by
// gossip; this only repairs a peer that moved while this server kept running.
func (m *Manager) EnsureRoutes(routes []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.run[records.Primary]
	if i == nil || !i.srv.Running() {
		return nil
	}
	have := map[string]bool{}
	for _, u := range i.opts.Routes {
		have[u.String()] = true
	}
	next := i.opts.Clone()
	for _, r := range routes {
		if u, err := url.Parse(r); err == nil && !have[u.String()] {
			next.Routes = append(next.Routes, u)
		}
	}
	if len(next.Routes) == len(i.opts.Routes) {
		return nil
	}
	if err := i.srv.ReloadOptions(next); err != nil {
		return err
	}
	i.opts = next
	return nil
}

// ConnectedServers lists the names of servers routed to the local primary.
func (m *Manager) ConnectedServers() []string {
	if srv := m.get(records.Primary); srv != nil {
		return routedServers(srv)
	}
	return nil
}

func routedServers(srv *server.Server) []string {
	rz, err := srv.Routez(nil)
	if err != nil {
		return nil
	}
	var out []string
	for _, r := range rz.Routes {
		if !slices.Contains(out, r.RemoteName) {
			out = append(out, r.RemoteName)
		}
	}
	return out
}

// ---- client connection ----

// Link is the node's NATS client. Its dialer picks the local primary when it is
// running and otherwise the first reachable candidate, so role and network
// changes never replace the connection object that components hold.
type Link struct {
	NC, Admin  *nats.Conn
	m          *Manager
	candidates func() []string
}

// Connect blocks until a server is reachable or ctx ends.
func (m *Manager) Connect(ctx context.Context, name string, candidates func() []string) (*Link, error) {
	l := &Link{m: m, candidates: candidates}
	opts := func(user string) []nats.Option {
		return []nats.Option{
			nats.Name(name), nats.UserInfo(user, user),
			nats.SetCustomDialer(l), nats.SkipHostLookup(), nats.Timeout(6 * time.Second),
			nats.MaxReconnects(-1), nats.ReconnectWait(500 * time.Millisecond), nats.ReconnectJitter(200*time.Millisecond, 0),
			nats.IgnoreDiscoveredServers(), nats.PingInterval(5 * time.Second), nats.MaxPingsOutstanding(3),
			nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
				if user == appUser {
					slog.Warn("NATS disconnected", "error", err)
				}
			}),
			nats.ReconnectHandler(func(c *nats.Conn) {
				if user == appUser {
					slog.Info("NATS reconnected", "server", c.ConnectedServerName())
				}
			}),
		}
	}
	err := loop.Until(ctx, time.Second, func(context.Context) (bool, error) {
		nc, err := nats.Connect("nats://cluster:4222", opts(appUser)...)
		if err != nil {
			return false, err
		}
		l.NC = nc
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	l.Admin, err = nats.Connect("nats://cluster:4222", opts(adminUser)...)
	if err != nil {
		l.NC.Close()
		return nil, err
	}
	return l, nil
}

func (l *Link) Dial(network, _ string) (net.Conn, error) {
	if srv := l.m.get(records.Primary); srv != nil {
		return srv.InProcessConn()
	}
	err := errors.New("no reachable NATS server known")
	for _, c := range l.candidates() {
		u, perr := url.Parse(c)
		if perr != nil {
			continue
		}
		conn, derr := net.DialTimeout(network, u.Host, 1500*time.Millisecond)
		if derr == nil {
			return conn, nil
		}
		err = derr
	}
	return nil, err
}

// Rehome reconnects so the dialer chooses again, after a local server started.
func (l *Link) Rehome() error { return errors.Join(l.NC.ForceReconnect(), l.Admin.ForceReconnect()) }

func (l *Link) Close() {
	l.NC.Close()
	l.Admin.Close()
}

// ---- metadata administration ----

func (l *Link) admin(ctx context.Context, subject string, req, resp any) error {
	raw, err := json.Marshal(req)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second) // callers retry; only a leader answers
	defer cancel()
	msg, err := l.Admin.RequestWithContext(ctx, subject, raw)
	if err != nil {
		return fmt.Errorf("%s: %w", subject, err)
	}
	return json.Unmarshal(msg.Data, resp)
}

// RemovePeer deletes a server from the metadata group and waits until the group
// no longer lists it. It must run where a local server is in the group. The
// reply alone is not trusted: a new leader may not know the server yet.
func (l *Link) RemovePeer(ctx context.Context, name string) error {
	gone := func() (bool, error) {
		meta, err := l.m.Meta()
		if err != nil {
			return false, err
		}
		if meta.Leader == "" {
			return false, errors.New("no metadata leader")
		}
		return !meta.Has(name), nil
	}
	for {
		if ok, err := gone(); ok || err != nil {
			return err
		}
		var resp server.JSApiMetaServerRemoveResponse
		req := server.JSApiMetaServerRemoveRequest{Server: name, Peer: PeerID(name)}
		if err := l.admin(ctx, server.JSApiRemoveServer, req, &resp); err != nil {
			return err
		}
		if resp.Error != nil && resp.Error.ErrCode != uint16(server.JSClusterServerNotMemberErr) {
			return fmt.Errorf("remove peer %s: %w", name, resp.Error)
		}
		if err := loop.Sleep(ctx, 300*time.Millisecond); err != nil {
			return err
		}
	}
}

// StepDown moves metadata leadership, preferably to the named server.
func (l *Link) StepDown(ctx context.Context, preferred string) error {
	var resp server.JSApiLeaderStepDownResponse
	req := server.JSApiLeaderStepdownRequest{}
	if preferred != "" {
		req.Placement = &server.Placement{Preferred: preferred}
	}
	if err := l.admin(ctx, server.JSApiLeaderStepDown, req, &resp); err != nil {
		return err
	}
	if resp.Error != nil {
		return fmt.Errorf("metadata step down: %w", resp.Error)
	}
	return nil
}

// Rescue lowers the metadata quorum on this survivor to one, temporarily.
func (l *Link) Rescue(ctx context.Context) error {
	var resp server.JSApiMetaRescueResponse
	if err := l.admin(ctx, server.JSApiMetaRescue, server.JSApiMetaRescueRequest{QuorumNeeded: 1}, &resp); err != nil {
		return err
	}
	if resp.Error != nil {
		return resp.Error
	}
	return nil
}

// EvacuateStream asks NATS to move a stream replica off a server, adding the
// replacement before the old replica leaves.
func (l *Link) EvacuateStream(ctx context.Context, stream, peer string) error {
	raw, _ := json.Marshal(server.JSApiStreamEvacuatePeerRequest{Peer: peer})
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	msg, err := l.NC.RequestWithContext(ctx, fmt.Sprintf(server.JSApiStreamEvacuatePeerT, stream), raw)
	if err != nil {
		return err
	}
	var resp server.JSApiStreamEvacuatePeerResponse
	if err := json.Unmarshal(msg.Data, &resp); err != nil {
		return err
	}
	if resp.Error != nil && resp.Error.ErrCode != uint16(server.JSClusterPeerNotMemberErr) {
		return fmt.Errorf("evacuate %s from %s: %w", stream, peer, resp.Error)
	}
	return nil
}

type natsLogger struct {
	l     *slog.Logger
	fatal chan string // e.g. a port that cannot be bound
}

func (n natsLogger) Noticef(f string, a ...any) { n.l.Debug(fmt.Sprintf(f, a...)) }
func (n natsLogger) Warnf(f string, a ...any)   { n.l.Warn(fmt.Sprintf(f, a...)) }
func (n natsLogger) Fatalf(f string, a ...any) {
	n.l.Error(fmt.Sprintf(f, a...))
	select {
	case n.fatal <- fmt.Sprintf(f, a...):
	default:
	}
}
func (n natsLogger) Errorf(f string, a ...any) {
	msg := fmt.Sprintf(f, a...)
	if strings.Contains(msg, "Error trying to connect to route") {
		n.l.Debug(msg)
		return
	}
	n.l.Error(msg)
}
func (n natsLogger) Debugf(string, ...any) {}
func (n natsLogger) Tracef(string, ...any) {}
