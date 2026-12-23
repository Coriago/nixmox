// Package client is the typed HTTP client shared by the CLI, the terminal UI and
// the browser UI.
package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"nixmox/internal/httpx"
	"nixmox/internal/records"
	"nixmox/internal/wire"
)

type Client struct {
	Endpoint string
	http     *http.Client
	stream   *http.Client
}

// New connects to a daemon. An empty endpoint means same origin (browser only).
func New(endpoint string) *Client {
	return &Client{Endpoint: strings.TrimRight(endpoint, "/"), http: &http.Client{Timeout: 3 * time.Minute}, stream: &http.Client{}}
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	return httpx.Do(ctx, c.http, method, c.Endpoint+path, in, out)
}

// Get and Send are the untyped access used by simple commands.
func (c *Client) Get(ctx context.Context, path string, out any) error {
	return c.do(ctx, http.MethodGet, path, nil, out)
}
func (c *Client) Send(ctx context.Context, method, path string, in, out any) error {
	return c.do(ctx, method, path, in, out)
}

func one[T any](ctx context.Context, c *Client, path string) (T, error) {
	var v T
	err := c.Get(ctx, path, &v)
	return v, err
}

// all follows every page of a list.
func all[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	out := []T{}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	next := ""
	for {
		p, err := one[wire.Page[T]](ctx, c, path+next)
		if err != nil {
			return nil, err
		}
		out = append(out, p.Items...)
		if p.Next == "" {
			return out, nil
		}
		next = sep + "cursor=" + url.QueryEscape(p.Next)
	}
}

func seg(s string) string { return url.PathEscape(s) }

func (c *Client) Health(ctx context.Context) (wire.Health, error) {
	return one[wire.Health](ctx, c, "/health")
}
func (c *Client) Cluster(ctx context.Context) (records.Cluster, error) {
	return one[records.Cluster](ctx, c, "/cluster")
}
func (c *Client) Quorum(ctx context.Context) (wire.Quorum, error) {
	return one[wire.Quorum](ctx, c, "/cluster/quorum")
}
func (c *Client) Hosts(ctx context.Context) ([]wire.HostView, error) {
	return all[wire.HostView](ctx, c, "/hosts")
}
func (c *Client) Host(ctx context.Context, id string) (wire.HostView, error) {
	return one[wire.HostView](ctx, c, "/hosts/"+seg(id))
}
func (c *Client) Removals(ctx context.Context) ([]records.Removal, error) {
	return all[records.Removal](ctx, c, "/removals")
}
func (c *Client) Discoveries(ctx context.Context) ([]records.Discovery, error) {
	return all[records.Discovery](ctx, c, "/discovery")
}
func (c *Client) Enrollments(ctx context.Context) ([]records.Enrollment, error) {
	return all[records.Enrollment](ctx, c, "/enrollment")
}
func (c *Client) Enrollment(ctx context.Context, id string) (records.Enrollment, error) {
	return one[records.Enrollment](ctx, c, "/enrollment/"+seg(id))
}
func (c *Client) Repos(ctx context.Context) ([]wire.RepoView, error) {
	return all[wire.RepoView](ctx, c, "/repos")
}
func (c *Client) Recipes(ctx context.Context) ([]records.Recipe, error) {
	return all[records.Recipe](ctx, c, "/recipes")
}
func (c *Client) Recipe(ctx context.Context, v records.VersionRef) (records.Recipe, error) {
	return one[records.Recipe](ctx, c, "/recipes/"+seg(v.ID)+version(v))
}
func (c *Client) Configurations(ctx context.Context) ([]records.Configuration, error) {
	return all[records.Configuration](ctx, c, "/configurations")
}
func (c *Client) Configuration(ctx context.Context, v records.VersionRef) (wire.ConfigurationForm, error) {
	return one[wire.ConfigurationForm](ctx, c, "/configurations/"+seg(v.ID)+version(v))
}
func (c *Client) Render(ctx context.Context, v records.VersionRef) (records.Rendered, error) {
	return one[records.Rendered](ctx, c, "/configurations/"+seg(v.ID)+"/render"+version(v))
}
func (c *Client) Installers(ctx context.Context) ([]records.InstallerDef, error) {
	return all[records.InstallerDef](ctx, c, "/installers")
}
func (c *Client) InstallMethods(ctx context.Context) (wire.InstallMethods, error) {
	return one[wire.InstallMethods](ctx, c, "/installers/methods")
}
func (c *Client) Cache(ctx context.Context) (records.CacheInfo, error) {
	return one[records.CacheInfo](ctx, c, "/cache")
}
func (c *Client) Wifi(ctx context.Context) (wire.WifiListing, error) {
	return one[wire.WifiListing](ctx, c, "/network/wifi")
}

// TaskFilter narrows a task list. Empty fields match everything.
type TaskFilter struct{ Host, Status, Type string }

func (c *Client) Tasks(ctx context.Context, f TaskFilter) ([]records.Task, error) {
	q := url.Values{}
	for k, v := range map[string]string{"host": f.Host, "status": f.Status, "type": f.Type} {
		if v != "" {
			q.Set(k, v)
		}
	}
	return all[records.Task](ctx, c, "/tasks?"+q.Encode())
}
func (c *Client) Task(ctx context.Context, id string) (records.Task, error) {
	return one[records.Task](ctx, c, "/tasks/"+seg(id))
}
func (c *Client) Output(ctx context.Context, task, output string) (records.Output, error) {
	return one[records.Output](ctx, c, "/tasks/"+seg(task)+"/outputs/"+seg(output))
}
func (c *Client) TaskLogs(ctx context.Context, id string) ([]records.LogEntry, error) {
	return all[records.LogEntry](ctx, c, "/tasks/"+seg(id)+"/logs")
}
func (c *Client) HostLogs(ctx context.Context, id string) ([]records.LogEntry, error) {
	return all[records.LogEntry](ctx, c, "/hosts/"+seg(id)+"/logs")
}

func version(v records.VersionRef) string {
	if v.Version == 0 {
		return ""
	}
	return "?version=" + strconv.Itoa(v.Version)
}

// Start posts a request that answers with a task.
func (c *Client) Start(ctx context.Context, path string, in any) (records.Task, error) {
	var t records.Task
	if in == nil {
		in = struct{}{}
	}
	err := c.do(ctx, http.MethodPost, path, in, &t)
	return t, err
}

func (c *Client) HostAction(ctx context.Context, host, action string, in any) (records.Task, error) {
	return c.Start(ctx, "/hosts/"+seg(host)+"/"+action, in)
}
func (c *Client) Cancel(ctx context.Context, task string) error {
	_, err := c.Start(ctx, "/tasks/"+seg(task)+"/cancel", nil)
	return err
}
func (c *Client) Retry(ctx context.Context, task string) (records.Task, error) {
	return c.Start(ctx, "/tasks/"+seg(task)+"/retry", nil)
}
func (c *Client) Approve(ctx context.Context, task, output string) error {
	_, err := c.Start(ctx, "/tasks/"+seg(task)+"/approve", map[string]string{"outputId": output})
	return err
}
func (c *Client) Enroll(ctx context.Context, r wire.EnrollmentRequest) (records.Enrollment, error) {
	var e records.Enrollment
	err := c.do(ctx, http.MethodPost, "/enrollment/request", r, &e)
	return e, err
}
func (c *Client) Decide(ctx context.Context, id string, approve bool) (records.Enrollment, error) {
	var e records.Enrollment
	action := "/reject"
	if approve {
		action = "/approve"
	}
	err := c.do(ctx, http.MethodPost, "/enrollment/"+seg(id)+action, struct{}{}, &e)
	return e, err
}
func (c *Client) CreateConfiguration(ctx context.Context, n wire.NewConfiguration) (wire.ConfigurationChanged, error) {
	var out wire.ConfigurationChanged
	err := c.do(ctx, http.MethodPost, "/configurations", n, &out)
	return out, err
}
func (c *Client) ReviseConfiguration(ctx context.Context, id string, ch wire.ConfigurationChange) (wire.ConfigurationChanged, error) {
	var out wire.ConfigurationChanged
	err := c.do(ctx, http.MethodPost, "/configurations/"+seg(id)+"/versions", ch, &out)
	return out, err
}

// ---- streams ----

// Event is one server-sent event.
type Event struct {
	Type string
	ID   string
	Data []byte
}

// ErrStop ends a stream without an error.
var ErrStop = errors.New("stop")

// Stream reads events until ctx ends, fn fails, or the server closes.
func (c *Client) Stream(ctx context.Context, path string, fn func(Event) error) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Endpoint+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := c.stream.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return &httpx.Error{Status: resp.StatusCode, Message: strings.TrimSpace(string(raw))}
	}
	r := bufio.NewReader(resp.Body)
	var e Event
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("stream ended: %w", err)
		}
		line = strings.TrimRight(line, "\r\n")
		key, value, _ := strings.Cut(line, ": ")
		switch key {
		case "event":
			e.Type = value
		case "id":
			e.ID = value
		case "data":
			e.Data = append(e.Data, value...)
		case "":
			if line == "" && e.Data != nil {
				if err := fn(e); err != nil {
					if errors.Is(err, ErrStop) {
						return nil
					}
					return err
				}
				e = Event{}
			}
		}
	}
}

// Follow keeps a stream open across interruptions. Log streams resume after the
// last entry; others start with the current state again.
func (c *Client) Follow(ctx context.Context, path string, fn func(Event) error) error {
	last := ""
	stopped := false
	for {
		p := path
		if last != "" {
			p += "?after=" + last
		}
		err := c.Stream(ctx, p, func(e Event) error {
			if e.ID != "" {
				last = e.ID
			}
			err := fn(e)
			stopped = err != nil
			return err
		})
		var refused *httpx.Error
		if stopped || ctx.Err() != nil || errors.As(err, &refused) && refused.Status < 500 && refused.Status != http.StatusConflict {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func decode[T any](fn func(T)) func(Event) error {
	return func(e Event) error {
		var v T
		if err := json.Unmarshal(e.Data, &v); err != nil {
			return err
		}
		fn(v)
		return nil
	}
}

func (c *Client) FollowTaskLogs(ctx context.Context, id string, fn func(records.LogEntry)) error {
	return c.Follow(ctx, "/tasks/"+seg(id)+"/logs/stream", decode(fn))
}
func (c *Client) FollowHostLogs(ctx context.Context, id string, fn func(records.LogEntry)) error {
	return c.Follow(ctx, "/hosts/"+seg(id)+"/logs/stream", decode(fn))
}
func (c *Client) FollowChanges(ctx context.Context, fn func(wire.Change)) error {
	return c.Follow(ctx, "/events", decode(fn))
}
func (c *Client) FollowMetrics(ctx context.Context, host string, fn func([]byte) error) error {
	return c.Follow(ctx, "/hosts/"+seg(host)+"/metrics/stream", func(e Event) error { return fn(e.Data) })
}

// WatchTask reports every change of a task and its progress until it is done.
// An error from onTask ends the watch. It survives restarts of the daemon it talks to.
func (c *Client) WatchTask(ctx context.Context, id string, onTask func(records.Task) error, onProgress func(records.Progress)) (records.Task, error) {
	var last records.Task
	err := c.Follow(ctx, "/tasks/"+seg(id)+"/events", func(e Event) error {
		switch e.Type {
		case "task":
			var t records.Task
			if err := json.Unmarshal(e.Data, &t); err != nil {
				return err
			}
			last = t
			if onTask != nil {
				if err := onTask(t); err != nil {
					return err
				}
			}
			if t.Status.Done() {
				return ErrStop
			}
		case "progress":
			var p records.Progress
			if onProgress != nil && json.Unmarshal(e.Data, &p) == nil {
				onProgress(p)
			}
		}
		return nil
	})
	return last, err
}
