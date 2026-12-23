// Package daemon supervises components. It knows how to start, stop and restart
// them from a small State; what they do lives in internal/features.
package daemon

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"nixmox/internal/localstate"
	"nixmox/internal/natsrv"
	"nixmox/internal/records"
	"nixmox/internal/safe"
	"nixmox/internal/store"
	"nixmox/internal/sysexec"
)

// Version is set at build time.
var Version = "0.1.0-dev"

var ErrUnjoined = errors.New("this node is not in a cluster")

// State decides which components run.
type State struct {
	InCluster bool // persisted membership, regardless of connectivity
	Joined    bool // InCluster, with the NATS client connected once and stores open
	Leader    bool // a local server holds JetStream metadata leadership
}

func Unjoined(s State) bool  { return !s.InCluster }
func InCluster(s State) bool { return s.InCluster }
func Joined(s State) bool    { return s.Joined }
func Leader(s State) bool    { return s.Joined && s.Leader }

// Component runs while When is true. Run blocks until ctx ends; returning early
// restarts it with backoff.
type Component struct {
	Name string
	When func(State) bool // nil: always
	Run  func(ctx context.Context, d *Daemon) error
}

// Daemon holds the handles components share.
type Daemon struct {
	Config    Config
	Local     *localstate.Store
	NATS      *natsrv.Manager
	Exec      sysexec.Runner
	HostID    string
	BootID    string
	StartedAt time.Time

	components []*running
	link       atomic.Pointer[natsrv.Link]
	stores     atomic.Pointer[store.Stores]
	stopping   atomic.Bool

	mu    sync.Mutex
	state State
	kick  chan struct{}
}

type running struct {
	Component
	cancel context.CancelFunc
	done   chan struct{}
	health records.ComponentHealth
}

func New(cfg Config) (*Daemon, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	name := cfg.Name
	if name == "" {
		name, _ = os.Hostname()
	}
	local, err := localstate.Open(cfg.StateDir, name)
	if err != nil {
		return nil, err
	}
	boot, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	s := local.Get()
	return &Daemon{
		Config: cfg, Local: local, Exec: sysexec.Host{}, HostID: s.NodeID,
		BootID: strings.TrimSpace(string(boot)), StartedAt: time.Now().UTC(),
		NATS: natsrv.NewManager(natsrv.Config{
			Host: cfg.NATSHost, Dir: cfg.StateDir + "/nats",
			Port: cfg.NATSPort, RoutePort: cfg.RoutePort, BootPort: cfg.BootstrapPort, BootRoute: cfg.BootstrapRoute,
		}),
		state: State{InCluster: s.Cluster != nil},
		kick:  make(chan struct{}, 1),
	}, nil
}

func (d *Daemon) Add(components ...Component) {
	for _, c := range components {
		d.components = append(d.components, &running{Component: c})
	}
}

// Stores returns the shared records, or ErrUnjoined.
func (d *Daemon) Stores() (*store.Stores, error) {
	if s := d.stores.Load(); s != nil {
		return s, nil
	}
	if d.State().InCluster {
		return nil, errors.New("not connected to the cluster yet")
	}
	return nil, ErrUnjoined
}

// Link is non-nil while Joined.
func (d *Daemon) Link() *natsrv.Link { return d.link.Load() }

// S is Stores for components that run only while Joined.
func (d *Daemon) S() *store.Stores { return d.stores.Load() }

func (d *Daemon) SetConnection(l *natsrv.Link, s *store.Stores) {
	d.link.Store(l)
	d.stores.Store(s)
}

func (d *Daemon) State() State {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.state
}

// SetState changes the state; the supervisor then starts and stops components.
func (d *Daemon) SetState(fn func(*State)) {
	d.mu.Lock()
	before := d.state
	fn(&d.state)
	after := d.state
	d.mu.Unlock()
	if before != after {
		slog.Info("daemon state", "inCluster", after.InCluster, "joined", after.Joined, "leader", after.Leader)
		select {
		case d.kick <- struct{}{}:
		default:
		}
	}
}

// Enter persists cluster membership; components then connect to it.
func (d *Daemon) Enter(c localstate.Cluster) error {
	err := d.Local.Update(func(s *localstate.State) {
		s.Cluster, s.Enrollment = &c, nil
	})
	if err == nil {
		d.SetState(func(s *State) { s.InCluster = true })
	}
	return err
}

// Leave makes the node unjoined and stops everything that belongs to the cluster.
func (d *Daemon) Leave(reason string) error {
	slog.Warn("leaving cluster", "reason", reason)
	err := d.Local.Update(func(s *localstate.State) {
		s.Cluster, s.Enrollment, s.ResumeTaskIDs = nil, nil, nil
	})
	if err == nil {
		d.SetState(func(s *State) { *s = State{} })
	}
	return err
}

func (d *Daemon) Stopping() bool { return d.stopping.Load() }

// MarkStopping is set when a power task takes the daemon or host down.
func (d *Daemon) MarkStopping(v bool) { d.stopping.Store(v) }

func (d *Daemon) ComponentHealth() map[string]records.ComponentHealth {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := map[string]records.ComponentHealth{}
	for _, c := range d.components {
		if c.cancel != nil {
			out[c.Name] = c.health
		}
	}
	return out
}

// Run supervises components until ctx ends.
func (d *Daemon) Run(ctx context.Context) error {
	defer d.Local.Close()
	slog.Info("nixmox daemon", "version", Version, "nodeId", d.HostID, "environment", d.Config.Environment)
	for {
		d.apply(ctx)
		select {
		case <-ctx.Done():
			d.MarkStopping(true)
			d.stop(slices.Clone(d.components))
			return nil
		case <-d.kick:
		}
	}
}

func (d *Daemon) apply(ctx context.Context) {
	state := d.State()
	var stop []*running
	for _, c := range d.components {
		if c.cancel != nil && c.When != nil && !c.When(state) {
			stop = append(stop, c)
		}
	}
	d.stop(stop)
	for _, c := range d.components {
		if c.cancel == nil && (c.When == nil || c.When(state)) {
			cctx, cancel := context.WithCancel(ctx)
			d.mu.Lock()
			c.cancel, c.done = cancel, make(chan struct{})
			c.health = records.ComponentHealth{State: "running"}
			d.mu.Unlock()
			go d.keep(cctx, c, c.done)
		}
	}
}

// stop cancels in reverse registration order, so a connection outlives its users.
func (d *Daemon) stop(list []*running) {
	slices.Reverse(list)
	for _, c := range list {
		if c.cancel == nil {
			continue
		}
		c.cancel()
		select {
		case <-c.done:
		case <-time.After(10 * time.Second):
			slog.Error("component did not stop, abandoning it", "component", c.Name)
		}
		d.mu.Lock()
		c.cancel = nil
		d.mu.Unlock()
	}
}

// keep restarts a component after every failure, never giving up.
func (d *Daemon) keep(ctx context.Context, c *running, done chan struct{}) {
	defer close(done)
	delay := time.Second
	for {
		began := time.Now()
		err := safe.Call(func() error { return c.Run(ctx, d) })
		if ctx.Err() != nil {
			return
		}
		if time.Since(began) > 5*time.Minute {
			delay = time.Second
		}
		if err == nil {
			err = errors.New("returned unexpectedly")
		}
		slog.Error("component stopped, restarting", "component", c.Name, "in", delay, "error", err)
		d.mu.Lock()
		c.health = records.ComponentHealth{State: "restarting", Restarts: c.health.Restarts + 1, LastError: err.Error()}
		d.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, time.Minute)
		d.mu.Lock()
		c.health.State = "running"
		d.mu.Unlock()
	}
}
