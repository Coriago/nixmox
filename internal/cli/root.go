// Package cli is the command line interface. Every command except the daemon is
// one or a few calls of the HTTP API.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"nixmox/internal/client"
	"nixmox/internal/records"
	"nixmox/internal/wire"
)

type cli struct {
	v    *viper.Viper
	out  io.Writer
	err  io.Writer
	json bool
	wait bool
}

const defaultEndpoint = "http://127.0.0.1:8080"

// errReview ends a waiting command when an operator has to decide.
var errReview = errors.New("the task waits for approval")

// Execute runs one command and returns the process exit code.
func Execute(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	c := &cli{v: viper.New(), out: stdout, err: stderr}
	root := c.root()
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)
	err := root.ExecuteContext(ctx)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errReview):
		fmt.Fprintln(stderr, err)
		return 3
	case errors.Is(err, context.Canceled) && ctx.Err() != nil:
		return 130
	}
	fmt.Fprintln(stderr, "error:", err)
	return 1
}

func (c *cli) root() *cobra.Command {
	root := &cobra.Command{
		Use: "nixmox", Short: "Manage a cluster of NixOS hosts", SilenceUsage: true, SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			c.v.SetEnvPrefix("NIXMOX")
			c.v.SetEnvKeyReplacer(strings.NewReplacer("-", "_"))
			c.v.AutomaticEnv()
			if err := c.v.BindPFlags(cmd.Flags()); err != nil {
				return err
			}
			if f := c.v.GetString("config"); f != "" {
				c.v.SetConfigFile(f)
				if err := c.v.ReadInConfig(); err != nil {
					return fmt.Errorf("configuration file: %w", err)
				}
			}
			c.json = c.v.GetBool("json")
			return nil
		},
	}
	root.PersistentFlags().String("endpoint", defaultEndpoint, "daemon to talk to")
	root.PersistentFlags().String("config", "", "configuration file (JSON, YAML or TOML)")
	root.PersistentFlags().Bool("json", false, "print JSON; streams print one document per line")
	root.AddCommand(c.daemon(), c.version(), c.health(), c.cluster(), c.host(), c.removal(), c.discovery(), c.enrollment(),
		c.repo(), c.recipe(), c.configuration(), c.task(), c.build(), c.deploy(), c.rollback(), c.installer(), c.install(), c.media(), c.network(), c.cache(), c.ui())
	return root
}

func (c *cli) client() *client.Client { return client.New(c.v.GetString("endpoint")) }

func group(use, short string, sub ...*cobra.Command) *cobra.Command {
	g := &cobra.Command{Use: use, Short: short, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() }}
	g.AddCommand(sub...)
	return g
}

func command(use, short string, args cobra.PositionalArgs, run func(ctx context.Context, args []string) error) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Args: args, RunE: func(cmd *cobra.Command, args []string) error { return run(cmd.Context(), args) }}
}

// ---- output ----

func (c *cli) emit(v any, human func(w io.Writer)) error {
	if c.json || human == nil {
		enc := json.NewEncoder(c.out)
		if !c.json {
			enc.SetIndent("", "  ")
		}
		return enc.Encode(v)
	}
	w := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	human(w)
	return w.Flush()
}

func table[T any](c *cli, items []T, header string, row func(T) []any) error {
	return c.emit(items, func(w io.Writer) {
		if len(items) == 0 {
			fmt.Fprintln(w, "none")
			return
		}
		fmt.Fprintln(w, strings.ReplaceAll(header, " ", "\t"))
		for _, it := range items {
			cells := row(it)
			for i, v := range cells {
				if i > 0 {
					fmt.Fprint(w, "\t")
				}
				if s := fmt.Sprint(v); s != "" {
					fmt.Fprint(w, s)
				} else {
					fmt.Fprint(w, "-")
				}
			}
			fmt.Fprintln(w)
		}
	})
}

func short(sha string) string { return sha[:min(12, len(sha))] }

func age(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := time.Since(t).Round(time.Second)
	if d > 48*time.Hour {
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
	return d.String()
}

// ---- tasks ----

func (c *cli) waitFlag(cmd *cobra.Command) *cobra.Command {
	cmd.Flags().BoolVar(&c.wait, "wait", false, "follow the task until it is done; exit code 3 means it waits for approval")
	return cmd
}

// started reports a new task, and follows it with --wait.
func (c *cli) started(ctx context.Context, t records.Task, err error) error {
	if err != nil {
		return err
	}
	if c.wait {
		return c.follow(ctx, t.ID)
	}
	return c.emit(t, func(w io.Writer) {
		fmt.Fprintf(w, "started %s task %s\n", t.Type, t.ID)
	})
}

// follow shows logs on stderr and the finished task on stdout.
func (c *cli) follow(ctx context.Context, id string) error {
	cl := c.client()
	lctx, stop := context.WithCancel(ctx)
	defer stop()
	logs := make(chan struct{})
	go func() {
		defer close(logs)
		_ = cl.FollowTaskLogs(lctx, id, func(e records.LogEntry) { printLog(c.err, e) })
	}()
	t, err := cl.WatchTask(ctx, id, func(t records.Task) error {
		if t.Status == records.ManualReview {
			return errReview
		}
		return nil
	}, nil)
	if err != nil && !errors.Is(err, errReview) {
		return err
	}
	select { // let the last lines arrive
	case <-logs:
	case <-time.After(500 * time.Millisecond):
	}
	stop()
	<-logs
	if err := c.showTask(t); err != nil {
		return err
	}
	if t.Status == records.ManualReview {
		return fmt.Errorf("%w: nixmox task approve %s --output %s", errReview, t.ID, t.Review.OutputID)
	}
	if t.Status != records.Succeeded {
		message := ""
		if t.Error != nil {
			message = ": " + t.Error.Message
		}
		return fmt.Errorf("task %s %s%s", t.ID, t.Status, message)
	}
	return nil
}

func printLog(w io.Writer, e records.LogEntry) {
	attrs := ""
	for _, k := range sortedKeys(e.Attrs) {
		attrs += fmt.Sprintf(" %s=%v", k, e.Attrs[k])
	}
	level := ""
	if e.Level != "INFO" {
		level = e.Level + " "
	}
	fmt.Fprintf(w, "%s %s%s%s\n", e.Time.Local().Format("15:04:05"), level, e.Message, attrs)
}

// ---- names ----

// Operators can use names wherever the API needs ids.

func resolve[T any](what, arg string, items []T, id, name func(T) string) (T, error) {
	var found []T
	for _, it := range items {
		if id(it) == arg {
			return it, nil
		}
		if name(it) == arg {
			found = append(found, it)
		}
	}
	var none T
	switch len(found) {
	case 0:
		return none, fmt.Errorf("no %s with id or name %q", what, arg)
	case 1:
		return found[0], nil
	}
	return none, fmt.Errorf("%d %ss are named %q; use the id", len(found), what, arg)
}

func (c *cli) hostID(ctx context.Context, arg string) (string, error) {
	hosts, err := c.client().Hosts(ctx)
	if err != nil {
		return "", err
	}
	if arg == "" { // the host this interface is connected to
		h, err := c.client().Health(ctx)
		return h.NodeID, err
	}
	h, err := resolve("host", arg, hosts, func(h wire.HostView) string { return h.NodeID }, func(h wire.HostView) string { return h.Name })
	return h.NodeID, err
}

func (c *cli) optionalHost(ctx context.Context, arg string) (string, error) {
	if arg == "" {
		return "", nil
	}
	return c.hostID(ctx, arg)
}

func (c *cli) repoID(ctx context.Context, arg string) (string, error) {
	repos, err := c.client().Repos(ctx)
	if err != nil {
		return "", err
	}
	r, err := resolve("repository", arg, repos, func(r wire.RepoView) string { return r.ID }, func(r wire.RepoView) string { return r.Name })
	return r.ID, err
}

func (c *cli) recipeRef(ctx context.Context, arg string, version int) (records.VersionRef, error) {
	list, err := c.client().Recipes(ctx)
	if err != nil {
		return records.VersionRef{}, err
	}
	r, err := resolve("recipe", arg, list, func(r records.Recipe) string { return r.ID }, func(r records.Recipe) string { return r.Name })
	if version == 0 {
		version = r.Version
	}
	return records.VersionRef{ID: r.ID, Version: version}, err
}

func (c *cli) configurationRef(ctx context.Context, arg string, version int) (records.VersionRef, error) {
	list, err := c.client().Configurations(ctx)
	if err != nil {
		return records.VersionRef{}, err
	}
	r, err := resolve("configuration", arg, list, func(r records.Configuration) string { return r.ID }, func(r records.Configuration) string { return r.Name })
	if version == 0 {
		version = r.Version
	}
	return records.VersionRef{ID: r.ID, Version: version}, err
}

// document reads JSON from an argument, @file or - for stdin.
func document(arg string, v any) error {
	raw := []byte(arg)
	var err error
	if arg == "-" {
		raw, err = io.ReadAll(os.Stdin)
	} else if f, ok := strings.CutPrefix(arg, "@"); ok {
		raw, err = os.ReadFile(f)
	}
	if err != nil {
		return err
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}
