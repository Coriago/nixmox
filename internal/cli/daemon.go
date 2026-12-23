package cli

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"nixmox/internal/app"
	"nixmox/internal/daemon"
	"nixmox/internal/features/telemetry"
	"nixmox/internal/otelsetup"
	"nixmox/internal/tasks"
	"nixmox/internal/ui/web"
)

func (c *cli) daemon() *cobra.Command {
	def := daemon.DefaultConfig()
	cmd := command("daemon", "Run the host daemon", cobra.NoArgs, func(ctx context.Context, _ []string) error {
		cfg := def
		if err := c.v.Unmarshal(&cfg); err != nil {
			return err
		}
		if cfg.Name == "" {
			cfg.Name, _ = os.Hostname()
		}
		if cfg.UIAssets == "" {
			if self, err := os.Executable(); err == nil {
				cfg.UIAssets = filepath.Join(filepath.Dir(self), "..", "share", "nixmox-ui")
			}
		}
		d, err := app.New(cfg, web.Routes(cfg.UIAssets))
		if err != nil {
			return err
		}
		stop, err := otelsetup.Start(ctx, c.err, cfg.LogLevel, d.HostID, daemon.Version, telemetry.Register, tasks.NewHostHandler(d))
		if err != nil {
			return err
		}
		defer func() {
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = stop(sctx)
		}()
		slog.Info("daemon started", "node", d.HostID, "name", cfg.Name, "listen", cfg.Listen, "version", daemon.Version)
		return d.Run(ctx)
	})
	f := cmd.Flags()
	f.String("name", def.Name, "node name (default: hostname)")
	f.String("state-dir", def.StateDir, "private persistent state")
	f.String("listen", def.Listen, "HTTP listen address")
	f.String("environment", string(def.Environment), "installed or installer")
	f.StringSlice("interfaces", def.Interfaces, "network interfaces to publish, as patterns (default: all)")
	f.StringSlice("overlay-interfaces", def.OverlayInterfaces, "interfaces that belong to an overlay network, as patterns")
	f.StringSlice("advertise", def.Advertise, "addresses to publish instead of detected ones")
	f.String("nats-host", def.NATSHost, "listen address of the NATS servers")
	f.Int("nats-port", def.NATSPort, "NATS client port")
	f.Int("route-port", def.RoutePort, "NATS route port")
	f.Int("bootstrap-port", def.BootstrapPort, "bootstrap NATS client port")
	f.Int("bootstrap-route-port", def.BootstrapRoute, "bootstrap NATS route port")
	f.Int("discovery-port", def.DiscoveryPort, "UDP port of LAN discovery; 0 disables it")
	f.String("ssh-host-key", def.SSHHostKey, "SSH host key that identifies this host")
	f.Duration("git-poll-interval", def.GitPollInterval, "how often tracked repositories are fetched")
	f.String("cluster-seed", def.ClusterSeed, "join a cluster on first start: http://host:port#token")
	f.String("ui-assets", def.UIAssets, "directory with the browser interface (default: next to the program)")
	f.String("log-level", def.LogLevel, "debug, info, warn or error")
	return cmd
}

func (c *cli) version() *cobra.Command {
	return command("version", "Print the version", cobra.NoArgs, func(context.Context, []string) error {
		_, err := fmt.Fprintln(c.out, daemon.Version)
		return err
	})
}

func (c *cli) health() *cobra.Command {
	return command("health", "Show the state of the daemon and its cluster connection", cobra.NoArgs, func(ctx context.Context, _ []string) error {
		h, err := c.client().Health(ctx)
		if err != nil {
			return err
		}
		return c.emit(h, func(w io.Writer) {
			fmt.Fprintf(w, "node\t%s (%s)\nstatus\t%s\nmembership\t%s\nenvironment\t%s\nversion\t%s\n", h.Name, h.NodeID, h.Status, h.Membership, h.Environment, h.Version)
			for _, n := range sortedKeys(h.Checks) {
				fmt.Fprintf(w, "%s\t%s %s\n", n, h.Checks[n].Status, h.Checks[n].Error)
			}
			for _, n := range sortedKeys(h.Components) {
				if x := h.Components[n]; x.State != "running" {
					fmt.Fprintf(w, "component %s\t%s %s\n", n, x.State, x.LastError)
				}
			}
		})
	})
}
