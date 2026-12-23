package console

import (
	"slices"
	"strings"
	"time"

	"nixmox/internal/records"
	"nixmox/internal/ui/components/notice"
	"nixmox/internal/ui/components/theme"
)

// Tab is a main page.
type Tab struct {
	Label  string
	To     string
	Active bool
	Count  int // things that wait for an operator
}

// View is a complete page. Blocks are models of the shared components.
type View struct {
	Route   string
	Cluster string
	Host    string
	Status  theme.Badge
	Tabs    []Tab
	Title   string
	Badges  []theme.Badge
	Parent  *button // the page above this one
	Notice  *notice.Notice
	Blocks  []any
	Dialog  *Dialog
}

// Dialog asks before something that is hard to undo.
type Dialog struct {
	Text string
	Yes  button
	No   button
}

func (v *View) add(blocks ...any) { v.Blocks = append(v.Blocks, blocks...) }

// View describes the open page.
func (a *Console) View() View {
	a.mu.Lock()
	defer a.mu.Unlock()
	h := a.d.health
	v := View{Route: a.route, Host: h.Name, Cluster: a.d.cluster.Name, Notice: a.notice, Status: theme.Badge{Text: h.Status, Tone: theme.Success}}
	switch {
	case a.d.offline != nil:
		v.Status = theme.Badge{Text: "no answer", Tone: theme.Danger}
	case !a.d.loaded:
		v.Status = theme.Badge{Text: "connecting", Busy: true}
	case h.Status != "online":
		v.Status.Tone, v.Status.Busy = theme.Warning, a.connecting()
	}
	page := strings.Split(a.route, "/")
	v.Tabs = a.tabs(page[0])
	if a.confirm != nil {
		yes := *a.confirm
		yes.Confirm = ""
		v.Dialog = &Dialog{Text: a.confirm.Confirm, Yes: yes, No: button{Key: "no", Label: "Cancel"}}
	}
	if a.d.offline != nil {
		v.add(notice.Notice{Tone: theme.Danger, Title: "The daemon does not answer", Text: explain(a.d.offline) + "\nRetrying every few seconds."})
	}
	if !a.d.loaded {
		v.Title = "Connecting"
		return v
	}
	joined := h.ClusterID != ""
	if joined && a.d.offline == nil {
		a.unreachable(&v)
	}
	switch {
	case page[0] == "network":
		a.networkPage(&v)
	case !joined:
		a.welcomePage(&v)
	case page[0] == "hosts" && len(page) == 3 && page[2] == "logs":
		a.hostLogPage(&v, page[1])
	case page[0] == "hosts" && len(page) > 1:
		a.hostPage(&v, page[1])
	case page[0] == "hosts":
		a.hostsPage(&v)
	case page[0] == "configurations" && len(page) > 1 && page[1] == "new":
		a.newConfigurationPage(&v)
	case page[0] == "configurations" && len(page) > 3:
		a.filesPage(&v, page[1], page[2])
	case page[0] == "configurations" && len(page) > 1:
		a.configurationPage(&v, page[1], len(page) > 2)
	case page[0] == "configurations":
		a.configurationsPage(&v)
	case page[0] == "sources":
		a.sourcesPage(&v)
	case page[0] == "tasks" && len(page) > 1:
		a.taskPage(&v)
	case page[0] == "tasks":
		a.tasksPage(&v)
	case page[0] == "cluster":
		a.clusterPage(&v)
	default:
		a.overviewPage(&v)
	}
	return v
}

func (a *Console) tabs(active string) []Tab {
	if a.d.health.ClusterID == "" {
		return []Tab{{Label: "Setup", Active: active != "network"}, {Label: "Network", To: "network", Active: active == "network"}}
	}
	reviews := 0
	for _, t := range a.d.tasks {
		if t.Status == records.ManualReview {
			reviews++
		}
	}
	out := []Tab{{Label: "Overview"}, {Label: "Hosts", To: "hosts", Count: len(a.pending())}, {Label: "Configurations", To: "configurations"},
		{Label: "Sources", To: "sources"}, {Label: "Tasks", To: "tasks", Count: reviews}, {Label: "Cluster", To: "cluster"}, {Label: "Network", To: "network"}}
	for i := range out {
		out[i].Active = out[i].To == active
	}
	return out
}

// pending are the nodes that ask to join.
func (a *Console) pending() (out []records.Enrollment) {
	for _, e := range a.d.enrollments {
		if e.Status == records.EnrollmentPending && e.Decision == nil {
			out = append(out, e)
		}
	}
	return
}

func parent(label, to string) *button { b := link(label, to); return &b }

func ago(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := time.Since(t)
	if d < 5*time.Second {
		return "now"
	}
	return since(d) + " ago"
}

func short(sha string) string { return sha[:min(12, len(sha))] }

func words(s string) string { return strings.ReplaceAll(s, "-", " ") }

func title(s string) string {
	s = words(s)
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// latest sorts versions newest first.
func latest(versions []int) []int {
	out := slices.Clone(versions)
	slices.Sort(out)
	slices.Reverse(out)
	return out
}
