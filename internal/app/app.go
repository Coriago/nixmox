// Package app assembles the daemon from its features.
package app

import (
	"path/filepath"

	"github.com/gin-gonic/gin"

	"nixmox/internal/api"
	"nixmox/internal/daemon"
	"nixmox/internal/features/builds"
	"nixmox/internal/features/cache"
	"nixmox/internal/features/catalog"
	"nixmox/internal/features/cleanup"
	"nixmox/internal/features/cluster"
	"nixmox/internal/features/deploy"
	"nixmox/internal/features/discovery"
	"nixmox/internal/features/enrollment"
	"nixmox/internal/features/installer"
	"nixmox/internal/features/membership"
	"nixmox/internal/features/power"
	"nixmox/internal/features/telemetry"
	"nixmox/internal/gitrepo"
	"nixmox/internal/tasks"
)

// New returns a daemon ready to run, and its task registry.
func New(cfg daemon.Config, routes ...func(*gin.Engine)) (*daemon.Daemon, error) {
	d, err := daemon.New(cfg)
	if err != nil {
		return nil, err
	}
	registry := tasks.NewRegistry()
	definitions := &catalog.Catalog{D: d, Git: gitrepo.New(filepath.Join(cfg.StateDir, "repos"), d.Exec)}
	d.Add(api.New(d, registry, definitions, append(routes, cache.New(d).Routes)...).Component())
	d.Add(cluster.Components()...)
	d.Add(registry.Components()...)
	d.Add(discovery.Components()...)
	d.Add(enrollment.Components()...)
	d.Add(telemetry.Components()...)
	d.Add(cleanup.Components()...)
	d.Add(definitions.Components()...)
	d.Add(power.Components(registry)...)
	registry.Register(membership.Handlers()...)
	registry.Register(definitions.Handlers()...)
	registry.Register(builds.Builder{Catalog: definitions}.Handlers()...)
	registry.Register(deploy.Deployer{Catalog: definitions}.Handlers()...)
	registry.Register(installer.Installer{Catalog: definitions}.Handlers()...)
	registry.Register(power.Handlers()...)
	return d, nil
}
