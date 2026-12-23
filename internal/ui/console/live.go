package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"nixmox/internal/client"
	"nixmox/internal/records"
	"nixmox/internal/ui/components/logview"
	"nixmox/internal/ui/components/meter"
	"nixmox/internal/ui/components/progressbar"
	"nixmox/internal/wire"
)

// live is what the open page follows. It starts empty on every page.
type live struct {
	log      []logview.Line
	task     *records.Task
	progress *records.Progress
	output   *records.Output

	configuration string // id of the open configuration
	form          *wire.ConfigurationForm
	rendered      *records.Rendered

	disks  []records.Disk
	checks *records.CheckResult
	wifi   *wire.WifiListing
	seed   string
	err    error

	samples samples
}

// enter starts what a page follows. The caller holds the lock.
func (a *Console) enter(ctx context.Context, p []string) {
	current := func(fn func()) { // ignores late answers for a page that was left
		a.update(func() {
			if ctx.Err() == nil {
				fn()
			}
		})
	}
	// Bursts of log lines are shown together.
	log := func(follow func(context.Context, string, func(records.LogEntry)) error, id string) {
		entries := make(chan records.LogEntry, 256)
		go func() {
			defer close(entries)
			_ = follow(ctx, id, func(e records.LogEntry) {
				select {
				case entries <- e:
				case <-ctx.Done():
				}
			})
		}()
		go func() {
			for e := range entries {
				batch := []records.LogEntry{e}
				for time.Sleep(50 * time.Millisecond); len(entries) > 0; {
					batch = append(batch, <-entries)
				}
				current(func() {
					for _, e := range batch {
						a.live.log = logview.Add(a.live.log, e)
					}
				})
			}
		}()
	}
	switch {
	case p[0] == "tasks" && len(p) == 2:
		log(a.c.FollowTaskLogs, p[1])
		go func() {
			output := ""
			_, err := a.c.WatchTask(ctx, p[1], func(t records.Task) error {
				current(func() { a.live.task = &t })
				if n := len(t.Links.Outputs); n > 0 && t.Links.Outputs[n-1].ID != output {
					if o, err := a.c.Output(ctx, t.ID, t.Links.Outputs[n-1].ID); err == nil {
						output = o.ID
						current(func() { a.live.output = &o })
					}
				}
				return nil
			}, func(p records.Progress) { current(func() { a.live.progress = &p }) })
			if err != nil {
				current(func() { a.live.err = err })
			}
		}()
	case p[0] == "hosts" && len(p) == 2:
		go func() {
			_ = a.c.FollowMetrics(ctx, p[1], func(raw []byte) error {
				current(func() { a.live.samples.add(raw) })
				return nil
			})
		}()
	case p[0] == "hosts" && len(p) == 3 && p[2] == "logs":
		log(a.c.FollowHostLogs, p[1])
	case p[0] == "configurations" && len(p) >= 2 && p[1] != "new":
		a.live.configuration = p[1]
		ref := records.VersionRef{ID: p[1]}
		if len(p) > 2 {
			ref.Version, _ = strconv.Atoi(p[2])
		}
		go func() {
			if len(p) > 3 {
				r, err := a.c.Render(ctx, ref)
				current(func() { a.live.rendered, a.live.err = &r, err })
				return
			}
			f, err := a.c.Configuration(ctx, ref)
			current(func() {
				a.live.err = err
				if err == nil {
					a.live.form = &f
				}
			})
		}()
	case p[0] == "network":
		go func() {
			for ctx.Err() == nil {
				w, err := a.c.Wifi(ctx)
				current(func() { a.live.wifi, a.live.err = &w, err })
				select {
				case <-ctx.Done():
				case <-time.After(10 * time.Second):
				}
			}
		}()
	}
}

// loadForm shows the newest version of the open configuration.
func (a *Console) loadForm(ctx context.Context, id string) {
	f, err := a.c.Configuration(ctx, records.VersionRef{ID: id})
	if err != nil {
		return
	}
	a.update(func() {
		if a.live.configuration == id && a.route == "configurations/"+id {
			a.live.form = &f
		}
	})
}

// finished waits for a task and decodes its result.
func finished[T any](ctx context.Context, c *client.Client, t records.Task, err error) (T, error) {
	var out T
	if err != nil {
		return out, err
	}
	if t, err = c.WatchTask(ctx, t.ID, nil, nil); err != nil {
		return out, err
	}
	if t.Status != records.Succeeded {
		if t.Error != nil {
			return out, errors.New(t.Error.Message)
		}
		return out, fmt.Errorf("the task was %s", t.Status)
	}
	return out, json.Unmarshal(t.Result, &out)
}

// ---- measurements ----

type point struct {
	attrs map[string]string
	value float64
}

// samples keeps the last OTLP values of a host and a short history.
type samples struct {
	last    map[string][]point
	at      time.Time
	rates   map[string]float64
	history map[string][]float64
}

const keepHistory = 90 // three minutes

func (s *samples) add(raw []byte) {
	var in struct {
		ResourceMetrics []struct {
			ScopeMetrics []struct {
				Metrics []struct {
					Name       string `json:"name"`
					Gauge, Sum *struct{ DataPoints []otlpPoint }
				} `json:"metrics"`
			} `json:"scopeMetrics"`
		} `json:"resourceMetrics"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return
	}
	if s.last == nil {
		s.last, s.rates, s.history = map[string][]point{}, map[string]float64{}, map[string][]float64{}
	}
	before := map[string]float64{}
	for _, n := range counters {
		before[n.key] = s.sum(n.metric, n.attr, n.value)
	}
	_, had := s.last["system.network.io"]
	fast := false
	for _, r := range in.ResourceMetrics {
		for _, sm := range r.ScopeMetrics {
			for _, m := range sm.Metrics {
				var points []otlpPoint
				if m.Gauge != nil {
					points = m.Gauge.DataPoints
				} else if m.Sum != nil {
					points = m.Sum.DataPoints
				}
				list := make([]point, 0, len(points))
				for _, p := range points {
					list = append(list, p.point())
				}
				s.last[m.Name] = list
				fast = fast || m.Name == "system.cpu.utilization"
			}
		}
	}
	if !fast {
		return
	}
	now := time.Now()
	for _, n := range counters {
		if delta := s.sum(n.metric, n.attr, n.value) - before[n.key]; had && delta >= 0 {
			s.rates[n.key] = delta / max(now.Sub(s.at).Seconds(), 0.5)
		}
	}
	s.at = now
	push := func(name string, v float64) {
		h := append(s.history[name], v)
		s.history[name] = slices.Clone(h[max(0, len(h)-keepHistory):])
	}
	push("cpu", s.cpu())
	push("memory", s.memory())
	push("network", s.rates["receive"]+s.rates["transmit"])
	push("disk", s.rates["read"]+s.rates["write"])
}

var counters = []struct{ key, metric, attr, value string }{
	{"receive", "system.network.io", "network.io.direction", "receive"},
	{"transmit", "system.network.io", "network.io.direction", "transmit"},
	{"read", "system.disk.io", "disk.io.direction", "read"},
	{"write", "system.disk.io", "disk.io.direction", "write"},
}

type otlpPoint struct {
	Attributes []struct {
		Key   string         `json:"key"`
		Value map[string]any `json:"value"`
	} `json:"attributes"`
	AsInt    any      `json:"asInt"`
	AsDouble *float64 `json:"asDouble"`
}

func (p otlpPoint) point() point {
	out := point{attrs: map[string]string{}}
	for _, a := range p.Attributes {
		for _, v := range a.Value {
			out.attrs[a.Key] = fmt.Sprint(v)
		}
	}
	if p.AsDouble != nil {
		out.value = *p.AsDouble
	} else if p.AsInt != nil { // JSON carries 64-bit integers as text
		out.value, _ = strconv.ParseFloat(fmt.Sprint(p.AsInt), 64)
	}
	return out
}

// sum adds the points whose attribute has a value. An empty attribute matches all.
func (s samples) sum(metric, attr, value string) (total float64) {
	for _, p := range s.last[metric] {
		if attr == "" || p.attrs[attr] == value {
			total += p.value
		}
	}
	return
}

func (s samples) cpu() float64 {
	n := len(s.last["system.cpu.utilization"])
	if n == 0 {
		return 0
	}
	return s.sum("system.cpu.utilization", "", "") / float64(n)
}

func (s samples) memory() float64 {
	used, free := s.sum("system.memory.usage", "system.memory.state", "used"), s.sum("system.memory.usage", "system.memory.state", "available")
	if used+free == 0 {
		return 0
	}
	return used / (used + free)
}

func (s samples) attr(metric, name string) string {
	if p := s.last[metric]; len(p) > 0 {
		return p[0].attrs[name]
	}
	return ""
}

func percent(v float64) string { return fmt.Sprintf("%.0f%%", v*100) }

func (s samples) meters() meter.Meters {
	out := meter.Meters{Title: "Live", Empty: "Waiting for measurements…"}
	if s.at.IsZero() {
		return out
	}
	add := func(name, value, detail string, used float64, history string) {
		out.Items = append(out.Items, meter.Meter{Name: name, Value: value, Detail: detail, Used: used, History: s.history[history]})
	}
	bytes := progressbar.Bytes
	cores := ""
	if n := s.sum("system.cpu.logical.count", "", ""); n > 0 {
		cores = fmt.Sprintf("%.0f threads, %s", n, s.attr("system.cpu.logical.count", "cpu.model.name"))
	}
	add("CPU", percent(s.cpu()), cores, s.cpu(), "cpu")
	used := s.sum("system.memory.usage", "system.memory.state", "used")
	add("Memory", percent(s.memory()), fmt.Sprintf("%s of %s", bytes(used), bytes(max(s.sum("system.memory.limit", "", ""), used))), s.memory(), "memory")
	rate := func(a, b string) string { return bytes(s.rates[a]+s.rates[b]) + "/s" }
	add("Network", rate("receive", "transmit"), fmt.Sprintf("%s/s in, %s/s out", bytes(s.rates["receive"]), bytes(s.rates["transmit"])), -1, "network")
	add("Disk activity", rate("read", "write"), fmt.Sprintf("%s/s read, %s/s written", bytes(s.rates["read"]), bytes(s.rates["write"])), -1, "disk")
	free := map[string]float64{}
	for _, p := range s.last["system.filesystem.free"] {
		free[p.attrs["mountpoint"]] = p.value
	}
	limits := s.last["system.filesystem.limit"]
	for _, p := range limits {
		if m := p.attrs["mountpoint"]; p.value > 0 {
			u := 1 - free[m]/p.value
			add(m, percent(u), fmt.Sprintf("%s free of %s", bytes(free[m]), bytes(p.value)), u, "")
		}
	}
	return out
}

func (s samples) facts(server func(string) string) (out [][2]string) {
	if up := s.sum("system.uptime", "", ""); up > 0 {
		out = append(out, [2]string{"uptime", since(time.Duration(up) * time.Second)})
	}
	for _, name := range slices.Sorted(maps.Keys(s.latency())) {
		out = append(out, [2]string{"latency to " + server(name), fmt.Sprintf("%.1f ms", s.latency()[name])})
	}
	if kind := strings.TrimSpace(s.attr("system.memory.limit", "memory.type") + " " + s.attr("system.memory.limit", "memory.speed")); kind != "" {
		out = append(out, [2]string{"memory module", kind})
	}
	return
}

func (s samples) latency() map[string]float64 {
	out := map[string]float64{}
	for _, p := range s.last["nixmox.network.latency"] {
		if !math.IsNaN(p.value) {
			out[p.attrs["server"]] = p.value
		}
	}
	return out
}

func since(d time.Duration) string {
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%d days", int(d.Hours()/24))
	case d >= time.Hour:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	case d >= time.Minute:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%ds", int(max(d, 0).Seconds()))
}
