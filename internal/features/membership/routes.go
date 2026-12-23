package membership

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"nixmox/internal/loop"
	"nixmox/internal/natsrv"
	"nixmox/internal/store"
	"nixmox/internal/tasks"
)

type natsPeer = natsrv.MetaPeer

// verifyRoutes runs on the host being promoted: it must reach every
// member-stable host directly, over any network.
func verifyRoutes(ctx context.Context, r *tasks.Run) (any, error) {
	d := r.D()
	members, err := d.S().Members.List(ctx)
	if err != nil {
		return nil, err
	}
	reached := map[string]string{}
	for _, m := range store.Values(members) {
		if !m.IsStable() || m.NodeID == d.HostID {
			continue
		}
		h, err := d.S().Hosts.Get(ctx, m.NodeID)
		if err != nil {
			return nil, err
		}
		var tried []string
		for _, e := range h.Value.Endpoints {
			u, err := url.Parse(e.NATSRoute)
			if err != nil || u.Host == "" {
				continue
			}
			conn, err := net.DialTimeout("tcp", u.Host, 3*time.Second)
			if err == nil {
				conn.Close()
				reached[m.NodeID] = e.NATSRoute
				r.Log.Info("route verified", "host", m.Name, "route", e.NATSRoute, "network", e.Network)
				break
			}
			tried = append(tried, err.Error())
		}
		if reached[m.NodeID] == "" {
			return nil, fmt.Errorf("no direct route to member-stable host %s: %s", m.Name, strings.Join(tried, "; "))
		}
	}
	return map[string]any{"routes": reached}, nil
}

// Recover is quorum disaster recovery on a surviving member-stable host. It
// removes the named lost servers from the metadata group; the caller then force
// removes the lost hosts through ordinary tasks.
func Recover(ctx context.Context, link *natsrv.Link, m *natsrv.Manager, lost []string) ([]string, error) {
	meta, err := m.Meta()
	if err != nil {
		return nil, errors.New("recovery must run on a surviving member-stable host")
	}
	// A host that just lost power counts as online until its connection times out,
	// and a leader that lost its peers takes a moment to step down.
	var removed []string
	online := ""
	wait, stop := context.WithTimeout(ctx, 40*time.Second)
	defer stop()
	err = loop.Until(wait, time.Second, func(context.Context) (bool, error) {
		if meta, err = m.Meta(); err != nil {
			return false, err
		}
		removed, online = nil, ""
		for _, p := range meta.Peers {
			for _, name := range lost {
				if natsrv.PeerID(name) == p.ID {
					removed = append(removed, name)
					if !p.Offline {
						online = name
					}
				}
			}
		}
		return online == "" && meta.Leader == "", nil
	})
	if meta.Leader != "" {
		return nil, errors.New("the cluster still has a metadata leader; use force removal instead")
	}
	if online != "" {
		return nil, fmt.Errorf("server %s is still online", online)
	}
	if err != nil {
		return nil, err
	}
	if len(removed) == 0 {
		return nil, errors.New("none of the given hosts has a server in the metadata group")
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	// The rescue lasts a limited time, so removal follows immediately.
	if err := loop.Until(ctx, time.Second, func(ctx context.Context) (bool, error) { return true, link.Rescue(ctx) }); err != nil {
		return nil, fmt.Errorf("lower metadata quorum: %w", err)
	}
	for _, name := range removed {
		if err := loop.Until(ctx, time.Second, func(ctx context.Context) (bool, error) { return true, link.RemovePeer(ctx, name) }); err != nil {
			return nil, err
		}
	}
	return removed, nil
}
