package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"nixmox/internal/api"
	"nixmox/internal/daemon"
	"nixmox/internal/httpx"
	"nixmox/internal/loop"
	"nixmox/internal/records"
	"nixmox/internal/testport"
)

func TestMain(m *testing.M) {
	level := slog.LevelError + 4
	if os.Getenv("NIXMOX_TEST_LOG") != "" {
		level = slog.LevelInfo
	}
	gin.SetMode(gin.ReleaseMode)
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))
	os.Exit(m.Run())
}

// host is a real daemon in this process. Tests drive it only through HTTP.
type host struct {
	t      *testing.T
	cfg    daemon.Config
	d      *daemon.Daemon
	url    string
	cancel context.CancelFunc
	done   chan struct{}
}

func newHost(t *testing.T, name string, change ...func(*daemon.Config)) *host {
	var p [5]int
	for i := range p {
		p[i] = testport.Get()
	}
	cfg := daemon.DefaultConfig()
	cfg.Name, cfg.StateDir = name, t.TempDir()
	cfg.Listen = fmt.Sprintf("127.0.0.1:%d", p[0])
	cfg.Advertise, cfg.NATSHost = []string{"127.0.0.1"}, "127.0.0.1"
	cfg.NATSPort, cfg.RoutePort, cfg.BootstrapPort, cfg.BootstrapRoute = p[1], p[2], p[3], p[4]
	cfg.DiscoveryPort = 0
	for _, fn := range change {
		fn(&cfg)
	}
	h := &host{t: t, cfg: cfg, url: "http://" + cfg.Listen}
	h.start()
	t.Cleanup(h.stop)
	return h
}

func (h *host) start() {
	d, err := New(h.cfg)
	if err != nil {
		h.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.d, h.cancel, h.done = d, cancel, make(chan struct{})
	go func() { defer close(h.done); _ = d.Run(ctx) }()
	h.eventually("api up", func() error { return h.get("/health", nil) })
}

func (h *host) stop() {
	h.cancel()
	<-h.done
}

func (h *host) id() string { return h.d.HostID }
func (h *host) call(method, path string, in, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	return httpx.Do(ctx, http.DefaultClient, method, h.url+path, in, out)
}
func (h *host) get(path string, out any) error { return h.call(http.MethodGet, path, nil, out) }
func (h *host) post(path string, in, out any) {
	h.t.Helper()
	if err := h.call(http.MethodPost, path, in, out); err != nil {
		h.t.Fatalf("POST %s: %v", path, err)
	}
}

func (h *host) eventually(what string, fn func() error) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	began := time.Now()
	if err := loop.Until(ctx, 200*time.Millisecond, func(context.Context) (bool, error) { return true, fn() }); err != nil {
		h.t.Fatalf("%s: %v", what, err)
	}
	h.t.Logf("%-40s %s", what, time.Since(began).Round(10*time.Millisecond))
}

func (h *host) task(t records.Task) records.Task {
	h.t.Helper()
	defer func() {
		if h.t.Failed() {
			h.dump()
			var p api.Page[records.LogEntry]
			_ = h.get("/tasks/"+t.ID+"/logs", &p)
			for _, e := range p.Items {
				h.t.Log(e.Time.Format("05.000"), e.Message, e.Attrs)
			}
		}
	}()
	h.eventually(t.Type, func() error {
		if err := h.get("/tasks/"+t.ID, &t); err != nil {
			return err
		}
		if !t.Status.Done() {
			return fmt.Errorf("still %s", t.Status)
		}
		return nil
	})
	if t.Status != records.Succeeded {
		raw, _ := json.MarshalIndent(t, "", " ")
		h.t.Fatalf("task did not succeed: %s", raw)
	}
	return t
}

func (h *host) run(path string, in any) records.Task {
	h.t.Helper()
	var t records.Task
	h.post(path, in, &t)
	return h.task(t)
}

func (h *host) health() (out api.Health) { _ = h.get("/health", &out); return }

func (h *host) healthy() {
	h.t.Helper()
	h.eventually(h.cfg.Name+" healthy", func() error {
		if s := h.health(); s.Status != "online" || s.Membership == records.Unjoined {
			return fmt.Errorf("%+v", s)
		}
		return nil
	})
}

func (h *host) unjoined() {
	h.t.Helper()
	h.eventually(h.cfg.Name+" unjoined", func() error {
		if s := h.health(); s.Membership != records.Unjoined {
			return fmt.Errorf("%+v", s)
		}
		return nil
	})
}

// quorum waits for a settled cluster with the given metadata group and replicas.
func (h *host) quorum(servers, replicas int) api.Quorum {
	h.t.Helper()
	var q api.Quorum
	h.eventually(fmt.Sprintf("quorum of %d, R%d", servers, replicas), func() error {
		q = api.Quorum{}
		if err := h.get("/cluster/quorum", &q); err != nil {
			return err
		}
		if q.Size != servers || q.Online != servers || q.Replicas != replicas || !q.Settled {
			return fmt.Errorf("%+v", q)
		}
		return nil
	})
	return q
}

func (h *host) create() string {
	var c records.Cluster
	h.post("/cluster", map[string]string{"name": "test"}, &c)
	h.healthy()
	return c.ID
}

// join adds h by address from the cluster side.
func (h *host) join(contact *host) {
	h.t.Helper()
	contact.post("/enrollment/request", map[string]string{"address": h.url}, nil)
	h.healthy()
}

func (h *host) owners(c *host) (out []string) {
	var p api.Page[api.HostView]
	_ = c.get("/hosts", &p)
	for _, v := range p.Items {
		if v.BootstrapOwner {
			out = append(out, v.NodeID)
		}
	}
	return
}

func TestGrowAndShrink(t *testing.T) {
	slow(t)
	t.Parallel()
	a, b, c := newHost(t, "a"), newHost(t, "b"), newHost(t, "c")
	a.unjoined()
	a.create()
	a.quorum(2, 2)
	b.join(a)
	c.join(a)
	promoted := a.run("/hosts/"+b.id()+"/promote", nil)
	if len(promoted.Links.ChildTasks) != 1 {
		t.Fatal("promotion did not verify routes")
	}
	a.quorum(3, 3)
	b.run("/hosts/"+c.id()+"/promote", nil)
	a.quorum(3, 3)
	if o := a.owners(a); len(o) != 0 {
		t.Fatalf("bootstrap still runs on %v", o)
	}
	// Demote the creator: leadership and the bootstrap have to move.
	b.run("/hosts/"+a.id()+"/demote", nil)
	b.quorum(3, 3)
	if o := b.owners(b); len(o) != 1 || o[0] == a.id() {
		t.Fatalf("bootstrap owners %v", o)
	}
	a.healthy()
	// Remove the bootstrap owner: make before break.
	owner, other := b, c
	if b.owners(b)[0] == c.id() {
		owner, other = c, b
	}
	other.run("/hosts/"+owner.id()+"/remove", nil)
	owner.unjoined()
	other.quorum(2, 2)
	if err := other.call(http.MethodPost, "/hosts/"+other.id()+"/demote", nil, nil); err == nil {
		var p api.Page[records.Task]
		other.eventually("last stable host stays", func() error {
			if err := other.get("/tasks?type=node-demotion&status=failed", &p); err != nil {
				return err
			}
			if len(p.Items) != 1 || !strings.Contains(p.Items[0].Error.Message, "last member-stable") {
				return fmt.Errorf("%+v", p.Items)
			}
			return nil
		})
	}
	other.run("/hosts/"+a.id()+"/remove", nil)
	a.unjoined()
	other.post("/cluster/destroy", map[string]string{"confirm": other.health().ClusterID}, nil)
	other.unjoined()
}

func TestRequestToJoinAndForceRemoval(t *testing.T) {
	slow(t)
	t.Parallel()
	a, b := newHost(t, "a"), newHost(t, "b")
	a.create()
	var e records.Enrollment
	b.post("/enrollment/request", map[string]string{"address": a.url}, &e)
	if e.Status != records.EnrollmentPending || e.Decision != nil {
		t.Fatalf("%+v", e)
	}
	a.post("/enrollment/"+e.ID+"/reject", nil, nil)
	b.eventually("rejection noticed", func() error {
		if b.d.Local.Get().Enrollment != nil {
			return fmt.Errorf("still pending")
		}
		return nil
	})
	b.post("/enrollment/request", map[string]string{"address": a.url}, &e)
	a.post("/enrollment/"+e.ID+"/approve", nil, nil)
	b.healthy()

	b.stop()
	a.run("/hosts/"+b.id()+"/remove", map[string]bool{"force": true})
	b.start()
	b.unjoined()
	if err := b.call(http.MethodPost, "/enrollment/request", map[string]string{"address": a.url}, nil); err == nil {
		t.Fatal("force-removed node could request to join")
	}
	if err := a.call(http.MethodDelete, "/removals/"+b.id(), nil, nil); err != nil {
		t.Fatal(err)
	}
	b.join(a)
}

func TestColdRestartAndRecovery(t *testing.T) {
	slow(t)
	t.Parallel()
	a, b, c := newHost(t, "a"), newHost(t, "b"), newHost(t, "c")
	id := a.create()
	b.join(a)
	c.join(a)
	a.run("/hosts/"+b.id()+"/promote", nil)
	a.run("/hosts/"+c.id()+"/promote", nil)
	a.quorum(3, 3)
	// One host down: still available. All down and back: same cluster.
	c.stop()
	a.healthy()
	b.stop()
	a.stop()
	a.start()
	b.start()
	c.start()
	a.quorum(3, 3)
	// Two hosts are lost for good.
	b.stop()
	c.stop()
	a.eventually("quorum lost", func() error {
		if a.health().Checks["cluster"].Status == "healthy" {
			return fmt.Errorf("cluster still answers")
		}
		return nil
	})
	var out struct{ Tasks []records.Task }
	a.eventually("recovered", func() error {
		return a.call(http.MethodPost, "/cluster/recover", api.ClusterConfirm{Confirm: id, NodeIDs: []string{b.id(), c.id()}}, &out)
	})
	for _, task := range out.Tasks {
		a.task(task)
	}
	a.quorum(2, 2)
	a.healthy()
}

// dump explains a stuck cluster.
func (h *host) dump() {
	var q api.Quorum
	_ = h.get("/cluster/quorum", &q)
	h.t.Logf("%s quorum %+v", h.cfg.Name, q)
	var p api.Page[api.HostView]
	_ = h.get("/hosts", &p)
	for _, v := range p.Items {
		h.t.Logf("%s member %s %+v observed %+v", h.cfg.Name, v.Name, v.Member, v.Observed.Servers)
	}
}

func slow(t *testing.T) {
	if testing.Short() {
		t.Skip("runs several daemons for about a minute")
	}
}
