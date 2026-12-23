package console

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"time"

	"nixmox/internal/records"
	"nixmox/internal/ui/components/diff"
	"nixmox/internal/ui/components/facts"
	"nixmox/internal/ui/components/list"
	"nixmox/internal/ui/components/logview"
	"nixmox/internal/ui/components/notice"
	"nixmox/internal/ui/components/progressbar"
	"nixmox/internal/ui/components/theme"
)

func sorted[K cmp.Ordered, V any](m map[K]V) []K { return slices.Sorted(maps.Keys(m)) }

func taskBadge(s records.TaskStatus) theme.Badge {
	b := theme.Badge{Text: words(string(s))}
	switch s {
	case records.Running:
		b.Tone, b.Busy = theme.Running, true
	case records.Queued:
		b.Tone = theme.Muted
	case records.ManualReview:
		b.Text, b.Tone = "review", theme.Accent
	case records.Succeeded:
		b.Tone = theme.Success
	case records.Failed, records.Unknown:
		b.Tone = theme.Danger
	default:
		b.Tone = theme.Warning
	}
	return b
}

func (a *Console) taskItem(t records.Task) list.Item {
	it := list.Item{Title: title(t.Type), Badges: []theme.Badge{taskBadge(t.Status)}, To: "tasks/" + t.ID, Detail: ago(t.CreatedAt)}
	if t.HostID != "" {
		it.Title += " on " + a.hostName(t.HostID)
	}
	if t.Error != nil {
		it.Detail += " · " + first(t.Error.Message)
	}
	return it
}

func (a *Console) tasksPage(v *View) {
	v.Title = "Tasks"
	f := a.form("tasks", "").choose("host", "Host", "", a.hostOptions("All hosts"), "").
		check("quiet", "Show observations and checks", "")
	v.add(f.Form)
	out := list.List{Empty: "No tasks."}
	host, all := f.value("host"), a.current(f.ID, f.defaults).yes("quiet")
	for _, t := range a.d.tasks {
		if (host == "" || t.HostID == host) && (all || !quiet(t)) && len(out.Items) < 100 {
			out.Items = append(out.Items, a.taskItem(t))
		}
	}
	v.add(out)
}

func (a *Console) taskPage(v *View) {
	v.Parent = parent("Tasks", "tasks")
	t := a.live.task
	if t == nil {
		v.Title = "Task"
		if a.live.err != nil {
			v.add(notice.Notice{Tone: theme.Danger, Title: "Not available", Text: explain(a.live.err)})
		}
		return
	}
	v.Title, v.Badges = title(t.Type), []theme.Badge{taskBadge(t.Status)}
	if t.Error != nil {
		v.add(notice.Notice{Tone: theme.Danger, Title: "This task " + string(t.Status), Text: t.Error.Message})
	}
	if p := a.live.progress; p != nil && t.Status == records.Running {
		v.add(progressbar.OfTask(*p))
	}
	if o := a.live.output; o != nil {
		d := diff.Of(*o)
		if t.Status == records.ManualReview && t.Review != nil && t.Review.OutputID == o.ID {
			d.Buttons = buttons(primary(a.action("approve", "Approve and activate", then("", func(ctx context.Context) error { return a.c.Approve(ctx, t.ID, o.ID) }))),
				a.action("approve", "Cancel deployment", then("", func(ctx context.Context) error { return a.c.Cancel(ctx, t.ID) })))
		}
		v.add(d)
	}
	about := facts.Facts{Title: "Task"}
	if t.HostID != "" {
		about.Items = append(about.Items, facts.Fact{Name: "host", Value: a.hostName(t.HostID), To: "hosts/" + t.HostID})
	}
	about.Add("started", ago(t.CreatedAt))
	if t.StartedAt != nil {
		end := time.Now()
		if t.FinishedAt != nil {
			end = *t.FinishedAt
		}
		about.Add("duration", since(end.Sub(*t.StartedAt)))
	}
	var result map[string]any
	if json.Unmarshal(t.Result, &result) == nil {
		for _, k := range sorted(result) {
			if s, ok := result[k].(string); ok {
				about.Add(k, s)
			}
		}
	}
	if p := t.Links.ParentTaskID; p != "" {
		about.Items = append(about.Items, facts.Fact{Name: "part of", Value: p, To: "tasks/" + p})
	}
	v.add(about)
	children := list.List{Title: "Steps in other tasks"}
	for _, l := range t.Links.ChildTasks {
		it := list.Item{Title: title(l.Role), To: "tasks/" + l.TaskID}
		if i := slices.IndexFunc(a.d.tasks, func(x records.Task) bool { return x.ID == l.TaskID }); i >= 0 {
			it = a.taskItem(a.d.tasks[i])
		}
		children.Items = append(children.Items, it)
	}
	if len(children.Items) > 0 {
		v.add(children)
	}
	if !t.Status.Done() {
		if t.Status != records.ManualReview {
			v.add(row(danger(a.action("task", "Cancel task", then("", func(ctx context.Context) error { return a.c.Cancel(ctx, t.ID) })), "Cancel this task?")))
		}
	} else if t.Status != records.Succeeded {
		v.add(row(a.action("task", "Run again", start(func(ctx context.Context) (records.Task, error) { return a.c.Retry(ctx, t.ID) }))))
	}
	v.add(logview.Log{Title: "Log", Lines: a.live.log, Empty: "No output yet."})
}
