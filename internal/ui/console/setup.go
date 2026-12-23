package console

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"nixmox/internal/records"
	"nixmox/internal/ui/components/facts"
	"nixmox/internal/ui/components/form"
	"nixmox/internal/ui/components/list"
	"nixmox/internal/ui/components/notice"
	"nixmox/internal/ui/components/theme"
	"nixmox/internal/wire"
)

// welcomePage helps a node into a cluster. Installers start here.
func (a *Console) welcomePage(v *View) {
	h := a.d.health
	v.Title = h.Name
	v.Badges = []theme.Badge{{Text: "in no cluster", Tone: theme.Warning}}
	if h.Environment == records.Installer {
		v.Badges = append(v.Badges, theme.Badge{Text: "installer", Tone: theme.Running})
	}
	if len(h.Endpoints) == 0 {
		v.add(notice.Notice{Tone: theme.Warning, Title: "No network connection",
			Text: "Connect a network cable, or join a Wi-Fi network. This page continues by itself.", Buttons: buttons(link("Set up Wi-Fi", "network"))})
	}
	this := facts.Facts{Title: "This node"}
	this.Add("node id", h.NodeID)
	for _, e := range h.Endpoints {
		this.Add(cmp.Or(e.Interface, "address"), e.HTTP)
	}
	this.Add("version", h.Version)
	v.add(this)

	for _, e := range a.d.enrollments {
		if e.Status == records.EnrollmentPending {
			v.add(notice.Notice{Tone: theme.Running, Title: "Waiting for approval", Text: "Someone in cluster " + e.Cluster.Name + " has to approve this node."})
		}
		if e.Status == records.EnrollmentRejected || e.Status == records.EnrollmentFailed {
			v.add(notice.Notice{Tone: theme.Danger, Title: "The last request was " + string(e.Status), Text: e.Error})
		}
	}
	found := list.List{Title: "Join a cluster", Empty: "Searching the local network…"}
	seen := map[string]bool{}
	for _, d := range a.d.discoveries {
		ad := d.Advertisement
		if ad.ClusterID == "" || seen[ad.ClusterID+ad.NodeID] {
			continue
		}
		seen[ad.ClusterID+ad.NodeID] = true
		found.Items = append(found.Items, list.Item{Title: ad.Name, Detail: "cluster " + ad.ClusterID + " · " + strings.Join(ad.Endpoints, ", "),
			Buttons: buttons(primary(a.action(d.ID, "Ask to join", then("", func(ctx context.Context) error {
				_, err := a.c.Enroll(ctx, wire.EnrollmentRequest{DiscoveryID: d.ID})
				a.mark("enrollments")
				return err
			}))))})
	}
	v.add(found)
	v.add(a.form("join", "Join by address").
		text("address", "Address of a member", "", "Such as 192.168.1.10 or a name; port 8080 is assumed.").
		submit("Ask to join", func(ctx context.Context, x values) (string, error) {
			_, err := a.c.Enroll(ctx, wire.EnrollmentRequest{Address: x.text("address")})
			a.mark("enrollments")
			return "", err
		}).Form)
	if h.Environment != records.Installer {
		v.add(a.form("create", "Create a cluster").
			text("name", "Name", "", "The first host becomes member-stable. Others can join later.").
			submit("Create cluster", func(ctx context.Context, x values) (string, error) {
				return "", a.c.Send(ctx, http.MethodPost, "/cluster", map[string]string{"name": x.text("name")}, nil)
			}).Form)
	}
}

func (a *Console) networkPage(v *View) {
	v.Title = "Network"
	this := facts.Facts{Title: "Addresses of " + a.d.health.Name}
	for _, e := range a.d.health.Endpoints {
		this.Add(cmp.Or(e.Interface, "address"), e.Address+" ("+e.Network+")")
	}
	if len(this.Items) == 0 {
		this.Add("status", "not connected", theme.Warning)
	}
	v.add(this)
	w := a.live.wifi
	switch {
	case a.live.err != nil:
		v.add(notice.Notice{Title: "Wi-Fi is not available", Text: explain(a.live.err)})
		return
	case w == nil:
		v.add(list.List{Title: "Wi-Fi", Empty: "Searching…"})
		return
	}
	nets := list.List{Title: "Wi-Fi on " + w.Interface, Empty: "No networks in range."}
	var options []records.FieldOption
	for _, n := range w.Networks {
		it := list.Item{Title: n.SSID, Detail: n.Security + " · signal " + percent(float64(n.SignalPercent)/100)}
		if n.Connected {
			it.Badges = []theme.Badge{{Text: "connected", Tone: theme.Success}}
		}
		nets.Items = append(nets.Items, it)
		options = append(options, option(n.SSID, n.SSID))
	}
	v.add(nets)
	f := a.form("wifi", "Connect")
	if len(options) > 0 {
		f.choose("ssid", "Network", options[0].Label, options, "")
	} else {
		f.text("ssid", "Network", "", "")
	}
	f.add(form.Field{Name: "password", Label: "Password", Kind: form.Password, Value: "", Help: "Leave empty for an open network."})
	f.submit("Connect", func(ctx context.Context, x values) (string, error) {
		return "", a.c.Send(ctx, http.MethodPost, "/network/wifi", wire.WifiConnect{SSID: x.text("ssid"), Password: x.text("password")}, nil)
	})
	v.add(f.Form)
}

func (a *Console) overviewPage(v *View) {
	v.Title = "Overview"
	for _, e := range a.pending() {
		v.add(a.joinRequest(e))
	}
	attention := list.List{Title: "Needs attention"}
	running := list.List{Title: "Running tasks"}
	for _, t := range a.d.tasks {
		switch {
		case t.Status == records.ManualReview:
			attention.Items = append(attention.Items, a.taskItem(t))
		case !t.Status.Done():
			running.Items = append(running.Items, a.taskItem(t))
		}
	}
	for _, r := range a.d.repos {
		if r.Status != nil && r.Status.Error != "" {
			attention.Items = append(attention.Items, list.Item{Title: "Repository " + r.Name, Detail: first(r.Status.Error), To: "sources",
				Badges: []theme.Badge{{Text: "problem", Tone: theme.Danger}}})
		}
	}
	for _, x := range a.d.hosts {
		if x.Observed != nil && x.Observed.Daemon.UpdateReady {
			attention.Items = append(attention.Items, list.Item{Title: x.Name + " can restart into nixmox " + x.Observed.Daemon.AvailableVersion, To: "hosts/" + x.NodeID,
				Badges: []theme.Badge{{Text: "update ready", Tone: theme.Running}}})
		}
	}
	for _, l := range []list.List{attention, running} {
		if len(l.Items) > 0 {
			v.add(l)
		}
	}
	v.add(a.hostList("Hosts"))
	recent := list.List{Title: "Recent tasks", Empty: "Nothing happened yet.", Buttons: buttons(link("All tasks", "tasks"))}
	for _, t := range a.d.tasks {
		if t.Status.Done() && t.Links.ParentTaskID == "" && !quiet(t) && len(recent.Items) < 6 {
			recent.Items = append(recent.Items, a.taskItem(t))
		}
	}
	v.add(recent)
}

// quiet tasks only collect information.
func quiet(t records.Task) bool {
	return slices.Contains([]string{records.TaskObserve, records.TaskConfigObserve, records.TaskInstallerCheck, records.TaskVerifyRoutes}, t.Type) && t.Status == records.Succeeded
}

// unreachable explains on every page why data is old or missing.
func (a *Console) unreachable(v *View) {
	c := a.d.health.Checks["cluster"]
	switch {
	case a.connecting():
		v.add(notice.Notice{Tone: theme.Running, Title: "Connecting to the cluster", Text: "This takes a few seconds after a start."})
	case c.Status == "unhealthy":
		n := notice.Notice{Tone: theme.Danger, Title: "This host cannot reach the cluster",
			Text: c.Error + "\nIf other hosts are down, start them again. If they are lost for good, recover the cluster."}
		if a.route != "cluster" {
			n.Buttons = buttons(link("Recovery", "cluster"))
		}
		v.add(n)
	}
}

// connecting reports a cluster that may still be starting.
func (a *Console) connecting() bool {
	return !a.d.lost.IsZero() && time.Since(a.d.lost) < 30*time.Second
}

func first(s string) string { line, _, _ := strings.Cut(strings.TrimSpace(s), "\n"); return line }

func (a *Console) joinRequest(e records.Enrollment) notice.Notice {
	decide := func(yes bool) func(context.Context) (string, error) {
		return then("", func(ctx context.Context) error { _, err := a.c.Decide(ctx, e.ID, yes); return err })
	}
	return notice.Notice{Tone: theme.Accent, Title: e.JoiningNode.Name + " wants to join", Text: "Node " + e.JoiningNode.NodeID + " at " + e.JoiningNode.Endpoint,
		Buttons: buttons(primary(a.action(e.ID, "Approve", decide(true))), a.action(e.ID, "Reject", decide(false)))}
}

func (a *Console) clusterPage(v *View) {
	d := a.d
	v.Title = cmp.Or(d.cluster.Name, "Cluster")
	id := d.health.ClusterID
	about := facts.Facts{Title: "Cluster"}
	about.Add("id", id)
	if d.cluster.ID != "" {
		about.Add("created", ago(d.cluster.CreatedAt))
	}
	about.Add("cache key", d.cache.PublicKey)
	about.Add("cache address", d.cache.GatewayURL)
	v.add(about)

	q := d.quorum
	servers := list.List{Title: "NATS servers", Empty: "Shown on member-stable hosts."}
	for _, p := range q.Peers {
		b := theme.Badge{Text: "current", Tone: theme.Success}
		if p.Offline {
			b = theme.Badge{Text: "offline", Tone: theme.Danger}
		} else if !p.Current {
			b = theme.Badge{Text: "catching up", Tone: theme.Warning}
		}
		it := list.Item{Title: a.serverName(p.Name), Detail: p.Name, Badges: []theme.Badge{b}}
		if p.Name == q.Leader {
			it.Badges = append(it.Badges, theme.Badge{Text: "leader", Tone: theme.Accent})
		}
		servers.Items = append(servers.Items, it)
	}
	v.add(servers)
	if q.Replicas > 0 {
		state := facts.Facts{Title: "Replication"}
		state.Add("replicas", numbers(q.Replicas))
		state.Add("online", numbers(q.Online)+" of "+numbers(q.Size)+", "+numbers(q.Needed)+" needed")
		if q.Settled {
			state.Add("placement", "settled", theme.Success)
		} else {
			state.Add("placement", q.Waiting, theme.Warning)
		}
		v.add(state)
	}

	if d.health.Checks["cluster"].Status == "unhealthy" && !a.connecting() && d.health.Membership == records.Stable {
		f := a.form("recover", "Recover from lost hosts")
		f.Help = "Use this only when hosts are lost for good and the cluster has no quorum. Hosts that return later must join again."
		var options []records.FieldOption
		for _, h := range d.hosts {
			if h.NodeID != d.health.NodeID {
				options = append(options, option(h.NodeID, h.Name))
			}
		}
		if len(options) > 0 {
			f.add(form.Field{Name: "nodes", Label: "Lost hosts", Kind: form.Multi, Options: options})
		} else {
			f.text("nodes", "Node ids of the lost hosts", "", "Separated by commas.")
		}
		f.submit("Recover", func(ctx context.Context, x values) (string, error) {
			var ids []string
			if l, ok := x["nodes"].([]any); ok {
				for _, n := range l {
					ids = append(ids, n.(string))
				}
			} else {
				ids = strings.FieldsFunc(x.text("nodes"), func(r rune) bool { return r == ',' || r == ' ' })
			}
			return "", a.c.Send(ctx, http.MethodPost, "/cluster/recover", wire.ClusterConfirm{Confirm: id, NodeIDs: ids}, nil)
		}, func(b button) button {
			return danger(b, "Remove the chosen hosts from the cluster for good?")
		})
		v.add(f.Form)
	}

	seed := facts.Facts{Title: "Cluster seed"}
	seed.Add("use", "Lets a new node join on its first start without approval. Treat it like a password.")
	seed.Add("seed", a.live.seed, theme.Accent)
	v.add(seed)
	v.add(row(a.action("seed", "Create a new seed", then("", func(ctx context.Context) error {
		var out struct {
			Seed string `json:"seed"`
		}
		err := a.c.Send(ctx, http.MethodPost, "/cluster/seed", struct{}{}, &out)
		a.update(func() { a.live.seed = out.Seed })
		return err
	}))))

	if len(d.removals) > 0 {
		gone := list.List{Title: "Hosts removed by force"}
		for _, r := range d.removals {
			gone.Items = append(gone.Items, list.Item{Title: r.Name, Detail: r.NodeID + " · " + ago(r.RemovedAt),
				Buttons: buttons(a.action(r.NodeID, "Allow to join again", then("", func(ctx context.Context) error {
					return a.c.Send(ctx, http.MethodDelete, "/removals/"+r.NodeID, nil, nil)
				})))})
		}
		v.add(gone)
	}
	if len(d.hosts) == 1 {
		v.add(row(danger(a.action("destroy", "Destroy cluster", then("", func(ctx context.Context) error {
			return a.c.Send(ctx, http.MethodPost, "/cluster/destroy", wire.ClusterConfirm{Confirm: id}, nil)
		})), "Destroy cluster "+d.cluster.Name+"? This deletes all of its records. Installed systems keep running.")))
	}
}

func (a *Console) serverName(server string) string {
	for _, h := range a.d.hosts {
		if h.Observed == nil {
			continue
		}
		for _, k := range records.ServerKinds {
			if h.Observed.Servers.Of(k).Name == server {
				if k == records.Bootstrap {
					return h.Name + " (bootstrap)"
				}
				return h.Name
			}
		}
	}
	return "unknown host"
}
