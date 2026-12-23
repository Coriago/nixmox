package store

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"nixmox/internal/records"
	"nixmox/internal/testport"
)

// startCluster runs three servers in this process and connects to each.
func startCluster(t *testing.T) []*Stores {
	t.Helper()
	var ports []int
	var routes []*url.URL
	for range 3 {
		p := testport.Get()
		ports = append(ports, p)
		routes = append(routes, &url.URL{Scheme: "nats", Host: fmt.Sprintf("127.0.0.1:%d", p)})
	}
	var out []*Stores
	for i := range 3 {
		s, err := server.NewServer(&server.Options{ServerName: fmt.Sprint("s", i), Host: "127.0.0.1", Port: testport.Get(), JetStream: true,
			StoreDir: t.TempDir(), NoSigs: true, NoLog: true, Cluster: server.ClusterOpts{Name: "c", Host: "127.0.0.1", Port: ports[i]}, Routes: routes})
		if err != nil {
			t.Fatal(err)
		}
		s.Start()
		t.Cleanup(func() { s.Shutdown(); s.WaitForShutdown() })
		if !s.ReadyForConnections(10 * time.Second) {
			t.Fatal("server did not start")
		}
		nc, err := nats.Connect(s.ClientURL())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(nc.Close)
		st, err := New(nc)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, st)
	}
	// Requests get no answer until the servers have elected a leader.
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		err := out[0].Create(ctx, 3)
		cancel()
		if err == nil {
			return out
		}
		if time.Now().After(end) {
			t.Fatal(err)
		}
	}
}

// A record can be read right after it was written, through any server. Clients
// create something and use it in the next request.
func TestReadYourWrites(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a cluster of three servers")
	}
	s := startCluster(t)
	ctx := t.Context()
	if stream, err := s[0].JS.Stream(ctx, "KV_repos"); err != nil || stream.CachedInfo().Config.AllowDirect {
		t.Fatalf("records can be read from a replica that lags (%v)", err)
	}
	// Replicas fall behind while others write a lot to the same bucket.
	load, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() { stop(); wg.Wait() }()
	for i := range 24 {
		wg.Go(func() {
			big := records.Repo{Name: strings.Repeat("x", 100_000)}
			for load.Err() == nil {
				_, _ = s[i%3].Repos.Put(load, fmt.Sprint("load", i), big)
			}
		})
	}
	missed := map[string]int{}
	const n = 400
	for i := range n {
		w, r := s[i%3], s[(i+1)%3]
		id := fmt.Sprintf("r%d", i)
		if _, err := w.Repos.Create(ctx, id, records.Repo{ID: id}); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Repos.Get(ctx, id); err != nil {
			missed["get"]++
		}
		list, err := r.Repos.List(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) == 0 {
			missed["list"]++
		}
	}
	if err := s[0].Repos.Delete(ctx, "r0"); err != nil {
		t.Fatal(err)
	}
	if list, err := s[1].Repos.List(ctx, "r0", "r1"); err != nil || len(list) != 1 {
		t.Errorf("listing after a deletion: %v, %v", list, err)
	}
	if len(missed) > 0 {
		t.Errorf("of %d reads right after a write, these missed it: %v", n, missed)
	}
}
