// Package discovery lets nodes and clusters find each other with LAN
// broadcasts. It is a convenience; enrollment also works by address.
package discovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"nixmox/internal/daemon"
	"nixmox/internal/loop"
	"nixmox/internal/netinfo"
	"nixmox/internal/records"
	"nixmox/internal/safe"
	"nixmox/internal/store"
)

const (
	every  = 5 * time.Second
	expiry = time.Minute
)

// memory holds observations while unjoined. Joined hosts share them in NATS.
var memory = struct {
	sync.Mutex
	m map[*daemon.Daemon]map[string]records.Discovery
}{m: map[*daemon.Daemon]map[string]records.Discovery{}}

type sink func(ctx context.Context, d *daemon.Daemon, o records.Discovery) error

func Components() []daemon.Component {
	return []daemon.Component{
		{Name: "discovery/unjoined", When: daemon.Unjoined, Run: run(false, toMemory)},
		{Name: "discovery/joined", When: daemon.Joined, Run: run(true, toNATS)},
	}
}

func toMemory(_ context.Context, d *daemon.Daemon, o records.Discovery) error {
	memory.Lock()
	defer memory.Unlock()
	if memory.m[d] == nil {
		memory.m[d] = map[string]records.Discovery{}
	}
	if len(memory.m[d]) < 1024 {
		memory.m[d][o.ID] = o
	}
	return nil
}

func toNATS(ctx context.Context, d *daemon.Daemon, o records.Discovery) error {
	_, err := d.S().Discovery.Put(ctx, d.HostID+"."+o.ID, o)
	return err
}

// List returns current observations: clusters for an unjoined node, unjoined
// nodes for a cluster.
func List(ctx context.Context, d *daemon.Daemon) ([]records.Discovery, error) {
	out := []records.Discovery{}
	if d.State().InCluster {
		// A disconnected member must not fall back to local observations.
		s, err := d.Stores()
		if err != nil {
			return nil, err
		}
		entries, err := s.Discovery.List(ctx)
		if err != nil {
			return nil, err
		}
		out = store.Values(entries)
	} else {
		memory.Lock()
		for id, o := range memory.m[d] {
			if time.Since(o.LastSeenAt) > expiry {
				delete(memory.m[d], id)
				continue
			}
			out = append(out, o)
		}
		memory.Unlock()
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Find returns one observation by id.
func Find(ctx context.Context, d *daemon.Daemon, id string) (records.Discovery, error) {
	all, err := List(ctx, d)
	if err != nil {
		return records.Discovery{}, err
	}
	for _, o := range all {
		if o.ID == id {
			return o, nil
		}
	}
	return records.Discovery{}, store.ErrNotFound
}

func run(joined bool, deliver sink) func(context.Context, *daemon.Daemon) error {
	return func(ctx context.Context, d *daemon.Daemon) error {
		if d.Config.DiscoveryPort == 0 {
			<-ctx.Done()
			return nil
		}
		conn, err := listen(ctx, d.Config.DiscoveryPort)
		if err != nil {
			return err
		}
		defer conn.Close()
		defer context.AfterFunc(ctx, func() { conn.Close() })()
		g, ctx := safe.WithContext(ctx)
		g.Go(func() error {
			return loop.Every(ctx, every, func(context.Context) error {
				raw, err := json.Marshal(advertisement(d))
				if err != nil {
					return err
				}
				for _, ip := range netinfo.Broadcasts(d.Config) {
					_, _ = conn.WriteTo(raw, &net.UDPAddr{IP: ip, Port: d.Config.DiscoveryPort})
				}
				return nil
			})
		})
		g.Go(func() error { return receive(ctx, d, conn, joined, deliver) })
		return g.Wait()
	}
}

func advertisement(d *daemon.Daemon) records.Advertisement {
	s := d.Local.Get()
	a := records.Advertisement{NodeID: d.HostID, Name: s.Name}
	if s.Cluster != nil {
		a.ClusterID, a.Name = s.Cluster.ID, s.Cluster.Name
	}
	for _, e := range netinfo.Endpoints(d.Config, false) {
		if e.Network == "lan" { // enrollment uses the LAN
			a.Endpoints = append(a.Endpoints, e.HTTP)
		}
	}
	return a
}

func receive(ctx context.Context, d *daemon.Daemon, conn net.PacketConn, joined bool, deliver sink) error {
	buf := make([]byte, 8192)
	last := map[string]time.Time{}
	for {
		n, _, err := conn.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		var a records.Advertisement
		if json.Unmarshal(buf[:n], &a) != nil || !valid(a) || a.NodeID == d.HostID {
			continue
		}
		if joined == (a.ClusterID != "") {
			continue // clusters look for unjoined nodes and the reverse
		}
		sum := sha256.Sum256([]byte(a.NodeID + a.ClusterID))
		id := hex.EncodeToString(sum[:8])
		if time.Since(last[id]) < expiry/4 {
			continue
		}
		o := records.Discovery{ID: id, ObservedByHostID: d.HostID, LastSeenAt: time.Now().UTC(), Advertisement: a}
		if err := deliver(ctx, d, o); err == nil {
			if len(last) > 1024 {
				clear(last)
			}
			last[id] = time.Now()
		}
	}
}

func valid(a records.Advertisement) bool {
	if a.NodeID == "" || len(a.NodeID) > 64 || strings.ContainsAny(a.NodeID, ".*> ") || len(a.Name) > 128 || len(a.Endpoints) == 0 || len(a.Endpoints) > 16 {
		return false
	}
	for _, e := range a.Endpoints {
		if !strings.HasPrefix(e, "http://") {
			return false
		}
	}
	return true
}

// listen shares the port, so several daemons on one machine can all receive.
func listen(ctx context.Context, port int) (net.PacketConn, error) {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		err := c.Control(func(fd uintptr) {
			serr = errors.Join(
				unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEADDR, 1),
				unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_BROADCAST, 1),
			)
		})
		return errors.Join(err, serr)
	}}
	return lc.ListenPacket(ctx, "udp4", ":"+strconv.Itoa(port))
}
