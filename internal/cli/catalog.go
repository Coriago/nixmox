package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"nixmox/internal/records"
	"nixmox/internal/wire"
)

func (c *cli) repo() *cobra.Command {
	var in records.Repo
	add := command("add URL", "Track a Git repository", cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
		in.URL = args[0]
		var out wire.RepoView
		if err := c.client().Send(ctx, http.MethodPost, "/repos", in, &out); err != nil {
			return err
		}
		return c.emit(out, func(w io.Writer) { fmt.Fprintf(w, "tracking %s (%s)\n", out.Name, out.ID) })
	})
	add.Flags().StringVar(&in.Name, "name", "", "name (default: from the URL)")
	add.Flags().StringVar(&in.Ref, "ref", "main", "branch or tag to follow")
	add.Flags().StringVar(&in.RootDir, "root-dir", ".", "directory with the flake and .nixmox")
	byID := func(use, short, method, suffix string) *cobra.Command {
		return command(use+" REPO", short, cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
			id, err := c.repoID(ctx, args[0])
			if err != nil {
				return err
			}
			var out json.RawMessage
			if err := c.client().Send(ctx, method, "/repos/"+id+suffix, nil, &out); err != nil {
				return err
			}
			return c.emit(out, nil)
		})
	}
	return group("repo", "Tracked Git repositories", add,
		command("list", "List tracked repositories", cobra.NoArgs, func(ctx context.Context, _ []string) error {
			list, err := c.client().Repos(ctx)
			if err != nil {
				return err
			}
			return table(c, list, "NAME ID REF ROOT COMMIT FETCHED PROBLEM URL", func(r wire.RepoView) []any {
				var st records.RepoStatus
				if r.Status != nil {
					st = *r.Status
				}
				problem, _, _ := strings.Cut(st.Error, "\n")
				return []any{r.Name, r.ID, r.Ref, r.RootDir, short(st.SHA), age(st.FetchedAt), problem, r.URL}
			})
		}),
		byID("show", "Show a repository", http.MethodGet, ""),
		byID("refresh", "Fetch a repository now", http.MethodPost, "/refresh"),
		byID("remove", "Stop tracking a repository", http.MethodDelete, ""))
}

func (c *cli) recipe() *cobra.Command {
	var version int
	show := command("show RECIPE", "Show a recipe version", cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
		ref, err := c.recipeRef(ctx, args[0], version)
		if err != nil {
			return err
		}
		r, err := c.client().Recipe(ctx, ref)
		if err != nil {
			return err
		}
		return c.emit(r, nil)
	})
	show.Flags().IntVar(&version, "version", 0, "version (default: newest)")
	var in wire.RecipeEdit
	var file string
	edit := func(ctx context.Context, path string) error {
		raw, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		if err := yaml.Unmarshal(raw, &in.Definition); err != nil {
			return err
		}
		var out records.Recipe
		if err := c.client().Send(ctx, http.MethodPost, path, in, &out); err != nil {
			return err
		}
		return c.emit(out, func(w io.Writer) { fmt.Fprintf(w, "recipe %s (%s) version %d\n", out.Name, out.ID, out.Version) })
	}
	create := command("create", "Create a recipe from a definition file", cobra.NoArgs, func(ctx context.Context, _ []string) error { return edit(ctx, "/recipes") })
	update := command("update RECIPE", "Store a changed definition; a tracked recipe becomes a new detached one", cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
		ref, err := c.recipeRef(ctx, args[0], 0)
		if err != nil {
			return err
		}
		return edit(ctx, fmt.Sprintf("/recipes/%s/versions?version=%d", ref.ID, ref.Version))
	})
	for _, cmd := range []*cobra.Command{create, update} {
		cmd.Flags().StringVar(&in.Name, "name", "", "recipe name")
		cmd.Flags().StringVar(&file, "file", "", "definition in the repository format (YAML)")
		_ = cmd.MarkFlagRequired("file")
	}
	return group("recipe", "Reusable configuration recipes",
		command("list", "List recipes", cobra.NoArgs, func(ctx context.Context, _ []string) error {
			list, err := c.client().Recipes(ctx)
			if err != nil {
				return err
			}
			return table(c, list, "NAME ID VERSION SOURCE", func(r records.Recipe) []any {
				source := "detached"
				if r.RecipeSource != nil {
					source = r.RecipeSource.Path + "@" + short(r.RecipeSource.SHA)
				}
				return []any{r.Name, r.ID, r.Version, source}
			})
		}), show, create, update)
}

// fields parses --field Name=value. Values are JSON when they parse as JSON.
func fields(list []string) (map[string]any, error) {
	out := map[string]any{}
	for _, f := range list {
		k, v, ok := strings.Cut(f, "=")
		if !ok {
			return nil, fmt.Errorf("--field %q must be Name=value", f)
		}
		var parsed any
		if json.Unmarshal([]byte(v), &parsed) != nil {
			parsed = v
		}
		out[k] = parsed
	}
	return out, nil
}

func (c *cli) configuration() *cobra.Command {
	var version int
	versioned := func(cmd *cobra.Command) *cobra.Command {
		cmd.Flags().IntVar(&version, "version", 0, "version (default: newest)")
		return cmd
	}
	changed := func(ctx context.Context, out wire.ConfigurationChanged, err error) error {
		if err != nil {
			return err
		}
		if c.wait && out.Task != nil {
			t, err := c.client().WatchTask(ctx, out.Task.ID, nil, nil)
			if err != nil {
				return err
			}
			if t.Status != records.Succeeded {
				return fmt.Errorf("collecting observations %s: %s", t.Status, t.Error.Message)
			}
			f, err := c.client().Configuration(ctx, records.VersionRef{ID: out.Configuration.ID})
			if err != nil {
				return err
			}
			out = wire.ConfigurationChanged{Configuration: f.Configuration, Task: &t}
		}
		return c.emit(out, func(w io.Writer) {
			cfg := out.Configuration
			fmt.Fprintf(w, "%s (%s) version %d\n", cfg.Name, cfg.ID, cfg.Version)
			for _, k := range sortedKeys(cfg.Pending) {
				fmt.Fprintf(w, "  %s\t%s\n", k, cfg.Pending[k])
			}
			if out.Task != nil && !c.wait {
				fmt.Fprintf(w, "collecting observations in task %s\n", out.Task.ID)
			}
		})
	}

	var in wire.NewConfiguration
	var repo, recipeName, data string
	var recipeVersion int
	var values []string
	create := command("create", "Create a configuration from a recipe, or register one from Git", cobra.NoArgs, func(ctx context.Context, _ []string) error {
		var err error
		if in.RepoID, err = c.repoID(ctx, repo); err != nil {
			return err
		}
		if recipeName != "" {
			ref, err := c.recipeRef(ctx, recipeName, recipeVersion)
			if err != nil {
				return err
			}
			in.Recipe = &ref
		}
		if in.Fields, err = fields(values); err != nil {
			return err
		}
		out, err := c.client().CreateConfiguration(ctx, in)
		return changed(ctx, out, err)
	})
	f := create.Flags()
	f.StringVar(&in.Name, "name", "", "configuration name")
	f.StringVar(&repo, "repo", "", "target repository")
	f.StringVar(&in.SHA, "sha", "", "target commit (default: newest fetched)")
	f.StringVar(&recipeName, "recipe", "", "recipe id or name")
	f.IntVar(&recipeVersion, "recipe-version", 0, "recipe version (default: newest)")
	f.StringVar(&in.FlakeDir, "flake-dir", "", "flake directory, without a recipe")
	f.StringVar(&in.FlakeConfiguration, "flake-configuration", "", "name in nixosConfigurations, without a recipe")
	f.StringArrayVar(&values, "field", nil, "recipe input as Name=value; JSON for lists and booleans (repeatable)")
	_ = create.MarkFlagRequired("name")
	_ = create.MarkFlagRequired("repo")

	revise := func(use, short string, build func(ctx context.Context) (wire.ConfigurationChange, error)) *cobra.Command {
		return c.waitFlag(command(use+" CONFIGURATION", short, cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
			ref, err := c.configurationRef(ctx, args[0], 0)
			if err != nil {
				return err
			}
			ch, err := build(ctx)
			if err != nil {
				return err
			}
			ch.BaseVersion = ref.Version
			out, err := c.client().ReviseConfiguration(ctx, ref.ID, ch)
			return changed(ctx, out, err)
		}))
	}
	update := revise("update", "Set recipe inputs", func(context.Context) (wire.ConfigurationChange, error) {
		var ch wire.ConfigurationChange
		if data != "" {
			return ch, document(data, &ch)
		}
		var err error
		ch.Fields, err = fields(values)
		return ch, err
	})
	update.Flags().StringArrayVar(&values, "field", nil, "recipe input as Name=value; JSON for lists and booleans (repeatable)")
	update.Flags().StringVar(&data, "data", "", "change as JSON, @file or -")
	update.MarkFlagsOneRequired("field", "data")
	upgrade := revise("upgrade", "Adopt another recipe version", func(ctx context.Context) (wire.ConfigurationChange, error) {
		ref, err := c.recipeRef(ctx, recipeName, recipeVersion)
		return wire.ConfigurationChange{Recipe: &ref}, err
	})
	upgrade.Flags().StringVar(&recipeName, "recipe", "", "recipe id or name")
	upgrade.Flags().IntVar(&recipeVersion, "recipe-version", 0, "recipe version (default: newest)")
	_ = upgrade.MarkFlagRequired("recipe")
	var sha string
	target := revise("target", "Move to another commit of the target repository", func(context.Context) (wire.ConfigurationChange, error) {
		return wire.ConfigurationChange{SHA: sha}, nil
	})
	target.Flags().StringVar(&sha, "sha", "latest", "commit id, or latest")
	var names []string
	refresh := revise("refresh", "Collect observations again", func(context.Context) (wire.ConfigurationChange, error) {
		return wire.ConfigurationChange{Refresh: names}, nil
	})
	refresh.Flags().StringSliceVar(&names, "name", nil, "observation to collect again (repeatable)")
	_ = refresh.MarkFlagRequired("name")
	observe := c.waitFlag(command("observe CONFIGURATION", "Collect missing observations", cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
		ref, err := c.configurationRef(ctx, args[0], 0)
		if err != nil {
			return err
		}
		var out wire.ConfigurationChanged
		err = c.client().Send(ctx, http.MethodPost, "/configurations/"+ref.ID+"/observe", struct{}{}, &out)
		return changed(ctx, out, err)
	}))
	show := versioned(command("show CONFIGURATION", "Show a version with its fields and observations", cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
		ref, err := c.configurationRef(ctx, args[0], version)
		if err != nil {
			return err
		}
		v, err := c.client().Configuration(ctx, ref)
		if err != nil {
			return err
		}
		return c.emit(v, nil)
	}))
	render := versioned(command("render CONFIGURATION", "Preview the files a version generates", cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
		ref, err := c.configurationRef(ctx, args[0], version)
		if err != nil {
			return err
		}
		v, err := c.client().Render(ctx, ref)
		if err != nil {
			return err
		}
		return c.emit(v, func(w io.Writer) {
			fmt.Fprintf(w, "# commit %s\n", v.CommitSHA)
			for _, n := range v.Files {
				fmt.Fprintf(w, "\n# %s\n%s\n", n, v.Contents[n])
			}
		})
	}))
	var pub wire.PublishRequest
	var host string
	publish := c.waitFlag(versioned(command("publish CONFIGURATION", "Push the generated files to the target repository", cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
		ref, err := c.configurationRef(ctx, args[0], version)
		if err != nil {
			return err
		}
		pub.Version = ref.Version
		if pub.HostID, err = c.optionalHost(ctx, host); err != nil {
			return err
		}
		t, err := c.client().Start(ctx, "/configurations/"+ref.ID+"/publish", pub)
		return c.started(ctx, t, err)
	})))
	publish.Flags().StringVar(&pub.Mode, "mode", "pull-request", "pull-request or commit")
	publish.Flags().StringVar(&pub.Message, "message", "", "commit message")
	publish.Flags().StringVar(&host, "host", "", "host with push access (default: this one)")
	return group("configuration", "Versioned NixOS configurations",
		command("list", "List configurations", cobra.NoArgs, func(ctx context.Context, _ []string) error {
			list, err := c.client().Configurations(ctx)
			if err != nil {
				return err
			}
			return table(c, list, "NAME ID VERSION COMPLETE SOURCE COMMIT", func(r records.Configuration) []any {
				source := "git"
				if r.Recipe != nil {
					source = fmt.Sprintf("recipe %s@%d", r.Recipe.ID, r.Recipe.Version)
				}
				return []any{r.Name, r.ID, r.Version, r.CanRender, source, short(r.TargetRepo.SHA)}
			})
		}), show, c.waitFlag(create), update, upgrade, target, refresh, observe, render, publish)
}
