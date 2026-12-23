package daemon

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"

	"nixmox/internal/records"
)

// Config is the daemon configuration. Keys match flags, the config file and
// NIXMOX_* environment variables.
type Config struct {
	Name              string              `mapstructure:"name"`
	StateDir          string              `mapstructure:"state-dir"`
	Listen            string              `mapstructure:"listen"`
	Environment       records.Environment `mapstructure:"environment"`
	Interfaces        []string            `mapstructure:"interfaces"`         // empty: every usable interface
	OverlayInterfaces []string            `mapstructure:"overlay-interfaces"` // patterns such as tailscale*
	Advertise         []string            `mapstructure:"advertise"`          // addresses that replace interface detection
	NATSHost          string              `mapstructure:"nats-host"`
	NATSPort          int                 `mapstructure:"nats-port"`
	RoutePort         int                 `mapstructure:"route-port"`
	BootstrapPort     int                 `mapstructure:"bootstrap-port"`
	BootstrapRoute    int                 `mapstructure:"bootstrap-route-port"`
	DiscoveryPort     int                 `mapstructure:"discovery-port"` // 0 disables discovery
	SSHHostKey        string              `mapstructure:"ssh-host-key"`
	GitPollInterval   time.Duration       `mapstructure:"git-poll-interval"`
	ClusterSeed       string              `mapstructure:"cluster-seed"` // http://host:port#token
	UIAssets          string              `mapstructure:"ui-assets"`
	LogLevel          string              `mapstructure:"log-level"`
}

func DefaultConfig() Config {
	return Config{
		StateDir:          "/var/lib/nixmox",
		Listen:            "0.0.0.0:8080",
		Environment:       records.Installed,
		OverlayInterfaces: []string{"tailscale*", "wg*", "zt*", "nebula*", "netbird*"},
		NATSHost:          "0.0.0.0",
		NATSPort:          4222,
		RoutePort:         6222,
		BootstrapPort:     4223,
		BootstrapRoute:    6223,
		DiscoveryPort:     47890,
		SSHHostKey:        "/etc/ssh/ssh_host_ed25519_key",
		GitPollInterval:   time.Minute,
		LogLevel:          "info",
	}
}

func (c Config) HTTPPort() int {
	_, port, _ := net.SplitHostPort(c.Listen)
	n, _ := strconv.Atoi(port)
	return n
}

func (c Config) Validate() error {
	if c.StateDir == "" {
		return errors.New("state-dir is required")
	}
	if c.HTTPPort() == 0 {
		return fmt.Errorf("listen %q must be host:port", c.Listen)
	}
	if c.Environment != records.Installed && c.Environment != records.Installer {
		return fmt.Errorf("environment %q must be installed or installer", c.Environment)
	}
	seen := map[int]bool{}
	for _, p := range []int{c.HTTPPort(), c.NATSPort, c.RoutePort, c.BootstrapPort, c.BootstrapRoute} {
		if p <= 0 || seen[p] {
			return errors.New("HTTP, NATS and bootstrap ports must be set and distinct")
		}
		seen[p] = true
	}
	return nil
}
