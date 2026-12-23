// Package console is the application behind both interfaces. It loads data,
// keeps drafts, runs actions and describes every page with the shared
// components. The terminal and the browser only draw what View returns.
package console

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"nixmox/internal/client"
	"nixmox/internal/records"
	"nixmox/internal/ui/components/notice"
	"nixmox/internal/ui/components/theme"
	"nixmox/internal/wire"
)

type Console struct {
	c       *client.Client
	ctx     context.Context
	changed func()

	mu      sync.Mutex
	d       data
	route   string
	back    []string
	live    live
	stop    context.CancelFunc // ends what the open page follows
	drafts  map[string]map[string]any
	working map[string]bool
	notice  *notice.Notice
	confirm *button
	dirty   map[string]bool
	wake    chan struct{}
}

// data is the last known state of the cluster.
type data struct {
	loaded         bool
	offline        error // the daemon does not answer
	health         wire.Health
	lost           time.Time // since when the cluster cannot be reached
	cluster        records.Cluster
	quorum         wire.Quorum
	hosts          []wire.HostView
	tasks          []records.Task
	repos          []wire.RepoView
	recipes        []records.Recipe
	configurations []records.Configuration
	installers     []records.InstallerDef
	methods        wire.InstallMethods
	enrollments    []records.Enrollment
	discoveries    []records.Discovery
	removals       []records.Removal
	cache          records.CacheInfo
}

// New starts loading data. changed is called whenever View would differ; it must
// not call the console directly.
func New(ctx context.Context, c *client.Client, changed func()) *Console {
	a := &Console{c: c, ctx: ctx, changed: changed, drafts: map[string]map[string]any{}, working: map[string]bool{}, dirty: map[string]bool{}, wake: make(chan struct{}, 1)}
	go a.poll()
	go a.follow()
	go a.reload()
	return a
}

func (a *Console) update(fn func()) {
	a.mu.Lock()
	fn()
	a.mu.Unlock()
	a.changed()
}

// ---- data ----

func fetch[T any](a *Console, target func(*data) *T, get func(context.Context) (T, error)) func(context.Context) error {
	return func(ctx context.Context) error {
		v, err := get(ctx)
		if err != nil {
			return err
		}
		a.update(func() { *target(&a.d) = v })
		return nil
	}
}

func (a *Console) loaders() map[string]func(context.Context) error {
	hosts := fetch(a, func(d *data) *[]wire.HostView { return &d.hosts }, a.c.Hosts)
	repos := fetch(a, func(d *data) *[]wire.RepoView { return &d.repos }, a.c.Repos)
	return map[string]func(context.Context) error{
		"cluster":        fetch(a, func(d *data) *records.Cluster { return &d.cluster }, a.c.Cluster),
		"quorum":         fetch(a, func(d *data) *wire.Quorum { return &d.quorum }, a.c.Quorum),
		"methods":        fetch(a, func(d *data) *wire.InstallMethods { return &d.methods }, a.c.InstallMethods),
		"cache":          fetch(a, func(d *data) *records.CacheInfo { return &d.cache }, a.c.Cache),
		"members":        hosts,
		"hosts":          hosts,
		"repos":          repos,
		"repo-status":    repos,
		"tasks":          fetch(a, func(d *data) *[]records.Task { return &d.tasks }, func(ctx context.Context) ([]records.Task, error) { return a.c.Tasks(ctx, client.TaskFilter{}) }),
		"recipes":        fetch(a, func(d *data) *[]records.Recipe { return &d.recipes }, a.c.Recipes),
		"configurations": fetch(a, func(d *data) *[]records.Configuration { return &d.configurations }, a.c.Configurations),
		"installers":     fetch(a, func(d *data) *[]records.InstallerDef { return &d.installers }, a.c.Installers),
		"enrollments":    fetch(a, func(d *data) *[]records.Enrollment { return &d.enrollments }, a.c.Enrollments),
		"discovery":      fetch(a, func(d *data) *[]records.Discovery { return &d.discoveries }, a.c.Discoveries),
		"removals":       fetch(a, func(d *data) *[]records.Removal { return &d.removals }, a.c.Removals),
	}
}

func (a *Console) mark(names ...string) {
	a.mu.Lock()
	for _, n := range names {
		a.dirty[n] = true
	}
	a.mu.Unlock()
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// reload fetches what changed. Changes come in bursts, so it waits a moment.
func (a *Console) reload() {
	loaders := a.loaders()
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-a.wake:
		}
		time.Sleep(150 * time.Millisecond)
		a.mu.Lock()
		names := a.dirty
		a.dirty = map[string]bool{}
		if names["hosts"] {
			delete(names, "members")
		}
		if names["repos"] {
			delete(names, "repo-status")
		}
		a.mu.Unlock()
		var wg sync.WaitGroup
		for n := range names {
			if load := loaders[n]; load != nil {
				wg.Go(func() {
					ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
					defer cancel()
					if load(ctx) != nil {
						// Health shows why data is old. A cluster that just started answers soon.
						a.retry(n)
					}
				})
			}
		}
		wg.Wait()
	}
}

func (a *Console) retry(name string) {
	time.AfterFunc(2*time.Second, func() {
		a.mu.Lock()
		joined := a.d.offline == nil && a.d.health.ClusterID != ""
		a.mu.Unlock()
		if joined && a.ctx.Err() == nil {
			a.mark(name)
		}
	})
}

func (a *Console) all() (out []string) {
	for n := range a.loaders() {
		if n != "members" && n != "repo-status" {
			out = append(out, n)
		}
	}
	return
}

// poll watches the daemon itself, and what has no change events.
func (a *Console) poll() {
	last := wire.Health{}
	for n := 0; ; n++ {
		ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
		h, err := a.c.Health(ctx)
		cancel()
		if a.ctx.Err() != nil {
			return
		}
		a.update(func() {
			a.d.offline = err
			if err == nil {
				if h.ClusterID != a.d.health.ClusterID {
					a.d = data{health: h}
				}
				a.d.health, a.d.loaded = h, true
				if h.Checks["cluster"].Status != "unhealthy" {
					a.d.lost = time.Time{}
				} else if a.d.lost.IsZero() {
					a.d.lost = time.Now()
				}
			}
		})
		switch {
		case err != nil:
		case h.ClusterID == "":
			a.mark("discovery", "enrollments")
		case h.ClusterID != last.ClusterID || h.Status != last.Status || n%12 == 0:
			a.mark(a.all()...)
		default:
			a.mark("quorum")
		}
		if err == nil {
			last = h
		}
		wait := 5 * time.Second
		if err != nil || h.Status != "online" {
			wait = time.Second
		}
		select {
		case <-a.ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// follow learns about changed records. It is refused outside of a cluster.
func (a *Console) follow() {
	for a.ctx.Err() == nil {
		_ = a.c.FollowChanges(a.ctx, func(ch wire.Change) {
			a.mark(ch.Bucket)
			a.mu.Lock()
			id := a.live.configuration
			a.mu.Unlock()
			if ch.Bucket == "configurations" && id != "" && strings.HasPrefix(ch.Key, id+".") {
				go a.loadForm(a.ctx, id)
			}
		})
		select {
		case <-a.ctx.Done():
		case <-time.After(3 * time.Second):
		}
	}
}

// ---- navigation and actions ----

// Go opens a page.
func (a *Console) Go(route string) {
	route = strings.Trim(route, "/")
	a.mu.Lock()
	if route == a.route {
		a.mu.Unlock()
		return
	}
	a.back = append(a.back, a.route)
	a.open(route)
	a.mu.Unlock()
	a.changed()
}

func (a *Console) open(route string) {
	if a.stop != nil {
		a.stop()
	}
	a.route, a.notice, a.confirm = route, nil, nil
	ctx, cancel := context.WithCancel(a.ctx)
	a.stop = cancel
	a.live = live{}
	a.enter(ctx, strings.Split(route, "/"))
}

// Back returns to the page before.
func (a *Console) Back() {
	a.mu.Lock()
	route := ""
	if n := len(a.back); n > 0 {
		route, a.back = a.back[n-1], a.back[:n-1]
	} else if i := strings.LastIndex(a.route, "/"); i > 0 {
		route = a.route[:i]
	}
	if route != a.route {
		a.open(route)
	}
	a.mu.Unlock()
	a.changed()
}

func (a *Console) Route() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.route
}

// Press uses a button: it asks for confirmation, opens a page or runs.
func (a *Console) Press(b button) {
	switch {
	case !b.Usable():
	case b.Confirm != "":
		a.update(func() { a.confirm = &b })
	default:
		a.run(b)
	}
}

func (a *Console) Dismiss() { a.update(func() { a.confirm, a.notice = nil, nil }) }

func (a *Console) run(b button) {
	if b.Run == nil {
		a.Go(b.To)
		return
	}
	a.mu.Lock()
	if a.working[b.Key] {
		a.mu.Unlock()
		return
	}
	a.working[b.Key] = true
	a.notice, a.confirm = nil, nil
	from := a.route
	a.mu.Unlock()
	a.changed()
	go func() {
		page, err := b.Run(a.ctx)
		a.update(func() {
			delete(a.working, b.Key)
			if err != nil && a.ctx.Err() == nil {
				a.notice = &notice.Notice{Tone: theme.Danger, Title: b.Label + " failed", Text: explain(err)}
			}
		})
		if err == nil && page != "" && a.Route() == from {
			a.Go(page)
		}
	}()
}

func explain(err error) string {
	var refused interface{ Error() string }
	if errors.As(err, &refused) {
		if text, _, ok := strings.Cut(err.Error(), " (HTTP "); ok {
			return text
		}
	}
	return err.Error()
}

// action builds a button that runs something. The key tells buttons with the same
// label apart.
func (a *Console) action(key, label string, run func(context.Context) (string, error)) button {
	key = a.route + "|" + key + "|" + label
	return button{Key: key, Label: label, Run: run, Busy: a.working[key]}
}

func link(label, to string) button {
	return button{Key: "to:" + to, Label: label, To: to}
}

func danger(b button, question string) button {
	b.Tone, b.Confirm = theme.Danger, question
	return b
}

func primary(b button) button { b.Tone = theme.Accent; return b }

// start runs a request that answers with a task and opens that task.
func start(run func(context.Context) (records.Task, error)) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		t, err := run(ctx)
		return "tasks/" + t.ID, err
	}
}

// then runs a request that answers with an error only.
func then(page string, run func(context.Context) error) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) { return page, run(ctx) }
}

// Set changes a draft.
func (a *Console) Set(form, field string, value any) {
	a.update(func() {
		if a.drafts[form] == nil {
			a.drafts[form] = map[string]any{}
		}
		a.drafts[form][field] = value
	})
}

// ---- lookups; callers hold the lock ----

func (a *Console) host(id string) *wire.HostView {
	if i := slices.IndexFunc(a.d.hosts, func(h wire.HostView) bool { return h.NodeID == id }); i >= 0 {
		return &a.d.hosts[i]
	}
	return nil
}

func (a *Console) hostName(id string) string {
	if h := a.host(id); h != nil {
		return h.Name
	}
	return id
}

func (a *Console) configuration(id string) *records.Configuration {
	if i := slices.IndexFunc(a.d.configurations, func(c records.Configuration) bool { return c.ID == id }); i >= 0 {
		return &a.d.configurations[i]
	}
	return nil
}
