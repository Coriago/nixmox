// Package tasks runs task records. The same runner executes host tasks on every
// host and cluster tasks on the leader.
package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"nixmox/internal/ctl"
	"nixmox/internal/daemon"
	"nixmox/internal/loop"
	"nixmox/internal/records"
	"nixmox/internal/safe"
	"nixmox/internal/store"
)

// ErrCancelled is the context cause when an operator cancels a task.
var ErrCancelled = errors.New("cancelled by operator")

// Handler does the work of one task type. Persistent handlers may run again
// from the start after an interruption and must consult their checkpoints.
type Handler struct {
	Type    string
	Persist bool
	Run     func(ctx context.Context, r *Run) (result any, err error)
}

// Registry maps task types to handlers.
type Registry struct{ handlers map[string]Handler }

func NewRegistry() *Registry { return &Registry{map[string]Handler{}} }

func (g *Registry) Register(handlers ...Handler) {
	for _, h := range handlers {
		if _, dup := g.handlers[h.Type]; dup {
			panic("duplicate task handler " + h.Type)
		}
		g.handlers[h.Type] = h
	}
}

// Submit stores a new task.
func (g *Registry) Submit(ctx context.Context, s *store.Stores, t records.Task) (records.Task, error) {
	h, ok := g.handlers[t.Type]
	if !ok {
		return t, fmt.Errorf("unknown task type %q", t.Type)
	}
	t.Persist = h.Persist
	_, err := s.Tasks.Create(ctx, t.ID, t)
	return t, err
}

// Components returns the two runners.
func (g *Registry) Components() []daemon.Component {
	return []daemon.Component{
		{Name: "tasks/host", When: daemon.Joined, Run: func(ctx context.Context, d *daemon.Daemon) error {
			return (&runner{g: g, d: d, owner: d.HostID}).run(ctx)
		}},
		{Name: "tasks/cluster", When: daemon.Leader, Run: func(ctx context.Context, d *daemon.Daemon) error {
			return (&runner{g: g, d: d, owner: records.ClusterOwner, serial: true}).run(ctx)
		}},
	}
}

type runner struct {
	g      *Registry
	d      *daemon.Daemon
	owner  string
	serial bool // one task at a time, oldest first

	ctx    context.Context
	wg     sync.WaitGroup
	mu     sync.Mutex
	active map[string]*Run
	held   map[string]string // resource -> task id
	freed  chan struct{}
}

const scanKey = "scan"

func (r *runner) run(ctx context.Context) error {
	r.ctx, r.active, r.held, r.freed = ctx, map[string]*Run{}, map[string]string{}, make(chan struct{}, 1)
	defer r.wg.Wait()
	s := r.d.S()
	return ctl.Run(ctx, "tasks/"+r.owner, 30*time.Second, r.reconcile,
		// Every task is watched because queued tasks can wait on another host's task.
		ctl.Watch(s.Tasks, ">", func(c store.Change) string {
			if strings.HasPrefix(c.Key, r.owner+".") {
				return c.Key
			}
			return scanKey
		}),
		ctl.Watch(s.TaskControl, r.owner+".*", ctl.RecordKey),
		ctl.Local(r.freed, scanKey),
		ctl.Resync(2*time.Minute),
	)
}

func (r *runner) reconcile(ctx context.Context, key string) error {
	if key == scanKey {
		return r.scan(ctx)
	}
	s := r.d.S()
	e, err := s.Tasks.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	t := e.Value
	if t.Status.Done() {
		return nil
	}
	control, err := s.TaskControl.Get(ctx, key)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	r.mu.Lock()
	run := r.active[key]
	r.mu.Unlock()
	switch {
	case run != nil:
		if control.Value.CancelAt != nil {
			run.cancel(ErrCancelled)
		}
		run.poke()
		return nil
	case control.Value.CancelAt != nil:
		return r.close(ctx, key, records.Cancelled, ErrCancelled.Error())
	case t.Status == records.Queued:
		return r.scan(ctx)
	case t.Persist:
		slog.Info("resuming task", "task", t.ID, "type", t.Type)
		return r.start(ctx, t)
	default:
		return r.close(ctx, key, records.Unknown, "the daemon stopped while this task was running")
	}
}

// scan starts every queued task whose dependencies and resources allow it.
func (r *runner) scan(ctx context.Context) error {
	entries, err := r.d.S().Tasks.List(ctx, r.owner+".*")
	if err != nil {
		return err
	}
	open := []records.Task{}
	for _, e := range entries {
		if !e.Value.Status.Done() {
			open = append(open, e.Value)
		}
	}
	sort.Slice(open, func(i, j int) bool { return open[i].CreatedAt.Before(open[j].CreatedAt) })
	for _, t := range open {
		if t.Status != records.Queued {
			if r.serial {
				return nil // the running cluster task goes first
			}
			continue
		}
		ready, blocked, err := r.dependencies(ctx, t)
		if err != nil {
			return err
		}
		if blocked != "" {
			if err := r.close(ctx, t.ID, records.Cancelled, blocked); err != nil {
				return err
			}
			continue
		}
		if !ready || !r.available(t) {
			continue
		}
		if err := r.start(ctx, t); err != nil {
			return err
		}
		if r.serial {
			return nil
		}
	}
	return nil
}

func (r *runner) dependencies(ctx context.Context, t records.Task) (ready bool, blocked string, err error) {
	for _, id := range t.Links.AfterSuccessOfTaskID {
		dep, err := r.d.S().Tasks.Get(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			return false, "required task " + id + " no longer exists", nil
		} else if err != nil {
			return false, "", err
		}
		if dep.Value.Status.Done() && dep.Value.Status != records.Succeeded {
			return false, "required task " + id + " " + string(dep.Value.Status), nil
		}
		if dep.Value.Status != records.Succeeded {
			return false, "", nil
		}
	}
	return true, "", nil
}

func (r *runner) available(t records.Task) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, res := range t.Concurrency.ExclusiveResources {
		if holder, busy := r.held[res]; busy && holder != t.ID {
			return false
		}
	}
	return true
}

func (r *runner) start(ctx context.Context, t records.Task) error {
	h, ok := r.g.handlers[t.Type]
	if !ok {
		return r.close(ctx, t.ID, records.Failed, "no handler for task type "+t.Type)
	}
	r.mu.Lock()
	if r.active[t.ID] != nil {
		r.mu.Unlock()
		return nil
	}
	for _, res := range t.Concurrency.ExclusiveResources {
		if holder, busy := r.held[res]; busy && holder != t.ID {
			r.mu.Unlock()
			return nil // retried when the holder finishes
		}
	}
	rctx, cancel := context.WithCancelCause(r.ctx)
	run := &Run{d: r.d, g: r.g, cancel: cancel, wake: make(chan struct{}, 1)}
	r.active[t.ID] = run
	for _, res := range t.Concurrency.ExclusiveResources {
		r.held[res] = t.ID
	}
	r.mu.Unlock()

	e, err := r.d.S().Tasks.Update(ctx, t.ID, func(t *records.Task) error {
		if t.Status.Done() {
			return fmt.Errorf("task is already %s", t.Status)
		}
		now := time.Now().UTC()
		if t.StartedAt == nil {
			t.StartedAt = &now
		}
		if t.Status == records.Queued {
			t.Status = records.Running
		}
		t.HostID = r.d.HostID
		return nil
	})
	if err != nil {
		cancel(err)
		r.forget(t.ID) // without waking other tasks: that would retry without a pause
		return err
	}
	run.task = e.Value
	run.Log = slog.New(newTaskHandler(r.d, t.ID))
	r.wg.Add(1)
	go r.execute(rctx, h, run)
	return nil
}

func (r *runner) execute(ctx context.Context, h Handler, run *Run) {
	defer r.wg.Done()
	id := run.task.ID
	defer r.release(id)
	defer run.cancel(nil)
	run.Log.Info("task started", "type", h.Type)
	var result any
	err := safe.Call(func() (err error) {
		result, err = h.Run(ctx, run)
		return err
	})
	if r.ctx.Err() != nil {
		return // the daemon is stopping or leadership moved; a persistent task resumes later
	}
	status, message := records.Succeeded, ""
	if err != nil {
		status, message = records.Failed, err.Error()
		if errors.Is(context.Cause(ctx), ErrCancelled) {
			status, message = records.Cancelled, ErrCancelled.Error()
		}
		run.Log.Error("task "+string(status), "error", message)
	} else {
		run.Log.Info("task succeeded")
	}
	raw, _ := json.Marshal(result)
	// The outcome is worth waiting for: NATS may be electing a leader.
	werr := loop.Until(r.ctx, 2*time.Second, func(ctx context.Context) (bool, error) {
		_, err := r.d.S().Tasks.Update(ctx, id, func(t *records.Task) error {
			if t.Status.Done() {
				return store.ErrSkip
			}
			now := time.Now().UTC()
			t.Status, t.FinishedAt = status, &now
			if message != "" {
				t.Error = &records.TaskError{Message: message}
			}
			if result != nil {
				t.Result = raw
			}
			return nil
		})
		if errors.Is(err, store.ErrNotFound) {
			return true, nil
		}
		return err == nil, err
	})
	if werr != nil {
		slog.Error("could not record task outcome", "task", id, "status", status, "error", werr)
	}
	_ = r.d.Local.DropResume(id)
}

func (r *runner) forget(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.active, id)
	for res, holder := range r.held {
		if holder == id {
			delete(r.held, res)
		}
	}
}

// release forgets a finished task and lets others use what it held.
func (r *runner) release(id string) {
	r.forget(id)
	select {
	case r.freed <- struct{}{}:
	default:
	}
}

func (r *runner) close(ctx context.Context, id string, status records.TaskStatus, message string) error {
	return Close(ctx, r.d.S(), id, status, message)
}

// Close ends a task that no runner owns.
func Close(ctx context.Context, s *store.Stores, id string, status records.TaskStatus, message string) error {
	_, err := s.Tasks.Update(ctx, id, func(t *records.Task) error {
		if t.Status.Done() {
			return store.ErrSkip
		}
		now := time.Now().UTC()
		t.Status, t.FinishedAt = status, &now
		t.Error = &records.TaskError{Message: message}
		return nil
	})
	return err
}
