package natsrv

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"nixmox/internal/loop"
	"nixmox/internal/records"
	"nixmox/internal/testport"
)

type node struct {
	*Manager
	name string
	cfg  Config
}

func newNode(t *testing.T, name string) *node {
	cfg := Config{Host: "127.0.0.1", Dir: t.TempDir(), Port: testport.Get(), RoutePort: testport.Get(), BootPort: testport.Get(), BootRoute: testport.Get()}
	n := &node{NewManager(cfg), name, cfg}
	t.Cleanup(func() { n.StopAll(false) })
	return n
}

func (n *node) start(t *testing.T, k records.ServerKind, peers ...*node) string {
	name := n.name + "-" + string(k)
	var routes []string
	for _, p := range peers {
		routes = append(routes, p.localRoute(records.Primary))
	}
	if err := n.Start(t.Context(), Spec{Kind: k, Name: name, Cluster: "c1", Routes: routes}); err != nil {
		t.Fatal(err)
	}
	return name
}

func eventually(t *testing.T, what string, cond func(context.Context) (bool, error)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	began := time.Now()
	if err := loop.Until(ctx, 100*time.Millisecond, cond); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	t.Logf("%s after %s", what, time.Since(began).Round(time.Millisecond))
}

func streamPeers(ctx context.Context, js jetstream.JetStream) ([]string, bool, error) {
	s, err := js.Stream(ctx, "KV_test")
	if err != nil {
		return nil, false, err
	}
	c := s.CachedInfo().Cluster
	names, current := []string{c.Leader}, c.Leader != ""
	for _, r := range c.Replicas {
		names = append(names, r.Name)
		current = current && r.Current && !r.Offline
	}
	return names, current, nil
}

type cluster struct {
	t    *testing.T
	link *Link
	js   jetstream.JetStream
	kv   jetstream.KeyValue
}

func healthy(t *testing.T, n *node, k records.ServerKind) {
	eventually(t, n.name+" "+string(k)+" healthy", func(context.Context) (bool, error) { return true, n.Healthy(k) })
}

// newCluster starts a primary and its bootstrap on a, then primaries on the others.
func newCluster(t *testing.T, a *node, others ...*node) (*cluster, string) {
	a.start(t, records.Primary)
	boot := a.start(t, records.Bootstrap)
	healthy(t, a, records.Primary)
	healthy(t, a, records.Bootstrap)
	link, err := a.Connect(t.Context(), "test", func() []string { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(link.Close)
	js, _ := jetstream.New(link.NC)
	kv, err := js.CreateKeyValue(t.Context(), jetstream.KeyValueConfig{Bucket: "test", Replicas: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.PutString(t.Context(), "k", "v"); err != nil {
		t.Fatal(err)
	}
	peers := []*node{a}
	for _, n := range others {
		n.start(t, records.Primary, peers...)
		healthy(t, n, records.Primary)
		peers = append(peers, n)
	}
	return &cluster{t, link, js, kv}, boot
}

func (c *cluster) scale(n int) {
	eventually(c.t, "scaled", func(ctx context.Context) (bool, error) {
		s, err := c.js.Stream(ctx, "KV_test")
		if err != nil {
			return false, err
		}
		cfg := s.CachedInfo().Config
		cfg.Replicas = n
		_, err = c.js.UpdateStream(ctx, cfg)
		return true, err
	})
}

func (c *cluster) replicas(want int, exclude ...string) {
	eventually(c.t, "replicas settled", func(ctx context.Context) (bool, error) {
		names, current, err := streamPeers(ctx, c.js)
		for _, x := range exclude {
			current = current && !slices.Contains(names, x)
		}
		return current && len(names) == want, err
	})
}

// A bootstrap server leaves a three-server cluster without losing data.
func TestRetireBootstrap(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for real election timeouts")
	}
	t.Parallel()
	a, b, d := newNode(t, "a"), newNode(t, "b"), newNode(t, "c")
	c, boot := newCluster(t, a, b, d)
	c.scale(3)
	c.replicas(3)
	if err := c.link.EvacuateStream(t.Context(), "KV_test", boot); err != nil {
		t.Fatal(err)
	}
	c.replicas(3, boot)
	eventually(t, "leadership off bootstrap", func(ctx context.Context) (bool, error) {
		m, err := a.Meta()
		if err != nil || m.Leader != boot {
			return m.Leader != "", err
		}
		return false, c.link.StepDown(ctx, "a-primary")
	})
	if err := a.Stop(records.Bootstrap, true); err != nil {
		t.Fatal(err)
	}
	eventually(t, "bootstrap peer removed", func(ctx context.Context) (bool, error) {
		if err := c.link.RemovePeer(ctx, boot); err != nil {
			return false, err
		}
		m, err := a.Meta()
		return m.Size == 3, err
	})
}

// The survivor of a permanent quorum loss takes over with its data intact.
func TestRescue(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for real election timeouts")
	}
	t.Parallel()
	a, b := newNode(t, "a"), newNode(t, "b")
	c, boot := newCluster(t, a, b)
	c.scale(3)
	c.replicas(3)
	a.Stop(records.Bootstrap, false)
	b.StopAll(false)
	eventually(t, "rescued", func(ctx context.Context) (bool, error) { return true, c.link.Rescue(ctx) })
	for _, lost := range []string{"b-primary", boot} {
		eventually(t, "remove "+lost, func(ctx context.Context) (bool, error) { return true, c.link.RemovePeer(ctx, lost) })
	}
	eventually(t, "stream writable", func(ctx context.Context) (bool, error) {
		_, err := c.kv.PutString(ctx, "k", "v2")
		return true, err
	})
	e, err := c.kv.Get(t.Context(), "k")
	if err != nil || string(e.Value()) != "v2" {
		t.Fatalf("value lost: %v", err)
	}
}
