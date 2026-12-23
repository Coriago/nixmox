// Package catalog owns the versioned definitions of a cluster: tracked
// repositories, recipes and configurations. Recipes and configurations are
// immutable; every change stores the next version.
package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"nixmox/internal/daemon"
	"nixmox/internal/gitrepo"
	"nixmox/internal/recipe"
	"nixmox/internal/records"
	"nixmox/internal/store"
	"nixmox/internal/wire"
)

type Catalog struct {
	D   *daemon.Daemon
	Git *gitrepo.Store
}

// ErrInvalid marks problems the operator can fix by changing the request.
var ErrInvalid = errors.New("invalid request")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %w", ErrInvalid, fmt.Errorf(format, a...))
}

// stableID derives an id from what identifies a discovered definition, so every
// leader gives the same definition the same id.
func stableID(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:8])
}

// ---- versions ----

func key(ref records.VersionRef) string { return ref.ID + "." + strconv.Itoa(ref.Version) }

func version[T any](ctx context.Context, s *store.Store[T], ref records.VersionRef, number func(T) int) (T, error) {
	if ref.Version > 0 {
		e, err := s.Get(ctx, key(ref))
		return e.Value, err
	}
	all, err := versions(ctx, s, ref.ID, number)
	if err != nil {
		var none T
		return none, err
	}
	return all[0], nil
}

// versions lists all versions of one id, newest first.
func versions[T any](ctx context.Context, s *store.Store[T], id string, number func(T) int) ([]T, error) {
	entries, err := s.List(ctx, id+".*")
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("%s: %w", id, store.ErrNotFound)
	}
	out := store.Values(entries)
	sort.Slice(out, func(i, j int) bool { return number(out[i]) > number(out[j]) })
	return out, nil
}

func latest[T any](ctx context.Context, s *store.Store[T], ref func(T) records.VersionRef, name func(T) string) ([]T, error) {
	entries, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	newest := map[string]T{}
	for _, v := range store.Values(entries) {
		if old, ok := newest[ref(v).ID]; !ok || ref(old).Version < ref(v).Version {
			newest[ref(v).ID] = v
		}
	}
	out := make([]T, 0, len(newest))
	for _, v := range newest {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		if name(out[i]) != name(out[j]) {
			return name(out[i]) < name(out[j])
		}
		return ref(out[i]).ID < ref(out[j]).ID
	})
	return out, nil
}

func recipeVersion(r records.Recipe) int        { return r.Version }
func configVersion(c records.Configuration) int { return c.Version }

// Recipe returns a version, or the newest one when ref.Version is zero.
func (c *Catalog) Recipe(ctx context.Context, ref records.VersionRef) (records.Recipe, error) {
	return version(ctx, c.D.S().Recipes, ref, recipeVersion)
}

func (c *Catalog) Recipes(ctx context.Context) ([]records.Recipe, error) {
	return latest(ctx, c.D.S().Recipes, func(r records.Recipe) records.VersionRef { return r.VersionRef }, func(r records.Recipe) string { return r.Name })
}

func (c *Catalog) RecipeVersions(ctx context.Context, id string) ([]records.Recipe, error) {
	return versions(ctx, c.D.S().Recipes, id, recipeVersion)
}

// Configuration returns a version, or the newest one when ref.Version is zero.
func (c *Catalog) Configuration(ctx context.Context, ref records.VersionRef) (records.Configuration, error) {
	return version(ctx, c.D.S().Configurations, ref, configVersion)
}

func (c *Catalog) Configurations(ctx context.Context) ([]records.Configuration, error) {
	return latest(ctx, c.D.S().Configurations, func(r records.Configuration) records.VersionRef { return r.VersionRef }, func(r records.Configuration) string { return r.Name })
}

func (c *Catalog) ConfigurationVersions(ctx context.Context, id string) ([]records.Configuration, error) {
	return versions(ctx, c.D.S().Configurations, id, configVersion)
}

// ---- repositories ----

// AddRepo tracks a repository. Adding the same one twice returns the existing record.
func (c *Catalog) AddRepo(ctx context.Context, r records.Repo) (records.Repo, error) {
	if r.Ref == "" {
		r.Ref = "main"
	}
	r.RootDir = path.Clean(r.RootDir)
	if r.Name == "" {
		r.Name = strings.TrimSuffix(path.Base(strings.ReplaceAll(r.URL, ":", "/")), ".git")
	}
	if err := gitrepo.ValidateRepo(r); err != nil {
		return r, invalid("%w", err)
	}
	entries, err := c.D.S().Repos.List(ctx)
	if err != nil {
		return r, err
	}
	for _, e := range entries {
		if e.Value.URL != r.URL || e.Value.Ref != r.Ref || e.Value.RootDir != r.RootDir {
			continue
		}
		if e.Value.Dependency && !r.Dependency {
			u, err := c.D.S().Repos.Update(ctx, e.Key, func(v *records.Repo) error { v.Dependency, v.Name = false, r.Name; return nil })
			return u.Value, err
		}
		return e.Value, nil
	}
	r.ID, r.CreatedAt = stableID(r.URL, r.Ref, r.RootDir), time.Now().UTC()
	_, err = c.D.S().Repos.Create(ctx, r.ID, r)
	if errors.Is(err, store.ErrExists) {
		err = nil // another host added it at the same time
	}
	return r, err
}

// RemoveRepo stops tracking. Hosts still assigned to its configurations block it.
func (c *Catalog) RemoveRepo(ctx context.Context, id string) error {
	members, err := c.D.S().Members.List(ctx)
	if err != nil {
		return err
	}
	for _, m := range store.Values(members) {
		if m.Configuration == nil {
			continue
		}
		cfg, err := c.Configuration(ctx, *m.Configuration)
		if err == nil && cfg.TargetRepo.ID == id {
			return fmt.Errorf("host %s uses configuration %s from this repository: %w", m.Name, cfg.Name, store.ErrConflict)
		}
	}
	if err := c.D.S().Repos.Delete(ctx, id); err != nil {
		return err
	}
	return c.D.S().RepoStatus.Delete(ctx, id)
}

// Pin resolves a repository to exact content. An empty sha means the newest
// fetched commit.
func (c *Catalog) Pin(ctx context.Context, id, sha string) (records.RepoPin, error) {
	r, err := c.D.S().Repos.Get(ctx, id)
	if err != nil {
		return records.RepoPin{}, fmt.Errorf("repository %s: %w", id, err)
	}
	if sha == "" {
		st, err := c.D.S().RepoStatus.Get(ctx, id)
		if err != nil || st.Value.SHA == "" {
			return records.RepoPin{}, fmt.Errorf("repository %s has not been fetched yet: %w", r.Value.Name, store.ErrConflict)
		}
		sha = st.Value.SHA
	}
	if !gitrepo.ValidSHA(sha) {
		return records.RepoPin{}, invalid("%q is not a full commit id", sha)
	}
	return records.RepoPin{ID: id, Ref: r.Value.Ref, SHA: sha, RootDir: r.Value.RootDir}, nil
}

// Checkout makes a pinned commit readable on this host.
func (c *Catalog) Checkout(ctx context.Context, pin records.RepoPin) (records.Repo, error) {
	r, err := c.D.S().Repos.Get(ctx, pin.ID)
	if err != nil {
		return records.Repo{}, fmt.Errorf("repository %s is not tracked: %w", pin.ID, err)
	}
	return r.Value, c.Git.Ensure(ctx, r.Value, pin.SHA)
}

// ---- recipes ----

// EditRecipe stores a changed definition. A tracked recipe is never edited: the
// result is a new, detached recipe that records where it came from.
func (c *Catalog) EditRecipe(ctx context.Context, base *records.VersionRef, name string, d records.RecipeDefinition) (records.Recipe, error) {
	next := records.Recipe{Name: name, CreatedAt: time.Now().UTC()}
	next.VersionRef = records.VersionRef{ID: records.NewID(), Version: 1}
	if base != nil {
		old, err := c.Recipe(ctx, *base)
		if err != nil {
			return next, err
		}
		if next.Name == "" {
			next.Name = old.Name
		}
		if old.RecipeSource != nil {
			d = recipe.Detach(d, *old.RecipeSource)
			next.DerivedFrom = &old.VersionRef
		} else {
			newest, err := c.Recipe(ctx, records.VersionRef{ID: old.ID})
			if err != nil {
				return next, err
			}
			next.VersionRef = records.VersionRef{ID: old.ID, Version: newest.Version + 1}
			next.DerivedFrom = old.DerivedFrom
		}
	}
	if next.Name == "" {
		return next, invalid("a recipe needs a name")
	}
	var err error
	if next.SourceDefinition, err = recipe.Normalize(d); err != nil {
		return next, invalid("%w", err)
	}
	_, err = c.D.S().Recipes.Create(ctx, key(next.VersionRef), next)
	return next, err
}

// ---- configurations ----

type NewConfiguration = wire.NewConfiguration

func (c *Catalog) Create(ctx context.Context, n NewConfiguration) (records.Configuration, error) {
	out := records.Configuration{Name: n.Name, FlakeDir: n.FlakeDir, FlakeConfiguration: n.FlakeConfiguration, CreatedAt: time.Now().UTC()}
	out.VersionRef = records.VersionRef{ID: records.NewID(), Version: 1}
	if n.Name == "" {
		return out, invalid("a configuration needs a name")
	}
	var err error
	if out.TargetRepo, err = c.Pin(ctx, n.RepoID, n.SHA); err != nil {
		return out, err
	}
	if n.Recipe == nil {
		if n.FlakeConfiguration == "" {
			return out, invalid("flakeConfiguration or recipe is required")
		}
		out.CanRender = true
	} else {
		r, err := c.Recipe(ctx, *n.Recipe)
		if err != nil {
			return out, fmt.Errorf("recipe: %w", err)
		}
		out.Recipe, out.Collected = &r.VersionRef, &records.Collected{}
		in := input(r, out)
		if err := in.Submit(n.Fields); err != nil {
			return out, invalid("%w", err)
		}
		finish(&out, in)
	}
	_, err = c.D.S().Configurations.Create(ctx, key(out.VersionRef), out)
	return out, err
}

func input(r records.Recipe, cfg records.Configuration) *recipe.Input {
	in := &recipe.Input{Definition: r.SourceDefinition, RecipeSource: r.RecipeSource, TargetRepo: cfg.TargetRepo}
	if cfg.Collected != nil {
		in.Collected = *cfg.Collected
	}
	if in.Collected.Fields == nil {
		in.Collected.Fields = map[string]any{}
	}
	if in.Collected.Observations == nil {
		in.Collected.Observations = map[string]records.Observation{}
	}
	return in
}

// finish recomputes everything derived from the inputs.
func finish(cfg *records.Configuration, in *recipe.Input) {
	cfg.Collected, cfg.FlakeDir = &in.Collected, in.Definition.FlakeDir
	cfg.Pending = in.Pending()
	cfg.CanRender = len(cfg.Pending) == 0
	cfg.FlakeConfiguration, _ = in.FlakeConfiguration()
}

type Change = wire.ConfigurationChange

// Revise stores the next version of a configuration. An unchanged result keeps
// the current version.
func (c *Catalog) Revise(ctx context.Context, id string, ch Change) (records.Configuration, error) {
	return c.revise(ctx, id, ch, nil)
}

func (c *Catalog) revise(ctx context.Context, id string, ch Change, merge func(*recipe.Input)) (records.Configuration, error) {
	old, err := c.Configuration(ctx, records.VersionRef{ID: id})
	if err != nil {
		return old, err
	}
	if ch.BaseVersion != 0 && ch.BaseVersion != old.Version {
		return old, fmt.Errorf("version %d is not the newest version (%d): %w", ch.BaseVersion, old.Version, store.ErrConflict)
	}
	next := old
	next.Version, next.CreatedAt = old.Version+1, time.Now().UTC()
	if ch.SHA != "" {
		sha := ch.SHA
		if sha == "latest" {
			sha = ""
		}
		if next.TargetRepo, err = c.Pin(ctx, old.TargetRepo.ID, sha); err != nil {
			return old, err
		}
	}
	if old.Recipe == nil {
		if ch.Recipe != nil || len(ch.Fields) > 0 || len(ch.Refresh) > 0 {
			return old, invalid("%s exists in Git; only its target commit can change", old.Name)
		}
	} else {
		ref := *old.Recipe
		if ch.Recipe != nil {
			ref = *ch.Recipe
		}
		r, err := c.Recipe(ctx, ref)
		if err != nil {
			return old, fmt.Errorf("recipe: %w", err)
		}
		next.Recipe = &r.VersionRef
		in := input(r, clone(next))
		for _, n := range ch.Refresh {
			if _, ok := r.SourceDefinition.Observations[n]; !ok {
				return old, invalid("the recipe has no observation %q", n)
			}
			delete(in.Collected.Observations, n)
		}
		if merge != nil {
			merge(in)
		}
		in.Prune()
		if err := in.Submit(ch.Fields); err != nil {
			return old, invalid("%w", err)
		}
		finish(&next, in)
	}
	same := next
	same.Version, same.CreatedAt = old.Version, old.CreatedAt
	if reflect.DeepEqual(clone(same), clone(old)) {
		return old, nil
	}
	_, err = c.D.S().Configurations.Create(ctx, key(next.VersionRef), next)
	if errors.Is(err, store.ErrExists) {
		err = fmt.Errorf("configuration changed at the same time: %w", store.ErrConflict)
	}
	return next, err
}

// Missing lists the observations that can be collected for the newest version.
func (c *Catalog) missing(ctx context.Context, cfg records.Configuration) (map[string]recipe.Request, *recipe.Input, records.Recipe, error) {
	if cfg.Recipe == nil {
		return nil, nil, records.Recipe{}, nil
	}
	r, err := c.Recipe(ctx, *cfg.Recipe)
	if err != nil {
		return nil, nil, r, err
	}
	in := input(r, cfg)
	return in.Missing(), in, r, nil
}

// Incomplete reports whether observations can be collected now.
func (c *Catalog) Incomplete(ctx context.Context, cfg records.Configuration) (bool, error) {
	m, _, _, err := c.missing(ctx, cfg)
	return len(m) > 0, err
}

type Form = wire.ConfigurationForm

func (c *Catalog) Form(ctx context.Context, ref records.VersionRef) (Form, error) {
	all, err := c.ConfigurationVersions(ctx, ref.ID)
	if err != nil {
		return Form{}, err
	}
	f := Form{Fields: []records.FieldState{}}
	found := false
	for _, v := range all {
		f.Versions = append(f.Versions, v.Version)
		if v.Version == ref.Version || ref.Version == 0 && !found {
			f.Configuration, found = v, true
		}
	}
	if !found {
		return f, fmt.Errorf("version %d: %w", ref.Version, store.ErrNotFound)
	}
	_, in, _, err := c.missing(ctx, f.Configuration)
	if in != nil {
		f.Fields = in.Fields()
	}
	return f, err
}

// Source is flake content ready to build on this host.
type Source struct {
	Repo records.Repo
	SHA  string // the pinned commit, or the local commit with rendered files
	Dir  string // flake directory inside the repository
	URL  string
}

// Source prepares a configuration version for building. Rendering commits
// locally, on top of the pinned commit; nothing is pushed.
func (c *Catalog) Source(ctx context.Context, cfg records.Configuration) (Source, records.Rendered, error) {
	repo, err := c.Checkout(ctx, cfg.TargetRepo)
	if err != nil {
		return Source{}, records.Rendered{}, err
	}
	src := Source{Repo: repo, SHA: cfg.TargetRepo.SHA, Dir: path.Join(cfg.TargetRepo.RootDir, cfg.FlakeDir)}
	out := records.Rendered{FlakeDir: cfg.FlakeDir, FlakeConfiguration: cfg.FlakeConfiguration, CommitSHA: src.SHA, Files: []string{}, Contents: map[string]string{}}
	if cfg.Recipe != nil {
		r, err := c.Recipe(ctx, *cfg.Recipe)
		if err != nil {
			return src, out, err
		}
		files, err := input(r, cfg).Render(func(name string) (string, error) {
			return c.Git.ReadFile(repo.ID, cfg.TargetRepo.SHA, path.Join(cfg.TargetRepo.RootDir, name))
		})
		if err != nil {
			return src, out, invalid("%w", err)
		}
		rooted := map[string]string{}
		for n, content := range files {
			out.Files = append(out.Files, n)
			rooted[path.Join(cfg.TargetRepo.RootDir, n)] = content
		}
		slices.Sort(out.Files)
		out.Contents = files
		message := fmt.Sprintf("%s: render version %d", cfg.Name, cfg.Version)
		if src.SHA, err = c.Git.Commit(ctx, repo.ID, cfg.TargetRepo.SHA, rooted, message, cfg.CreatedAt); err != nil {
			return src, out, err
		}
		out.CommitSHA = src.SHA
	}
	src.URL = c.Git.FlakeURL(repo.ID, src.SHA, src.Dir)
	return src, out, nil
}

// SystemAttr is the flake attribute of a configuration's build output.
func SystemAttr(cfg records.Configuration, output string) string {
	return `nixosConfigurations."` + cfg.FlakeConfiguration + `".config.system.build.` + output
}
