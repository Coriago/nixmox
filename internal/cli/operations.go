package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"nixmox/internal/client"
	"nixmox/internal/records"
	"nixmox/internal/ui/terminal"
	"nixmox/internal/wire"
)

func (c *cli) showTask(t records.Task) error {
	return c.emit(t, func(w io.Writer) {
		fmt.Fprintf(w, "task\t%s\ntype\t%s\nstatus\t%s\nhost\t%s\ncreated\t%s\n", t.ID, t.Type, t.Status, t.HostID, t.CreatedAt.Local().Format("2006-01-02 15:04:05"))
		for _, l := range t.Links.ChildTasks {
			fmt.Fprintf(w, "%s\t%s\n", l.Role, l.TaskID)
		}
		if t.Review != nil {
			fmt.Fprintf(w, "review\t%s\n", t.Review.OutputID)
		}
		if t.Error != nil {
			fmt.Fprintf(w, "error\t%s\n", t.Error.Message)
		}
		if len(t.Result) > 0 && string(t.Result) != "null" {
			fmt.Fprintf(w, "result\t%s\n", t.Result)
		}
	})
}

func (c *cli) task() *cobra.Command {
	var f client.TaskFilter
	list := command("list", "List tasks, newest first", cobra.NoArgs, func(ctx context.Context, _ []string) error {
		var err error
		if f.Host, err = c.optionalHost(ctx, f.Host); err != nil {
			return err
		}
		tasks, err := c.client().Tasks(ctx, f)
		if err != nil {
			return err
		}
		return table(c, tasks, "ID TYPE STATUS HOST AGE ERROR", func(t records.Task) []any {
			message := ""
			if t.Error != nil {
				message, _, _ = strings.Cut(t.Error.Message, "\n")
			}
			return []any{t.ID, t.Type, t.Status, t.HostID, age(t.CreatedAt), message}
		})
	})
	list.Flags().StringVar(&f.Host, "host", "", "only tasks of this host")
	list.Flags().StringVar(&f.Status, "status", "", "only tasks with this status")
	list.Flags().StringVar(&f.Type, "type", "", "only tasks of this type")
	var follow bool
	logs := command("logs ID", "Show the logs of a task", cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
		if follow {
			return c.client().FollowTaskLogs(ctx, args[0], c.logLine)
		}
		entries, err := c.client().TaskLogs(ctx, args[0])
		return c.logLines(entries, err)
	})
	logs.Flags().BoolVar(&follow, "follow", false, "keep printing new entries")
	var output string
	approve := c.waitFlag(command("approve ID", "Approve what a task presents for review", cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
		if err := c.client().Approve(ctx, args[0], output); err != nil {
			return err
		}
		if !c.wait {
			return nil
		}
		// The runner needs a moment to pick the approval up; until then the task
		// still shows the review that was just answered.
		if _, err := c.client().WatchTask(ctx, args[0], nil, nil); err != nil {
			return err
		}
		return c.follow(ctx, args[0])
	}))
	approve.Flags().StringVar(&output, "output", "", "id of the reviewed output")
	_ = approve.MarkFlagRequired("output")
	show := command("show ID", "Show a task", cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
		t, err := c.client().Task(ctx, args[0])
		if err != nil {
			return err
		}
		return c.showTask(t)
	})
	watch := command("watch ID", "Follow a task until it is done", cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
		if !c.json {
			return c.follow(ctx, args[0])
		}
		enc := json.NewEncoder(c.out)
		_, err := c.client().WatchTask(ctx, args[0], func(t records.Task) error { return enc.Encode(t) }, func(p records.Progress) { _ = enc.Encode(p) })
		return err
	})
	out := command("output ID OUTPUT_ID", "Show a task output, such as a deployment diff", cobra.ExactArgs(2), func(ctx context.Context, args []string) error {
		o, err := c.client().Output(ctx, args[0], args[1])
		if err != nil {
			return err
		}
		return c.emit(o, func(w io.Writer) {
			fmt.Fprintf(w, "current\t%s\nproposed\t%s\n", o.Current.StorePath, o.Proposed.StorePath)
			for _, p := range o.Packages.Added {
				fmt.Fprintf(w, "+ %s\t%s\n", p.Name, p.Version)
			}
			for _, p := range o.Packages.Removed {
				fmt.Fprintf(w, "- %s\t%s\n", p.Name, p.Version)
			}
			for _, p := range o.Packages.Updated {
				fmt.Fprintf(w, "~ %s\t%s -> %s\n", p.Name, p.FromVersion, p.ToVersion)
			}
		})
	})
	return group("task", "Follow and control tasks", list, show, watch, logs, out, approve,
		command("cancel ID", "Cancel a task", cobra.ExactArgs(1), func(ctx context.Context, args []string) error { return c.client().Cancel(ctx, args[0]) }),
		c.waitFlag(command("retry ID", "Run a finished task again as a new one", cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
			t, err := c.client().Retry(ctx, args[0])
			return c.started(ctx, t, err)
		})))
}

func (c *cli) build() *cobra.Command {
	var host, repo, configuration string
	var version int
	var in wire.BuildRequest
	cmd := c.waitFlag(command("build", "Build a configuration or a flake attribute on a host", cobra.NoArgs, func(ctx context.Context, _ []string) error {
		var err error
		if in.HostID, err = c.optionalHost(ctx, host); err != nil {
			return err
		}
		if configuration != "" {
			ref, err := c.configurationRef(ctx, configuration, version)
			if err != nil {
				return err
			}
			in.Configuration = &ref
		} else if in.RepoID, err = c.repoID(ctx, repo); err != nil {
			return err
		}
		t, err := c.client().Start(ctx, "/builds", in)
		return c.started(ctx, t, err)
	}))
	f := cmd.Flags()
	f.StringVar(&host, "host", "", "build host (default: this one)")
	f.StringVar(&configuration, "configuration", "", "configuration to build")
	f.IntVar(&version, "version", 0, "configuration version (default: newest)")
	f.StringVar(&repo, "repo", "", "repository of --installable")
	f.StringVar(&in.SHA, "sha", "", "commit (default: newest fetched)")
	f.StringVar(&in.FlakeDir, "flake-dir", "", "flake directory")
	f.StringVar(&in.Installable, "installable", "", "flake attribute")
	cmd.MarkFlagsOneRequired("configuration", "repo")
	return cmd
}

func (c *cli) deployment(use, short, action string, extra func(*cobra.Command, *wire.DeployRequest)) *cobra.Command {
	var host, configuration, build string
	var version int
	var in wire.DeployRequest
	cmd := c.waitFlag(command(use, short, cobra.NoArgs, func(ctx context.Context, _ []string) error {
		id, err := c.hostID(ctx, host)
		if err != nil {
			return err
		}
		if configuration != "" {
			ref, err := c.configurationRef(ctx, configuration, version)
			if err != nil {
				return err
			}
			in.Configuration = &ref
		}
		if in.BuildHostID, err = c.optionalHost(ctx, build); err != nil {
			return err
		}
		t, err := c.client().HostAction(ctx, id, action, in)
		return c.started(ctx, t, err)
	}))
	f := cmd.Flags()
	f.StringVar(&host, "host", "", "target host")
	f.StringVar(&configuration, "configuration", "", "configuration (default: the assigned one)")
	f.IntVar(&version, "version", 0, "configuration version (default: newest)")
	f.StringVar(&build, "build-host", "", "host that builds the system (default: the target)")
	_ = cmd.MarkFlagRequired("host")
	extra(cmd, &in)
	return cmd
}

func (c *cli) deploy() *cobra.Command {
	return c.deployment("deploy", "Build, review and activate a configuration", "deploy", func(cmd *cobra.Command, in *wire.DeployRequest) {
		cmd.Flags().BoolVar(&in.AutoApprove, "approve", false, "activate without a manual review")
	})
}

func (c *cli) install() *cobra.Command {
	return c.deployment("install", "Format the disks of a host in an installer and install a configuration", "install", func(cmd *cobra.Command, in *wire.DeployRequest) {
		cmd.Flags().StringVar(&in.FinalizeID, "finalize", "", "install-finalize method (default: best compatible)")
	})
}

func (c *cli) rollback() *cobra.Command {
	var host string
	cmd := c.waitFlag(command("rollback", "Activate the previous generation", cobra.NoArgs, func(ctx context.Context, _ []string) error {
		id, err := c.hostID(ctx, host)
		if err != nil {
			return err
		}
		t, err := c.client().HostAction(ctx, id, "rollback", nil)
		return c.started(ctx, t, err)
	}))
	cmd.Flags().StringVar(&host, "host", "", "target host")
	_ = cmd.MarkFlagRequired("host")
	return cmd
}

func (c *cli) installer() *cobra.Command {
	var file, host, build string
	add := command("add", "Register an installer definition", cobra.NoArgs, func(ctx context.Context, _ []string) error {
		var in, out records.InstallerDef
		if err := document("@"+file, &in); err != nil {
			return err
		}
		id, err := c.repoID(ctx, in.Build.TargetRepo.ID)
		if err != nil {
			return err
		}
		in.Build.TargetRepo.ID = id
		if err := c.client().Send(ctx, http.MethodPost, "/installers", in, &out); err != nil {
			return err
		}
		return c.emit(out, nil)
	})
	add.Flags().StringVar(&file, "file", "", "definition as JSON")
	_ = add.MarkFlagRequired("file")
	checks := c.waitFlag(command("checks", "Check which installers and methods fit a host", cobra.NoArgs, func(ctx context.Context, _ []string) error {
		id, err := c.hostID(ctx, host)
		if err != nil {
			return err
		}
		t, err := c.client().HostAction(ctx, id, "installer-checks", nil)
		return c.started(ctx, t, err)
	}))
	checks.Flags().StringVar(&host, "host", "", "host to check")
	_ = checks.MarkFlagRequired("host")
	var in records.LaunchInput
	launch := c.waitFlag(command("launch", "Restart a host into an installer", cobra.NoArgs, func(ctx context.Context, _ []string) error {
		id, err := c.hostID(ctx, host)
		if err != nil {
			return err
		}
		if in.BuildHostID, err = c.optionalHost(ctx, build); err != nil {
			return err
		}
		t, err := c.client().HostAction(ctx, id, "launch-installer", in)
		return c.started(ctx, t, err)
	}))
	launch.Flags().StringVar(&host, "host", "", "host to restart")
	launch.Flags().StringVar(&in.InstallerID, "installer", "", "installer (default: best compatible)")
	launch.Flags().StringVar(&in.PrepareID, "prepare", "", "install-prepare method (default: best compatible)")
	launch.Flags().StringVar(&build, "build-host", "", "host that builds the installer (default: the target)")
	_ = launch.MarkFlagRequired("host")
	return group("installer", "Installer environments",
		command("list", "List installer definitions", cobra.NoArgs, func(ctx context.Context, _ []string) error {
			list, err := c.client().Installers(ctx)
			if err != nil {
				return err
			}
			return table(c, list, "ID NAME SYSTEMS BOARDS FIRMWARE", func(i records.InstallerDef) []any {
				r := i.Requirements
				return []any{i.ID, i.Name, strings.Join(r.Systems, ","), strings.Join(r.Boards, ","), r.Firmware}
			})
		}),
		command("methods", "List install-prepare and install-finalize methods", cobra.NoArgs, func(ctx context.Context, _ []string) error {
			m, err := c.client().InstallMethods(ctx)
			if err != nil {
				return err
			}
			return c.emit(m, func(w io.Writer) {
				for _, x := range append(m.Prepare, m.Finalize...) {
					fmt.Fprintf(w, "%s\t%s\n", x.ID, x.Name)
				}
			})
		}), add,
		command("remove ID", "Remove an installer definition", cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
			return c.client().Send(ctx, http.MethodDelete, "/installers/"+args[0], nil, nil)
		}), checks, launch)
}

func (c *cli) media() *cobra.Command {
	var host, build string
	var in records.MediaInput
	create := c.waitFlag(command("create", "Write a bootable installer to a USB drive or SD card. This erases the drive", cobra.NoArgs, func(ctx context.Context, _ []string) error {
		id, err := c.hostID(ctx, host)
		if err != nil {
			return err
		}
		if in.BuildHostID, err = c.optionalHost(ctx, build); err != nil {
			return err
		}
		t, err := c.client().HostAction(ctx, id, "media", in)
		return c.started(ctx, t, err)
	}))
	f := create.Flags()
	f.StringVar(&host, "host", "", "host with the drive (default: this one)")
	f.StringVar(&in.Device, "device", "", "drive to erase and write")
	f.StringVar(&in.InstallerID, "installer", "", "installer for the hardware that will boot the drive")
	f.StringVar(&build, "build-host", "", "host that builds the installer")
	_ = create.MarkFlagRequired("device")
	_ = create.MarkFlagRequired("installer")
	return group("media", "Boot media", create)
}

func (c *cli) network() *cobra.Command {
	var ssid string
	var stdin bool
	connect := command("connect", "Join a Wi-Fi network; the password is asked for", cobra.NoArgs, func(ctx context.Context, _ []string) error {
		var password string
		if stdin {
			raw, err := io.ReadAll(os.Stdin)
			if err != nil {
				return err
			}
			password = strings.TrimRight(string(raw), "\r\n")
		} else if term.IsTerminal(os.Stdin.Fd()) {
			fmt.Fprint(c.err, "Password (empty for an open network): ")
			raw, err := term.ReadPassword(os.Stdin.Fd())
			fmt.Fprintln(c.err)
			if err != nil {
				return err
			}
			password = string(raw)
		} else {
			return errors.New("use --password-stdin when there is no terminal")
		}
		return c.client().Send(ctx, http.MethodPost, "/network/wifi", wire.WifiConnect{SSID: ssid, Password: password}, nil)
	})
	connect.Flags().StringVar(&ssid, "ssid", "", "network name")
	connect.Flags().BoolVar(&stdin, "password-stdin", false, "read the password from stdin")
	_ = connect.MarkFlagRequired("ssid")
	return group("network", "Network of the connected host", group("wifi", "Wi-Fi",
		command("list", "List Wi-Fi networks in range", cobra.NoArgs, func(ctx context.Context, _ []string) error {
			l, err := c.client().Wifi(ctx)
			if err != nil {
				return err
			}
			return table(c, l.Networks, "SSID SECURITY SIGNAL CONNECTED", func(n wire.WifiNetwork) []any {
				return []any{n.SSID, n.Security, fmt.Sprintf("%d%%", n.SignalPercent), n.Connected}
			})
		}), connect))
}

func (c *cli) cache() *cobra.Command {
	return group("cache", "Cluster cache", command("show", "Show the cache gateway, its key and its peers", cobra.NoArgs, func(ctx context.Context, _ []string) error {
		v, err := c.client().Cache(ctx)
		if err != nil {
			return err
		}
		return c.emit(v, func(w io.Writer) {
			fmt.Fprintf(w, "gateway\t%s\npublic key\t%s\n", v.GatewayURL, v.PublicKey)
			for _, p := range v.Peers {
				fmt.Fprintf(w, "peer %s\t%s\n", p.NodeID, p.StoreURL)
			}
		})
	}))
}

func (c *cli) ui() *cobra.Command {
	cmd := command("ui", "Open the terminal interface", cobra.NoArgs, func(ctx context.Context, _ []string) error {
		return terminal.Run(ctx, c.client())
	})
	cmd.Aliases = []string{"tui"}
	return cmd
}
