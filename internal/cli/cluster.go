package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"

	"github.com/spf13/cobra"

	"nixmox/internal/client"
	"nixmox/internal/records"
	"nixmox/internal/wire"
)

func sortedKeys[K cmp.Ordered, V any](m map[K]V) []K { return slices.Sorted(maps.Keys(m)) }

func (c *cli) cluster() *cobra.Command {
	show := command("show", "Show the cluster", cobra.NoArgs, func(ctx context.Context, _ []string) error {
		v, err := c.client().Cluster(ctx)
		if err != nil {
			return err
		}
		return c.emit(v, func(w io.Writer) {
			fmt.Fprintf(w, "name\t%s\nid\t%s\ncreated\t%s\ncache key\t%s\n", v.Name, v.ID, v.CreatedAt.Local().Format("2006-01-02 15:04"), v.CachePublicKey)
		})
	})
	var name string
	create := command("create", "Create a cluster on this host", cobra.NoArgs, func(ctx context.Context, _ []string) error {
		var v records.Cluster
		if err := c.client().Send(ctx, http.MethodPost, "/cluster", map[string]string{"name": name}, &v); err != nil {
			return err
		}
		return c.emit(v, func(w io.Writer) { fmt.Fprintf(w, "created cluster %s (%s)\n", v.Name, v.ID) })
	})
	create.Flags().StringVar(&name, "name", "", "cluster name")
	_ = create.MarkFlagRequired("name")
	quorum := command("quorum", "Show the NATS servers and replicas", cobra.NoArgs, func(ctx context.Context, _ []string) error {
		q, err := c.client().Quorum(ctx)
		if err != nil {
			return err
		}
		return c.emit(q, func(w io.Writer) {
			fmt.Fprintf(w, "servers\t%d online of %d, %d needed\nreplicas\tR%d, settled: %t %s\n", q.Online, q.Size, q.Needed, q.Replicas, q.Settled, q.Waiting)
			for _, p := range q.Peers {
				state := "current"
				if p.Offline {
					state = "offline"
				} else if !p.Current {
					state = "catching up"
				}
				if p.Name == q.Leader {
					state += ", leader"
				}
				fmt.Fprintf(w, "%s\t%s\n", p.Name, state)
			}
		})
	})
	var confirm string
	var nodes []string
	post := func(use, short, path string) *cobra.Command {
		cmd := command(use, short, cobra.NoArgs, func(ctx context.Context, _ []string) error {
			var out json.RawMessage
			if err := c.client().Send(ctx, http.MethodPost, path, wire.ClusterConfirm{Confirm: confirm, NodeIDs: nodes}, &out); err != nil {
				return err
			}
			return c.emit(out, nil)
		})
		cmd.Flags().StringVar(&confirm, "confirm", "", "repeat the cluster id")
		_ = cmd.MarkFlagRequired("confirm")
		return cmd
	}
	destroy := post("destroy", "Destroy the cluster on its last host", "/cluster/destroy")
	rescue := post("recover", "Recover from lost quorum on a surviving member-stable host", "/cluster/recover")
	rescue.Flags().StringSliceVar(&nodes, "node", nil, "id of a host that is gone for good (repeatable)")
	_ = rescue.MarkFlagRequired("node")
	seed := command("seed", "Create a cluster seed that lets nodes join without approval", cobra.NoArgs, func(ctx context.Context, _ []string) error {
		var out struct {
			Seed string `json:"seed"`
		}
		if err := c.client().Send(ctx, http.MethodPost, "/cluster/seed", struct{}{}, &out); err != nil {
			return err
		}
		return c.emit(out, func(w io.Writer) { fmt.Fprintln(w, out.Seed) })
	})
	return group("cluster", "Create, inspect and recover the cluster", show, create, quorum, destroy, rescue, seed)
}

func (c *cli) host() *cobra.Command {
	list := command("list", "List the hosts of the cluster", cobra.NoArgs, func(ctx context.Context, _ []string) error {
		hosts, err := c.client().Hosts(ctx)
		if err != nil {
			return err
		}
		return table(c, hosts, "NAME ID STATUS STATE ENVIRONMENT CONFIGURATION VERSION", func(h wire.HostView) []any {
			state, version := "offline", ""
			if h.Observed != nil {
				state, version = string(h.Observed.Phase), h.Observed.Daemon.Version
				if h.Observed.Daemon.UpdateReady {
					version += " (update ready)"
				}
			}
			status := string(h.Status)
			if h.Transition != "" {
				status += " (" + string(h.Transition) + ")"
			}
			if h.BootstrapOwner {
				status += "+bootstrap"
			}
			cfg := ""
			if h.Configuration != nil {
				cfg = fmt.Sprintf("%s@%d", h.Configuration.ID, h.Configuration.Version)
			}
			return []any{h.Name, h.NodeID, status, state, h.Environment, cfg, version}
		})
	})
	show := command("show HOST", "Show one host", cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
		id, err := c.hostID(ctx, args[0])
		if err != nil {
			return err
		}
		h, err := c.client().Host(ctx, id)
		if err != nil {
			return err
		}
		return c.emit(h, nil)
	})
	action := func(use, short, path string, input func() any, flags func(*cobra.Command)) *cobra.Command {
		cmd := command(use+" HOST", short, cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
			id, err := c.hostID(ctx, args[0])
			if err != nil {
				return err
			}
			t, err := c.client().HostAction(ctx, id, path, input())
			return c.started(ctx, t, err)
		})
		if flags != nil {
			flags(cmd)
		}
		return c.waitFlag(cmd)
	}
	var force, evacuate bool
	forced := func(cmd *cobra.Command) { cmd.Flags().BoolVar(&force, "force", false, "skip safety checks") }
	power := func(cmd *cobra.Command) {
		forced(cmd)
		cmd.Flags().BoolVar(&evacuate, "evacuate", false, "move data replicas off the host first")
	}
	membership := func() any { return records.MembershipInput{Force: force} }
	powered := func() any { return records.PowerInput{Force: force, Evacuate: evacuate} }

	var configuration string
	var version int
	assign := command("configuration HOST", "Assign a configuration version to a host", cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
		id, err := c.hostID(ctx, args[0])
		if err != nil {
			return err
		}
		ref, err := c.configurationRef(ctx, configuration, version)
		if err != nil {
			return err
		}
		var out records.Configuration
		if err := c.client().Send(ctx, http.MethodPut, "/hosts/"+id+"/configuration", ref, &out); err != nil {
			return err
		}
		return c.emit(out, func(w io.Writer) { fmt.Fprintf(w, "%s now uses %s version %d\n", args[0], out.Name, out.Version) })
	})
	assign.Flags().StringVar(&configuration, "configuration", "", "configuration id or name")
	assign.Flags().IntVar(&version, "version", 0, "version (default: newest)")
	_ = assign.MarkFlagRequired("configuration")

	var follow bool
	logs := command("logs HOST", "Show daemon logs of a host", cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
		id, err := c.hostID(ctx, args[0])
		if err != nil {
			return err
		}
		if follow {
			return c.client().FollowHostLogs(ctx, id, c.logLine)
		}
		entries, err := c.client().HostLogs(ctx, id)
		return c.logLines(entries, err)
	})
	logs.Flags().BoolVar(&follow, "follow", false, "keep printing new entries")

	var count int
	metrics := command("metrics HOST", "Stream live metrics of a host as OTLP JSON", cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
		id, err := c.hostID(ctx, args[0])
		if err != nil {
			return err
		}
		return c.client().FollowMetrics(ctx, id, func(raw []byte) error {
			fmt.Fprintln(c.out, string(raw))
			if count--; count == 0 {
				return client.ErrStop
			}
			return nil
		})
	})
	metrics.Flags().IntVar(&count, "count", 0, "stop after this many messages; usage arrives every 2 seconds, capacity every minute and at the start")

	disks := command("disks HOST", "List the disks of a host", cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
		id, err := c.hostID(ctx, args[0])
		if err != nil {
			return err
		}
		t, err := c.client().HostAction(ctx, id, "observe", records.ObserveInput{Kind: "disks"})
		if err != nil {
			return err
		}
		if t, err = c.client().WatchTask(ctx, t.ID, nil, nil); err != nil {
			return err
		}
		if t.Status != records.Succeeded {
			return fmt.Errorf("observation %s", t.Status)
		}
		var list []records.Disk
		if err := json.Unmarshal(t.Result, &list); err != nil {
			return err
		}
		return table(c, list, "DEVICE SIZE MODEL IN-USE PATH", func(d records.Disk) []any { return []any{d.Device, d.Size, d.Model, d.InUse, d.Path} })
	})
	return group("host", "Inspect and change hosts", list, show,
		action("promote", "Make a host member-stable, so it runs NATS servers", "promote", membership, forced),
		action("demote", "Make a member-stable host a member", "demote", membership, forced),
		action("remove", "Remove a host from the cluster (force for one that is gone)", "remove", membership, forced),
		action("reboot", "Reboot a host", "reboot", powered, power),
		action("shutdown", "Shut a host down", "shutdown", powered, power),
		action("restart-daemon", "Restart the daemon of a host, for example to finish an update", "restart-daemon", powered, power),
		assign, disks, logs, metrics)
}

func (c *cli) logLine(e records.LogEntry) {
	if c.json {
		_ = json.NewEncoder(c.out).Encode(e)
		return
	}
	printLog(c.out, e)
}

func (c *cli) logLines(entries []records.LogEntry, err error) error {
	for _, e := range entries {
		c.logLine(e)
	}
	return err
}

func (c *cli) removal() *cobra.Command {
	return group("removal", "Hosts that were removed by force", command("list", "List removed hosts", cobra.NoArgs, func(ctx context.Context, _ []string) error {
		list, err := c.client().Removals(ctx)
		if err != nil {
			return err
		}
		return table(c, list, "NAME ID REMOVED", func(r records.Removal) []any {
			return []any{r.Name, r.NodeID, r.RemovedAt.Local().Format("2006-01-02 15:04")}
		})
	}), command("clear NODE_ID", "Let a removed host enroll again", cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
		return c.client().Send(ctx, http.MethodDelete, "/removals/"+args[0], nil, nil)
	}))
}

func (c *cli) discovery() *cobra.Command {
	return group("discovery", "Nodes seen on the local network", command("list", "List discovered nodes", cobra.NoArgs, func(ctx context.Context, _ []string) error {
		list, err := c.client().Discoveries(ctx)
		if err != nil {
			return err
		}
		return table(c, list, "ID NAME NODE CLUSTER SEEN ENDPOINTS", func(d records.Discovery) []any {
			a := d.Advertisement
			return []any{d.ID, a.Name, a.NodeID, a.ClusterID, age(d.LastSeenAt), a.Endpoints}
		})
	}))
}

func (c *cli) enrollment() *cobra.Command {
	show := func(e records.Enrollment, err error) error {
		if err != nil {
			return err
		}
		return c.emit(e, func(w io.Writer) {
			fmt.Fprintf(w, "enrollment\t%s\nstatus\t%s %s\nnode\t%s %s\ncluster\t%s\n", e.ID, e.Status, e.Error, e.JoiningNode.Name, e.JoiningNode.NodeID, e.Cluster.ID)
		})
	}
	var in wire.EnrollmentRequest
	enroll := func(use, short string) *cobra.Command {
		cmd := command(use, short, cobra.NoArgs, func(ctx context.Context, _ []string) error {
			if in.ContactHost != "" {
				id, err := c.hostID(ctx, in.ContactHost)
				if err != nil {
					return err
				}
				in.ContactHost = id
			}
			return show(c.client().Enroll(ctx, in))
		})
		cmd.Flags().StringVar(&in.DiscoveryID, "discovery", "", "discovery id of the other side")
		cmd.Flags().StringVar(&in.Address, "address", "", "HTTP address of the other side")
		cmd.MarkFlagsOneRequired("discovery", "address")
		cmd.MarkFlagsMutuallyExclusive("discovery", "address")
		return cmd
	}
	add := enroll("add", "Add a node to this cluster")
	add.Flags().StringVar(&in.ContactHost, "contact", "", "host that talks to the node (default: this one)")
	decide := func(use, short string, approve bool) *cobra.Command {
		return command(use+" ID", short, cobra.ExactArgs(1), func(ctx context.Context, args []string) error { return show(c.client().Decide(ctx, args[0], approve)) })
	}
	return group("enrollment", "Join nodes to the cluster", enroll("request", "Ask a cluster to admit this node"), add,
		command("list", "List enrollments", cobra.NoArgs, func(ctx context.Context, _ []string) error {
			list, err := c.client().Enrollments(ctx)
			if err != nil {
				return err
			}
			return table(c, list, "ID STATUS NODE NAME INITIATOR AGE", func(e records.Enrollment) []any {
				return []any{e.ID, e.Status, e.JoiningNode.NodeID, e.JoiningNode.Name, e.Initiator, age(e.CreatedAt)}
			})
		}),
		command("show ID", "Show one enrollment", cobra.ExactArgs(1), func(ctx context.Context, args []string) error {
			return show(c.client().Enrollment(ctx, args[0]))
		}),
		decide("approve", "Admit a node", true), decide("reject", "Refuse a node", false))
}
