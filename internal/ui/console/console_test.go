package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"nixmox/internal/client"
	"nixmox/internal/records"
	"nixmox/internal/ui/components/form"
	"nixmox/internal/ui/components/list"
	"nixmox/internal/wire"
)

// daemon answers with fixed records and remembers what was sent.
type daemon struct {
	mu   sync.Mutex
	data map[string]any
	sent []string
}

func (d *daemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if r.Method != http.MethodGet {
		var body any
		_ = json.NewDecoder(r.Body).Decode(&body)
		text, _ := json.Marshal(body)
		d.sent = append(d.sent, r.Method+" "+r.URL.Path+" "+string(text))
		_ = json.NewEncoder(w).Encode(records.Task{ID: "h1.t9"})
		return
	}
	v, ok := d.data[r.URL.Path]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		v = map[string]string{"error": "no such record"}
	}
	_ = json.NewEncoder(w).Encode(v)
}

func open(t *testing.T, d *daemon) *Console {
	s := httptest.NewServer(d)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); s.Close() })
	return New(ctx, client.New(s.URL), func() {})
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("never happened: " + what)
}

func find(v View, label string) (out button, ok bool) {
	look := func(bs []button) {
		for _, b := range bs {
			if b.Label == label {
				out, ok = b, true
			}
		}
	}
	for _, b := range v.Blocks {
		switch b := b.(type) {
		case form.Form:
			look(b.Buttons)
		case list.List:
			look(b.Buttons)
			for _, it := range b.Items {
				look(it.Buttons)
			}
		}
	}
	return
}

func TestUnjoinedNodeCreatesCluster(t *testing.T) {
	d := &daemon{data: map[string]any{"/health": wire.Health{Name: "cedar", Status: "online"}}}
	a := open(t, d)
	eventually(t, "setup page", func() bool { _, ok := find(a.View(), "Create cluster"); return ok })
	a.Set("create", "name", "home")
	b, _ := find(a.View(), "Create cluster")
	a.Press(b)
	eventually(t, "request", func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return len(d.sent) == 1 && d.sent[0] == `POST /cluster {"name":"home"}`
	})
}

func TestInstallAsksFirst(t *testing.T) {
	host := wire.HostView{Online: true}
	host.NodeID, host.Name, host.Status, host.Environment = "h1", "cedar", records.Stable, records.Installer
	c := records.Configuration{Name: "desk", CanRender: true}
	c.ID, c.Version = "c1", 4
	d := &daemon{data: map[string]any{
		"/health":         wire.Health{Name: "cedar", Status: "online", ClusterID: "k", NodeID: "h1"},
		"/hosts":          wire.Page[wire.HostView]{Items: []wire.HostView{host}},
		"/configurations": wire.Page[records.Configuration]{Items: []records.Configuration{c}},
	}}
	a := open(t, d)
	a.Go("hosts/h1")
	const label = "Erase disks and install"
	eventually(t, "install form", func() bool { _, ok := find(a.View(), label); return ok && len(a.View().Blocks) > 3 })
	eventually(t, "configurations", func() bool {
		for _, b := range a.View().Blocks {
			if f, ok := b.(form.Form); ok && f.Title == "Install" {
				return len(f.Fields[0].Options) == 1
			}
		}
		return false
	})
	a.Set("install:h1", "configuration", "c1")
	b, _ := find(a.View(), label)
	a.Press(b)
	v := a.View()
	if v.Dialog == nil || !strings.Contains(v.Dialog.Text, "cedar") {
		t.Fatalf("no question before erasing disks: %+v", v.Dialog)
	}
	a.Dismiss()
	if a.View().Dialog != nil || len(d.sent) != 0 {
		t.Fatal("dismissing did something")
	}
	a.Press(b)
	a.Press(a.View().Dialog.Yes)
	eventually(t, "task page", func() bool { return a.Route() == "tasks/h1.t9" })
	if len(d.sent) != 1 || !strings.Contains(d.sent[0], `"version":4`) || !strings.HasPrefix(d.sent[0], "POST /hosts/h1/install ") {
		t.Fatalf("sent %q", d.sent)
	}
}

// Every page must draw with no data, because data arrives after the page.
func TestPagesWithoutData(t *testing.T) {
	a := open(t, &daemon{data: map[string]any{"/health": wire.Health{Name: "cedar", Status: "online", ClusterID: "k", NodeID: "h1"}}})
	for _, r := range []string{"", "hosts", "hosts/x", "hosts/x/logs", "configurations", "configurations/new", "configurations/x", "configurations/x/1", "configurations/x/1/files", "sources", "tasks", "tasks/x", "cluster", "network"} {
		a.Go(r)
		eventually(t, "title of "+r, func() bool { v := a.View(); return v.Title != "" && v.Title != "Connecting" })
	}
}
