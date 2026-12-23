package catalog

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"reflect"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"nixmox/internal/ctl"
	"nixmox/internal/daemon"
	"nixmox/internal/nix"
	"nixmox/internal/recipe"
	"nixmox/internal/records"
	"nixmox/internal/store"
)

const (
	recipeDir    = ".nixmox/recipes"
	installerDir = ".nixmox/installers"
)

// Components returns the leader's repository poller. Other hosts learn about new
// commits from the repo-status records it writes.
func (c *Catalog) Components() []daemon.Component {
	return []daemon.Component{{Name: "gitops", When: daemon.Leader, Run: func(ctx context.Context, d *daemon.Daemon) error {
		interval := d.Config.GitPollInterval
		if interval <= 0 {
			interval = time.Minute
		}
		return ctl.Run(ctx, "gitops", 15*time.Minute, c.poll, ctl.Watch(d.S().Repos, ">", ctl.RecordKey), ctl.Resync(interval))
	}}}
}

// poll fetches one repository and publishes what its newest commit defines.
func (c *Catalog) poll(ctx context.Context, id string) error {
	s := c.D.S()
	e, err := s.Repos.Get(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	old, err := s.RepoStatus.Get(ctx, id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	st := records.RepoStatus{ID: id, SHA: old.Value.SHA, FetchedAt: old.Value.FetchedAt, ForRevision: e.Revision}
	sha, err := c.Git.Fetch(ctx, e.Value)
	if err != nil {
		st.Error = err.Error()
		_, perr := s.RepoStatus.Put(ctx, id, st)
		return errors.Join(err, perr)
	}
	fresh := sha != old.Value.SHA || old.Value.Error != "" || old.Value.ForRevision != e.Revision
	st.SHA, st.FetchedAt = sha, time.Now().UTC()
	// The commit is usable before its definitions are read, which can take long.
	if _, err := s.RepoStatus.Put(ctx, id, st); err != nil || !fresh || e.Value.Dependency {
		return err
	}
	pin := records.RepoPin{ID: id, Ref: e.Value.Ref, SHA: sha, RootDir: e.Value.RootDir}
	problems := errors.Join(c.syncRecipes(ctx, pin), c.syncInstallers(ctx, pin), c.syncConfigurations(ctx, pin))
	if problems == nil {
		return nil
	}
	st.Error = problems.Error()
	if _, err := s.RepoStatus.Put(ctx, id, st); err != nil {
		return err
	}
	slog.Warn("repository has problems", "repo", e.Value.Name, "error", problems)
	return problems
}

// each calls fn with every YAML file of a directory below the tracked root.
func (c *Catalog) each(pin records.RepoPin, dir string, fn func(file, text string) error) error {
	names, err := c.Git.List(pin.ID, pin.SHA, path.Join(pin.RootDir, dir))
	if err != nil {
		return err
	}
	var errs []error
	for _, n := range names {
		if ext := path.Ext(n); ext != ".yaml" && ext != ".yml" {
			continue
		}
		file := path.Join(dir, n)
		text, err := c.Git.ReadFile(pin.ID, pin.SHA, path.Join(pin.RootDir, file))
		if err == nil {
			err = fn(file, text)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", file, err))
		}
	}
	return errors.Join(errs...)
}

func (c *Catalog) syncRecipes(ctx context.Context, pin records.RepoPin) error {
	return c.each(pin, recipeDir, func(file, text string) error {
		d, err := recipe.Parse(text)
		if err != nil {
			return err
		}
		pin.Path = file
		next := records.Recipe{Name: strings.TrimSuffix(path.Base(file), path.Ext(file)), RecipeSource: &pin, SourceDefinition: d, CreatedAt: time.Now().UTC()}
		next.VersionRef = records.VersionRef{ID: stableID(pin.ID, file), Version: 1}
		old, err := c.Recipe(ctx, records.VersionRef{ID: next.ID})
		if err == nil {
			if reflect.DeepEqual(old.SourceDefinition, d) && c.sameSources(pin, old, d) {
				return nil
			}
			next.Version = old.Version + 1
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		_, err = c.D.S().Recipes.Create(ctx, key(next.VersionRef), next)
		return err
	})
}

// sameSources compares the files a recipe reads from its own repository. A
// changed template is a changed recipe, even if the definition is the same.
func (c *Catalog) sameSources(pin records.RepoPin, old records.Recipe, d records.RecipeDefinition) bool {
	for _, f := range recipe.SourceFiles(d) {
		a, aerr := c.Git.ReadFile(pin.ID, pin.SHA, path.Join(pin.RootDir, f))
		b, berr := c.Git.ReadFile(pin.ID, old.RecipeSource.SHA, path.Join(old.RecipeSource.RootDir, f))
		if a != b || (aerr == nil) != (berr == nil) {
			return false
		}
	}
	return true
}

// syncInstallers registers installer definitions kept in the repository.
func (c *Catalog) syncInstallers(ctx context.Context, pin records.RepoPin) error {
	return c.each(pin, installerDir, func(file, text string) error {
		var in struct {
			Name         string `yaml:"name"`
			Requirements struct {
				Systems  []string `yaml:"systems"`
				Boards   []string `yaml:"boards"`
				Firmware string   `yaml:"firmware"`
			} `yaml:"requirements"`
			Build struct {
				FlakeDir    string `yaml:"flakeDir"`
				Installable string `yaml:"installable"`
				Image       string `yaml:"image"`
			} `yaml:"build"`
			Preference int `yaml:"preference"`
		}
		dec := yaml.NewDecoder(strings.NewReader(text))
		dec.KnownFields(true)
		if err := dec.Decode(&in); err != nil {
			return err
		}
		source := pin
		source.Path = file
		def := records.InstallerDef{
			ID: strings.TrimSuffix(path.Base(file), path.Ext(file)), Name: in.Name, Source: &source, Preference: in.Preference,
			Requirements: records.InstallerRequirements{Systems: in.Requirements.Systems, Boards: in.Requirements.Boards, Firmware: in.Requirements.Firmware},
			Build:        records.InstallerBuild{TargetRepo: pin, FlakeDir: in.Build.FlakeDir, Installable: in.Build.Installable, Image: in.Build.Image},
		}
		if err := ValidateInstaller(def); err != nil {
			return err
		}
		old, err := c.D.S().Installers.Get(ctx, def.ID)
		if err == nil && (old.Value.Source == nil || old.Value.Source.ID != pin.ID) {
			return fmt.Errorf("installer %s is already defined elsewhere", def.ID)
		}
		_, err = c.D.S().Installers.Put(ctx, def.ID, def)
		return err
	})
}

// ValidateInstaller checks a definition from an operator or a repository.
func ValidateInstaller(d records.InstallerDef) error {
	if d.ID == "" || strings.ContainsAny(d.ID, ". *>/\\\t") {
		return invalid("installer id %q must be a simple name", d.ID)
	}
	if len(d.Requirements.Systems) == 0 || d.Build.Installable == "" {
		return invalid("installer %s needs requirements.systems and build.installable", d.ID)
	}
	if !slices.Contains([]string{"", "efi", "bios", "uboot"}, d.Requirements.Firmware) {
		return invalid("installer firmware %q must be efi, bios or uboot", d.Requirements.Firmware)
	}
	return nil
}

// syncConfigurations registers the NixOS configurations of the flake. Known ones
// keep their version: following a newer commit is always an explicit choice.
func (c *Catalog) syncConfigurations(ctx context.Context, pin records.RepoPin) error {
	if _, err := c.Git.ReadFile(pin.ID, pin.SHA, path.Join(pin.RootDir, "flake.nix")); err != nil {
		return nil // not a flake, for example a recipe collection
	}
	var names []string
	err := nix.Client{Exec: c.D.Exec}.Eval(ctx, c.Git.FlakeURL(pin.ID, pin.SHA, pin.RootDir), "nixosConfigurations", "builtins.attrNames", &names)
	if err != nil {
		if strings.Contains(err.Error(), "does not provide attribute") {
			return nil
		}
		return fmt.Errorf("list configurations: %w", err)
	}
	known, err := c.Configurations(ctx)
	if err != nil {
		return err
	}
	for _, n := range names {
		// A published recipe configuration is already registered under its own id.
		if slices.ContainsFunc(known, func(k records.Configuration) bool {
			return k.TargetRepo.ID == pin.ID && k.FlakeConfiguration == n && path.Clean(k.FlakeDir) == "."
		}) {
			continue
		}
		cfg := records.Configuration{Name: n, TargetRepo: pin, FlakeDir: ".", FlakeConfiguration: n, CanRender: true, CreatedAt: time.Now().UTC()}
		cfg.VersionRef = records.VersionRef{ID: stableID(pin.ID, ".", n), Version: 1}
		if _, err := c.D.S().Configurations.Create(ctx, key(cfg.VersionRef), cfg); err != nil && !errors.Is(err, store.ErrExists) {
			return err
		}
	}
	return nil
}
