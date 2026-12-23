package cluster

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"nixmox/internal/daemon"
	"nixmox/internal/loop"
	"nixmox/internal/netinfo"
	"nixmox/internal/records"
	"nixmox/internal/store"
	"nixmox/internal/sysexec"
)

func endpoints(d *daemon.Daemon) []records.Endpoint {
	return netinfo.Endpoints(d.Config, d.NATS.Running(records.Primary))
}

// NixSystem is the Nix name of this machine's platform.
func NixSystem() string {
	arch := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
	return arch + "-" + runtime.GOOS
}

// reporter keeps this host's observed record fresh. Its age doubles as the
// host's reachability for everyone else.
func reporter(ctx context.Context, d *daemon.Daemon) error {
	s := d.S()
	fill := func(h *records.Host) error {
		h.NodeID, h.Name, h.Environment = d.HostID, d.Local.Get().Name, d.Config.Environment
		h.System, h.BootID, h.SeenAt = NixSystem(), d.BootID, time.Now().UTC()
		h.Phase = records.PhaseOnline
		if d.Stopping() {
			h.Phase = records.PhaseStopping
		}
		h.Endpoints, h.Components = endpoints(d), d.ComponentHealth()
		h.Daemon = records.DaemonInfo{Version: daemon.Version, StartedAt: d.StartedAt}
		h.Daemon.AvailableVersion, h.Daemon.UpdateReady = availableUpdate(ctx, d)
		return nil
	}
	// Installers have a name of their own; a host that boots one keeps its name.
	named := d.Config.Environment == records.Installer
	return loop.Every(ctx, records.HostReportEvery, func(ctx context.Context) error {
		if !named {
			// The installed system decides the name, also after an installer joined first.
			_, err := s.Members.Update(ctx, d.HostID, func(m *records.Member) error {
				if m.Name == d.Local.Get().Name {
					return store.ErrSkip
				}
				m.Name = d.Local.Get().Name
				return nil
			})
			named = err == nil
		}
		_, err := s.Hosts.Update(ctx, d.HostID, fill)
		if errors.Is(err, store.ErrNotFound) {
			if _, merr := s.Members.Get(ctx, d.HostID); merr != nil {
				return nil // removed; do not recreate the record
			}
			var h records.Host
			_ = fill(&h)
			_, err = s.Hosts.Create(ctx, d.HostID, h)
		}
		if err != nil && ctx.Err() == nil {
			// Losing quorum is expected to interrupt reports, not to restart them.
			return nil
		}
		return nil
	})
}

var updateCache struct{ path, version string }

// availableUpdate compares the running binary with the one in the active system.
func availableUpdate(ctx context.Context, d *daemon.Daemon) (string, bool) {
	installed, err := filepath.EvalSymlinks("/run/current-system/sw/bin/nixmox")
	if err != nil {
		return "", false
	}
	self, err := os.Readlink("/proc/self/exe")
	if err != nil || self == installed || !strings.HasPrefix(self, "/nix/store/") {
		return "", false
	}
	if updateCache.path != installed {
		v, err := sysexec.Text(ctx, d.Exec, installed, "version")
		if err != nil {
			v = "unknown"
		}
		updateCache.path, updateCache.version = installed, v
	}
	return updateCache.version, true
}

// SetPhase records that this host is about to go away, or that it stayed.
func SetPhase(ctx context.Context, d *daemon.Daemon, stopping bool) {
	d.MarkStopping(stopping)
	if s := d.S(); s != nil {
		_, _ = s.Hosts.Update(ctx, d.HostID, func(h *records.Host) error {
			h.Phase = records.PhaseOnline
			if stopping {
				h.Phase = records.PhaseStopping
			}
			return nil
		})
	}
}
