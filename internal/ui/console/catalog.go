package console

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"nixmox/internal/records"
	"nixmox/internal/ui/components/code"
	"nixmox/internal/ui/components/facts"
	"nixmox/internal/ui/components/form"
	"nixmox/internal/ui/components/list"
	"nixmox/internal/ui/components/notice"
	"nixmox/internal/ui/components/theme"
	"nixmox/internal/wire"
)

func configurationRoute(ref *records.VersionRef) string {
	if ref == nil {
		return ""
	}
	return fmt.Sprintf("configurations/%s/%d", ref.ID, ref.Version)
}

func (a *Console) recipeName(ref *records.VersionRef) string {
	if ref == nil {
		return "from Git"
	}
	for _, r := range a.d.recipes {
		if r.ID == ref.ID {
			return fmt.Sprintf("recipe %s version %d", r.Name, ref.Version)
		}
	}
	return "recipe " + ref.ID
}

func (a *Console) repoName(id string) string {
	for _, r := range a.d.repos {
		if r.ID == id {
			return r.Name
		}
	}
	return id
}

func (a *Console) users(id string) (names string) {
	for _, h := range a.d.hosts {
		if h.Configuration != nil && h.Configuration.ID == id {
			if names != "" {
				names += ", "
			}
			names += h.Name
		}
	}
	return
}

func (a *Console) configurationsPage(v *View) {
	v.Title = "Configurations"
	out := list.List{Empty: "Add a repository under Sources, or create a configuration.", Buttons: buttons(primary(link("New configuration", "configurations/new")))}
	for _, c := range a.d.configurations {
		it := list.Item{Title: c.Name, To: "configurations/" + c.ID, Detail: a.recipeName(c.Recipe) + " · " + a.repoName(c.TargetRepo.ID) + " " + short(c.TargetRepo.SHA),
			Badges: []theme.Badge{{Text: fmt.Sprintf("version %d", c.Version), Tone: theme.Muted}}}
		if !c.CanRender {
			it.Badges = append(it.Badges, theme.Badge{Text: "incomplete", Tone: theme.Warning})
		}
		if u := a.users(c.ID); u != "" {
			it.Detail += " · used by " + u
		}
		out.Items = append(out.Items, it)
	}
	v.add(out)
}

func (a *Console) newConfigurationPage(v *View) {
	v.Parent, v.Title = parent("Configurations", "configurations"), "New configuration"
	recipes := []records.FieldOption{option("", "None, it exists in the repository")}
	for _, r := range a.d.recipes {
		recipes = append(recipes, option(r.ID, fmt.Sprintf("%s version %d", r.Name, r.Version)))
	}
	var repos []records.FieldOption
	repo := ""
	for _, r := range a.d.repos {
		repos = append(repos, option(r.ID, r.Name))
		if repo == "" && !r.Dependency {
			repo = r.ID
		}
	}
	if len(repos) == 0 {
		v.add(notice.Notice{Title: "Add a repository first", Buttons: buttons(link("Sources", "sources"))})
		return
	}
	f := a.form("new-configuration", "").
		text("name", "Name", "", "").
		choose("repo", "Repository", repo, repos, "Generated files are added to its newest commit.").
		choose("recipe", "Recipe", "", recipes, "")
	if f.value("recipe") == "" {
		f.text("flake", "Name in nixosConfigurations", "", "")
	}
	f.submit("Create", func(ctx context.Context, x values) (string, error) {
		in := wire.NewConfiguration{Name: x.text("name"), RepoID: x.text("repo")}
		if id := x.text("recipe"); id != "" {
			in.Recipe = &records.VersionRef{ID: id}
			a.mu.Lock()
			for _, r := range a.d.recipes {
				if r.ID == id {
					in.Recipe.Version = r.Version
				}
			}
			a.mu.Unlock()
		} else {
			in.FlakeConfiguration = x.text("flake")
		}
		out, err := a.c.CreateConfiguration(ctx, in)
		return "configurations/" + out.Configuration.ID, err
	})
	v.add(f.Form)
}

func (a *Console) configurationPage(v *View, id string, pinned bool) {
	v.Parent = parent("Configurations", "configurations")
	f := a.live.form
	if f == nil {
		v.Title = "Configuration"
		if a.live.err != nil {
			v.add(notice.Notice{Tone: theme.Danger, Title: "Not available", Text: explain(a.live.err)})
		}
		return
	}
	newest := f.Version
	for _, n := range f.Versions {
		newest = max(newest, n)
	}
	v.Title = f.Name
	v.Badges = []theme.Badge{{Text: fmt.Sprintf("version %d", f.Version), Tone: theme.Muted}}
	if f.CanRender {
		v.Badges = append(v.Badges, theme.Badge{Text: "complete", Tone: theme.Success})
	} else {
		v.Badges = append(v.Badges, theme.Badge{Text: "incomplete", Tone: theme.Warning})
	}
	if pinned && f.Version < newest {
		v.add(notice.Notice{Title: "This is an older version", Text: "Versions never change. It can still be deployed.", Buttons: buttons(link("Newest version", "configurations/"+id))})
	}
	about := facts.Facts{Title: "Source"}
	about.Add("repository", a.repoName(f.TargetRepo.ID))
	about.Add("commit", short(f.TargetRepo.SHA))
	about.Add("recipe", a.recipeName(f.Recipe))
	about.Add("flake", f.FlakeConfiguration)
	about.Add("used by", a.users(id))
	v.add(about)

	change := func(ctx context.Context, ch wire.ConfigurationChange) (string, error) {
		ch.BaseVersion = newest
		out, err := a.c.ReviseConfiguration(ctx, id, ch)
		if err == nil {
			a.update(func() { a.live.form = nil })
			a.loadForm(ctx, out.Configuration.ID)
			return "configurations/" + id, nil
		}
		return "", err
	}
	editable := f.Version == newest
	if f.Recipe != nil && len(f.Fields) > 0 {
		inputs := a.form(fmt.Sprintf("configuration:%s:%d", id, f.Version), "Inputs")
		missing := slices.ContainsFunc(f.Fields, func(x records.FieldState) bool { return x.Problem != "" && !x.Loading })
		for _, x := range f.Fields {
			kind := form.Kind(x.Type)
			value := x.Value
			if value == nil && kind == form.Text {
				value = ""
			}
			field := form.Field{Name: x.Name, Label: x.Name, Kind: kind, Value: value, Options: x.Options, Loading: x.Loading, Problem: x.Problem}
			if x.Loading {
				field.Problem = ""
				if missing {
					field.Loading, field.Help = false, "The options are collected after the other inputs are saved."
				}
			}
			inputs.add(field)
		}
		if editable {
			known := inputs.ID
			inputs.submit("Save as new version", func(ctx context.Context, x values) (string, error) {
				a.mu.Lock()
				fields := map[string]any{}
				for name := range a.drafts[known] {
					fields[name] = x[name]
				}
				a.mu.Unlock()
				if len(fields) == 0 {
					return "", fmt.Errorf("nothing was changed")
				}
				return change(ctx, wire.ConfigurationChange{Fields: fields})
			})
		}
		v.add(inputs.Form)
	}
	if f.Collected != nil && len(f.Collected.Observations) > 0 {
		seen := list.List{Title: "Collected"}
		for _, name := range sorted(f.Collected.Observations) {
			o := f.Collected.Observations[name]
			it := list.Item{Title: name, Detail: ago(o.CollectedAt)}
			if o.Host != "" {
				it.Detail += " from " + a.hostName(o.Host)
			}
			if o.Repo != nil {
				it.Detail += " from " + a.repoName(o.Repo.ID) + " " + short(o.Repo.SHA)
			}
			if editable {
				it.Buttons = buttons(a.action(name, "Collect again", func(ctx context.Context) (string, error) {
					return change(ctx, wire.ConfigurationChange{Refresh: []string{name}})
				}))
			}
			seen.Items = append(seen.Items, it)
		}
		v.add(seen)
	}
	waiting := list.List{Title: "Still missing"}
	for _, name := range sorted(f.Pending) {
		waiting.Items = append(waiting.Items, list.Item{Title: name, Detail: f.Pending[name]})
	}
	if len(waiting.Items) > 0 {
		v.add(waiting)
	}

	if f.CanRender {
		pin := &records.VersionRef{ID: id, Version: f.Version}
		target := a.d.health.NodeID
		for _, h := range a.d.hosts {
			if h.Configuration != nil && h.Configuration.ID == id {
				target = h.NodeID
			}
		}
		v.add(a.form("deploy:"+id, "Deploy this version").
			choose("host", "Host", target, a.hostOptions(""), "").
			choose("build", "Build on", "", a.hostOptions("The host itself"), "").
			check("approve", "Approve automatically", "Activate without showing the changes first.").
			submit("Deploy", func(ctx context.Context, x values) (string, error) {
				return start(func(ctx context.Context) (records.Task, error) {
					return a.c.HostAction(ctx, x.text("host"), "deploy", wire.DeployRequest{Configuration: pin, BuildHostID: x.text("build"), AutoApprove: x.yes("approve")})
				})(ctx)
			}).Form)
	}
	more := list.List{Title: "More"}
	if editable {
		more.Buttons = append(more.Buttons, a.action("target", "Use newest commit", func(ctx context.Context) (string, error) {
			return change(ctx, wire.ConfigurationChange{SHA: "latest"})
		}))
		if f.Recipe != nil {
			for _, r := range a.d.recipes {
				if r.ID == f.Recipe.ID && r.Version > f.Recipe.Version {
					ref := r.VersionRef
					more.Buttons = append(more.Buttons, primary(a.action("upgrade", fmt.Sprintf("Use recipe version %d", r.Version), func(ctx context.Context) (string, error) {
						return change(ctx, wire.ConfigurationChange{Recipe: &ref})
					})))
				}
			}
		}
	}
	if f.CanRender && f.Recipe != nil {
		more.Buttons = append(more.Buttons, link("Show generated files", fmt.Sprintf("configurations/%s/%d/files", id, f.Version)))
	}
	if len(more.Buttons) > 0 {
		v.add(more)
	}
	if len(f.Versions) > 1 {
		all := list.List{Title: "Versions"}
		for _, n := range latest(f.Versions) {
			it := list.Item{Title: fmt.Sprintf("Version %d", n), To: configurationRoute(&records.VersionRef{ID: id, Version: n})}
			if n == f.Version {
				it.Badges = []theme.Badge{{Text: "shown", Tone: theme.Muted}}
			}
			all.Items = append(all.Items, it)
		}
		v.add(all)
	}
}

func (a *Console) filesPage(v *View, id, version string) {
	name := id
	if c := a.configuration(id); c != nil {
		name = c.Name
	}
	v.Parent = parent(name, "configurations/"+id+"/"+version)
	v.Title = "Generated files"
	v.Badges = []theme.Badge{{Text: "version " + version, Tone: theme.Muted}}
	switch r := a.live.rendered; {
	case a.live.err != nil:
		v.add(notice.Notice{Tone: theme.Danger, Title: "Could not generate the files", Text: explain(a.live.err)})
	case r != nil:
		n, _ := strconv.Atoi(version)
		v.add(a.form("publish:"+id, "Publish to Git").
			choose("mode", "As", "pull-request", []records.FieldOption{option("pull-request", "Pull request"), option("commit", "Commit on the tracked branch")}, "").
			text("message", "Message", "", "").
			choose("host", "Pushed by", a.d.health.NodeID, a.hostOptions(""), "It needs write access to the repository.").
			submit("Publish", func(ctx context.Context, x values) (string, error) {
				return start(func(ctx context.Context) (records.Task, error) {
					return a.c.Start(ctx, "/configurations/"+id+"/publish", wire.PublishRequest{Version: n, Mode: x.text("mode"), Message: x.text("message"), HostID: x.text("host")})
				})(ctx)
			}).Form)
		for _, f := range r.Files {
			v.add(code.Code{Title: f, Text: r.Contents[f]})
		}
	}
}

func (a *Console) sourcesPage(v *View) {
	v.Title = "Sources"
	repos := list.List{Title: "Repositories", Empty: "Nothing is tracked yet."}
	for _, r := range a.d.repos {
		it := list.Item{Title: r.Name, Detail: r.URL + " · " + r.Ref + " · " + r.RootDir}
		switch s := r.Status; {
		case s == nil:
			it.Badges = []theme.Badge{{Text: "fetching", Tone: theme.Running, Busy: true}}
		case s.Error != "":
			it.Badges = []theme.Badge{{Text: "problem", Tone: theme.Danger}}
			it.Detail += "\n" + s.Error
		default:
			it.Badges = []theme.Badge{{Text: short(s.SHA), Tone: theme.Success}}
			it.Detail += " · fetched " + ago(s.FetchedAt)
		}
		if r.Dependency {
			it.Badges = append(it.Badges, theme.Badge{Text: "used by a recipe", Tone: theme.Muted})
		}
		it.Buttons = buttons(
			a.action(r.ID, "Fetch now", then("", func(ctx context.Context) error {
				return a.c.Send(ctx, http.MethodPost, "/repos/"+r.ID+"/refresh", nil, nil)
			})),
			danger(a.action(r.ID, "Remove", then("", func(ctx context.Context) error {
				return a.c.Send(ctx, http.MethodDelete, "/repos/"+r.ID, nil, nil)
			})), "Stop tracking "+r.Name+"?"))
		repos.Items = append(repos.Items, it)
	}
	v.add(repos)
	v.add(a.form("add-repo", "Track a repository").
		text("url", "URL", "", "Hosts fetch it with their own Git credentials.").
		text("ref", "Branch or tag", "main", "").
		text("root", "Directory", ".", "Where flake.nix and .nixmox are.").
		submit("Add repository", func(ctx context.Context, x values) (string, error) {
			return "", a.c.Send(ctx, http.MethodPost, "/repos", records.Repo{URL: x.text("url"), Ref: x.text("ref"), RootDir: x.text("root")}, nil)
		}).Form)
	recipes := list.List{Title: "Recipes", Empty: "Repositories declare recipes in .nixmox/recipes."}
	for _, r := range a.d.recipes {
		it := list.Item{Title: r.Name, Detail: "edited here, no longer tracked", Badges: []theme.Badge{{Text: fmt.Sprintf("version %d", r.Version), Tone: theme.Muted}}}
		if s := r.RecipeSource; s != nil {
			it.Detail = a.repoName(s.ID) + " · " + s.Path + " · " + short(s.SHA)
		}
		recipes.Items = append(recipes.Items, it)
	}
	v.add(recipes)
	installers := list.List{Title: "Installers", Empty: "Repositories declare installers in .nixmox/installers."}
	for _, i := range a.d.installers {
		detail := i.ID
		for _, s := range i.Requirements.Systems {
			detail += " · " + s
		}
		installers.Items = append(installers.Items, list.Item{Title: i.Name, Detail: detail})
	}
	v.add(installers)
}
