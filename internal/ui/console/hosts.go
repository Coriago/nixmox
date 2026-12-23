package console

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"nixmox/internal/records"
	uibutton "nixmox/internal/ui/components/button"
	"nixmox/internal/ui/components/facts"
	"nixmox/internal/ui/components/list"
	"nixmox/internal/ui/components/logview"
	"nixmox/internal/ui/components/notice"
	"nixmox/internal/ui/components/theme"
	"nixmox/internal/wire"
)

type button = uibutton.Button

func buttons(b ...button) []button { return b }

// row shows buttons without a list around them.
func row(b ...button) list.List { return list.List{Buttons: b} }

func numbers(n int) string { return strconv.Itoa(n) }

func hostBadges(h wire.HostView) []theme.Badge {
	out := []theme.Badge{{Text: "online", Tone: theme.Success}}
	switch {
	case h.Observed != nil && h.Observed.Phase == records.PhaseStopping && time.Since(h.Observed.SeenAt) < 2*time.Minute:
		out[0] = theme.Badge{Text: "stopping", Tone: theme.Running, Busy: true}
	case !h.Online:
		out[0] = theme.Badge{Text: "offline", Tone: theme.Danger}
	}
	status := theme.Badge{Text: words(string(h.Status))}
	if h.Transition != "" {
		status = theme.Badge{Text: string(h.Transition), Tone: theme.Running, Busy: true}
	}
	out = append(out, status)
	if h.BootstrapOwner {
		out = append(out, theme.Badge{Text: "bootstrap", Tone: theme.Muted})
	}
	if h.Environment == records.Installer {
		out = append(out, theme.Badge{Text: "installer", Tone: theme.Running})
	}
	return out
}

func (a *Console) configurationName(ref *records.VersionRef) string {
	if ref == nil {
		return "no configuration"
	}
	name := ref.ID
	if c := a.configuration(ref.ID); c != nil {
		name = c.Name
	}
	return fmt.Sprintf("%s version %d", name, ref.Version)
}

func (a *Console) hostList(name string) list.List {
	out := list.List{Title: name, Empty: "No hosts yet."}
	for _, h := range a.d.hosts {
		out.Items = append(out.Items, list.Item{Title: h.Name, Detail: a.configurationName(h.Configuration), Badges: hostBadges(h), To: "hosts/" + h.NodeID})
	}
	return out
}

func (a *Console) hostsPage(v *View) {
	v.Title = "Hosts"
	for _, e := range a.pending() {
		v.add(a.joinRequest(e))
	}
	v.add(a.hostList(""))
	found := list.List{Title: "Nodes on the local network", Empty: "No other nodes seen."}
	seen := map[string]bool{}
	for _, d := range a.d.discoveries {
		ad := d.Advertisement
		if ad.ClusterID != "" || a.host(ad.NodeID) != nil || seen[ad.NodeID] {
			continue
		}
		seen[ad.NodeID] = true
		found.Items = append(found.Items, list.Item{Title: ad.Name, Detail: ad.NodeID + " · seen by " + a.hostName(d.ObservedByHostID),
			Buttons: buttons(primary(a.action(d.ID, "Add to cluster", then("", func(ctx context.Context) error {
				_, err := a.c.Enroll(ctx, wire.EnrollmentRequest{DiscoveryID: d.ID})
				return err
			}))))})
	}
	v.add(found)
	v.add(a.form("add-host", "Add a node by address").
		text("address", "Address", "", "The node must run the daemon: an installer or an installed system.").
		choose("contact", "Contacted by", a.d.health.NodeID, a.hostOptions(""), "Choose a host that can reach the node.").
		submit("Add to cluster", func(ctx context.Context, x values) (string, error) {
			_, err := a.c.Enroll(ctx, wire.EnrollmentRequest{Address: x.text("address"), ContactHost: x.text("contact")})
			return "", err
		}).Form)
}

// hostOptions lists hosts for a choice. A default label adds an empty option.
func (a *Console) hostOptions(empty string) (out []records.FieldOption) {
	if empty != "" {
		out = append(out, option("", empty))
	}
	for _, h := range a.d.hosts {
		out = append(out, option(h.NodeID, h.Name))
	}
	return
}

func (a *Console) configurationOptions() (out []records.FieldOption) {
	for _, c := range a.d.configurations {
		label := fmt.Sprintf("%s version %d", c.Name, c.Version)
		if !c.CanRender {
			label += " (incomplete)"
		}
		out = append(out, option(c.ID, label))
	}
	return
}

func (a *Console) hostPage(v *View, id string) {
	v.Parent = parent("Hosts", "hosts")
	h := a.host(id)
	if h == nil {
		v.Title = id
		v.add(notice.Notice{Title: "This host is not in the cluster"})
		return
	}
	v.Title, v.Badges = h.Name, hostBadges(*h)
	about := facts.Facts{Title: "Host"}
	about.Items = append(about.Items, facts.Fact{Name: "configuration", Value: a.configurationName(h.Configuration), To: configurationRoute(h.Configuration)})
	if c := h.Configuration; c != nil {
		if newest := a.configuration(c.ID); newest != nil && newest.Version > c.Version {
			about.Add("newer version", numbers(newest.Version), theme.Accent)
		}
	}
	about.Add("node id", h.NodeID)
	if o := h.Observed; o != nil {
		about.Add("system", o.System)
		for _, e := range o.Endpoints {
			about.Add(e.Network+" address", e.HTTP)
		}
		version := o.Daemon.Version
		if o.Daemon.UpdateReady {
			version += ", " + o.Daemon.AvailableVersion + " is ready after a restart"
		}
		about.Add("nixmox", version)
		about.Add("last seen", ago(o.SeenAt))
		for name, c := range o.Components {
			if c.State != "running" {
				about.Add(name, c.State+": "+c.LastError, theme.Warning)
			}
		}
	}
	for _, f := range a.live.samples.facts(a.serverName) {
		about.Add(f[0], f[1])
	}
	v.add(about)
	if h.Online {
		v.add(a.live.samples.meters())
	}

	configured := ""
	if h.Configuration != nil {
		configured = h.Configuration.ID
	}
	if h.Environment == records.Installer {
		finalize := []records.FieldOption{option("", "Automatic")}
		for _, m := range a.d.methods.Finalize {
			finalize = append(finalize, option(m.ID, m.Name))
		}
		v.add(a.form("install:"+id, "Install").
			choose("configuration", "Configuration", configured, a.configurationOptions(), "Its disk layout decides which disks are erased.").
			choose("build", "Build on", a.d.health.NodeID, a.hostOptions(""), "A host with enough memory and disk space.").
			choose("finalize", "Finish with", "", finalize, "").
			submit("Erase disks and install", func(ctx context.Context, x values) (string, error) {
				ref, err := a.newest(x.text("configuration"))
				if err != nil {
					return "", err
				}
				return start(func(ctx context.Context) (records.Task, error) {
					return a.c.HostAction(ctx, id, "install", wire.DeployRequest{Configuration: ref, BuildHostID: x.text("build"), FinalizeID: x.text("finalize")})
				})(ctx)
			}, func(b button) button {
				return danger(b, "Erase the disks named in the chosen configuration on "+h.Name+"? Everything on them is lost.")
			}).Form)
	} else {
		deploy := func(action string) func(context.Context, values) (string, error) {
			return func(ctx context.Context, x values) (string, error) {
				ref, err := a.newest(x.text("configuration"))
				if err != nil {
					return "", err
				}
				if action == "assign" {
					return "", a.c.Send(ctx, http.MethodPut, "/hosts/"+id+"/configuration", ref, nil)
				}
				return start(func(ctx context.Context) (records.Task, error) {
					return a.c.HostAction(ctx, id, action, wire.DeployRequest{Configuration: ref, BuildHostID: x.text("build"), AutoApprove: x.yes("approve")})
				})(ctx)
			}
		}
		v.add(a.form("deploy:"+id, "Deploy").
			choose("configuration", "Configuration", configured, a.configurationOptions(), "").
			choose("build", "Build on", id, a.hostOptions(""), "").
			check("approve", "Approve automatically", "Activate without showing the changes first.").
			submit("Deploy", deploy("deploy")).
			submit("Assign only", deploy("assign"), func(b button) button { b.Tone = theme.Plain; return b }).Form)
	}

	act := func(label, action string, in any) button {
		return a.action(action, label, start(func(ctx context.Context) (records.Task, error) { return a.c.HostAction(ctx, id, action, in) }))
	}
	power := records.PowerInput{}
	maintain := list.List{Title: "Operate"}
	if h.Environment != records.Installer {
		maintain.Buttons = append(maintain.Buttons, danger(act("Roll back", "rollback", nil), "Activate the previous generation on "+h.Name+"?"))
	}
	maintain.Buttons = append(maintain.Buttons,
		act("Restart daemon", "restart-daemon", power),
		danger(act("Reboot", "reboot", power), "Reboot "+h.Name+"?"),
		danger(act("Shut down", "shutdown", power), "Shut down "+h.Name+"? It has to be switched on by hand."),
		link("Logs", "hosts/"+id+"/logs"))
	v.add(maintain)

	member := list.List{Title: "Membership"}
	plain := records.MembershipInput{}
	if h.Status == records.Stable {
		member.Buttons = append(member.Buttons, danger(act("Demote", "demote", plain), "Stop the NATS server on "+h.Name+" and make it a member?"))
	} else {
		member.Buttons = append(member.Buttons, act("Make member-stable", "promote", plain))
	}
	if len(a.d.hosts) > 1 {
		member.Buttons = append(member.Buttons, danger(act("Remove from cluster", "remove", plain), "Remove "+h.Name+" from the cluster? Its system keeps running."))
		if !h.Online {
			member.Buttons = append(member.Buttons, danger(act("Remove by force", "remove", records.MembershipInput{Force: true}), "Remove "+h.Name+" without contacting it? Use this when it is gone for good."))
		}
	}
	v.add(member)

	a.reinstall(v, *h)

	recent := list.List{Title: "Tasks", Empty: "No tasks on this host yet."}
	for _, t := range a.d.tasks {
		if t.HostID == id && !quiet(t) && len(recent.Items) < 8 {
			recent.Items = append(recent.Items, a.taskItem(t))
		}
	}
	v.add(recent)
}

// reinstall offers installers and boot media.
func (a *Console) reinstall(v *View, h wire.HostView) {
	id := h.NodeID
	installers := []records.FieldOption{}
	for _, i := range a.d.installers {
		installers = append(installers, option(i.ID, i.Name))
	}
	if len(installers) == 0 {
		return
	}
	if h.Environment != records.Installer {
		prepare := []records.FieldOption{option("", "Automatic")}
		for _, m := range a.d.methods.Prepare {
			prepare = append(prepare, option(m.ID, m.Name))
		}
		f := a.form("launch:"+id, "Reinstall").
			choose("installer", "Installer", "", append([]records.FieldOption{option("", "Automatic")}, installers...), "").
			choose("prepare", "Start it with", "", prepare, "").
			choose("build", "Build on", a.d.health.NodeID, a.hostOptions(""), "").
			submit("Restart into installer", func(ctx context.Context, x values) (string, error) {
				return start(func(ctx context.Context) (records.Task, error) {
					return a.c.HostAction(ctx, id, "launch-installer", records.LaunchInput{InstallerID: x.text("installer"), PrepareID: x.text("prepare"), BuildHostID: x.text("build")})
				})(ctx)
			}, func(b button) button {
				return danger(b, "Restart "+h.Name+" into an installer? Its disks stay as they are until you install.")
			})
		f.Buttons = append(f.Buttons, a.action("checks", "Check compatibility", then("", func(ctx context.Context) error {
			t, err := a.c.HostAction(ctx, id, "installer-checks", nil)
			r, err := finished[records.CheckResult](ctx, a.c, t, err)
			if err == nil {
				a.update(func() { a.live.checks = &r })
			}
			return err
		})))
		v.add(f.Form)
		if r := a.live.checks; r != nil {
			out := list.List{Title: fmt.Sprintf("%s, %s, %s firmware", h.Name, r.System, r.Firmware)}
			for _, group := range []struct {
				name string
				list []records.Check
			}{{"installer", r.Installers}, {"start", r.Prepare}, {"finish", r.Finalize}} {
				for _, c := range group.list {
					b := theme.Badge{Text: "works", Tone: theme.Success}
					if !c.Compatible {
						b = theme.Badge{Text: "not here", Tone: theme.Muted}
					}
					out.Items = append(out.Items, list.Item{Title: c.ID, Detail: group.name + " · " + c.Reason, Badges: []theme.Badge{b}})
				}
			}
			v.add(out)
		}
	}
	media := a.form("media:"+id, "Create boot media")
	media.Help = "Writes an installer to a USB drive or SD card in " + h.Name + "."
	find := a.action("disks", "Find drives", then("", func(ctx context.Context) error {
		t, err := a.c.HostAction(ctx, id, "observe", records.ObserveInput{Kind: "disks"})
		r, err := finished[[]records.Disk](ctx, a.c, t, err)
		if err == nil {
			a.update(func() { a.live.disks = r })
		}
		return err
	}))
	var drives []records.FieldOption
	for _, d := range a.live.disks {
		if !d.InUse {
			drives = append(drives, option(d.Device, d.Device+" "+d.Size+" "+d.Model))
		}
	}
	if len(drives) > 0 {
		media.choose("device", "Drive", "", drives, "").
			choose("installer", "Installer", "", installers, "For the machine that will boot the drive.").
			submit("Erase drive and write", func(ctx context.Context, x values) (string, error) {
				return start(func(ctx context.Context) (records.Task, error) {
					return a.c.HostAction(ctx, id, "media", records.MediaInput{Device: x.text("device"), InstallerID: x.text("installer")})
				})(ctx)
			}, func(b button) button {
				return danger(b, "Erase "+media.value("device")+" in "+h.Name+" and write the installer?")
			})
	} else if a.live.disks != nil {
		media.Help += " No unused drive was found."
	}
	media.Buttons = append(media.Buttons, find)
	v.add(media.Form)
}

// newest pins the newest version of a configuration.
func (a *Console) newest(id string) (*records.VersionRef, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	c := a.configuration(id)
	if c == nil {
		return nil, fmt.Errorf("choose a configuration")
	}
	return &records.VersionRef{ID: c.ID, Version: c.Version}, nil
}

func (a *Console) hostLogPage(v *View, id string) {
	v.Parent = parent(a.hostName(id), "hosts/"+id)
	v.Title = "Logs of " + a.hostName(id)
	v.add(logview.Log{Lines: a.live.log, Empty: "No log entries yet."})
}
