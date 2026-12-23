package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"nixmox/internal/daemon"
	"nixmox/internal/records"
	"nixmox/internal/store"
)

// Run is a handler's view of its executing task.
type Run struct {
	Log *slog.Logger // stored as task logs

	d      *daemon.Daemon
	g      *Registry
	cancel context.CancelCauseFunc
	wake   chan struct{}
	mu     sync.Mutex
	task   records.Task
}

func (r *Run) D() *daemon.Daemon { return r.d }

func (r *Run) Task() records.Task {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.task
}

// Input decodes the task inputs.
func Input[T any](r *Run) (T, error) {
	var v T
	err := json.Unmarshal(r.Task().Inputs, &v)
	return v, err
}

func (r *Run) poke() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *Run) update(ctx context.Context, fn func(*records.Task)) error {
	e, err := r.d.S().Tasks.Update(ctx, r.task.ID, func(t *records.Task) error {
		if t.Status.Done() {
			return fmt.Errorf("task was closed as %s", t.Status)
		}
		fn(t)
		return nil
	})
	if err == nil {
		r.mu.Lock()
		r.task = e.Value
		r.mu.Unlock()
	}
	return err
}

// Checkpoint durably records a fact the handler needs after a restart.
func (r *Run) Checkpoint(ctx context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return r.update(ctx, func(t *records.Task) {
		if t.Context == nil {
			t.Context = map[string]json.RawMessage{}
		}
		t.Context[key] = raw
	})
}

// Load reads a checkpoint and reports whether it exists.
func (r *Run) Load(key string, v any) bool {
	raw, ok := r.Task().Context[key]
	return ok && json.Unmarshal(raw, v) == nil
}

// Once runs fn unless its result was checkpointed before.
func Once[T any](ctx context.Context, r *Run, key string, fn func() (T, error)) (T, error) {
	var v T
	if r.Load(key, &v) {
		return v, nil
	}
	v, err := fn()
	if err != nil {
		return v, err
	}
	return v, r.Checkpoint(ctx, key, v)
}

// ExpectRestart notes that this task continues after a reboot, kexec or restart.
func (r *Run) ExpectRestart() error { return r.d.Local.AddResume(r.Task().ID) }

// AwaitReview attaches output, pauses the task and returns once that exact
// output is approved.
func (r *Run) AwaitReview(ctx context.Context, output records.Output) error {
	if review := r.Task().Review; review != nil && review.ApprovedAt != nil {
		return nil
	}
	output.TaskID = r.Task().ID
	if _, err := r.d.S().Outputs.Put(ctx, output.ID, output); err != nil {
		return err
	}
	err := r.update(ctx, func(t *records.Task) {
		link := records.OutputLink{ID: output.ID, Kind: output.Kind}
		if !slices.Contains(t.Links.Outputs, link) {
			t.Links.Outputs = append(t.Links.Outputs, link)
		}
		t.Status, t.Review = records.ManualReview, &records.Review{OutputID: output.ID}
	})
	if err != nil {
		return err
	}
	r.Log.Info("waiting for approval", "output", output.ID)
	for {
		c, err := r.d.S().TaskControl.Get(ctx, r.Task().ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			r.Log.Warn("cannot read approval", "error", err)
		}
		if c.Value.ApproveOutputID == output.ID {
			return r.approve(ctx)
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-r.wake:
		case <-time.After(30 * time.Second):
		}
	}
}

// AttachOutput records an output without pausing, as when a review is auto-approved.
func (r *Run) AttachOutput(ctx context.Context, output records.Output) error {
	output.TaskID = r.Task().ID
	if _, err := r.d.S().Outputs.Put(ctx, output.ID, output); err != nil {
		return err
	}
	if err := r.update(ctx, func(t *records.Task) {
		t.Links.Outputs = append(t.Links.Outputs, records.OutputLink{ID: output.ID, Kind: output.Kind})
		t.Review = &records.Review{OutputID: output.ID}
	}); err != nil {
		return err
	}
	return r.approve(ctx)
}

func (r *Run) approve(ctx context.Context) error {
	return r.update(ctx, func(t *records.Task) {
		now := time.Now().UTC()
		t.Status, t.Review.ApprovedAt = records.Running, &now
	})
}

// Child starts a linked task. The role makes it unique within the parent, so a
// resumed parent finds the same child again.
func (r *Run) Child(ctx context.Context, owner, role, typ string, inputs any, resources ...string) (string, error) {
	t := records.NewTask(owner, typ, inputs, resources...)
	t.ID = records.ChildID(owner, r.Task().ID, role)
	t.Links.ParentTaskID = r.Task().ID
	if _, err := r.g.Submit(ctx, r.d.S(), t); err != nil && !errors.Is(err, store.ErrExists) {
		return "", err
	}
	link := records.TaskLink{TaskID: t.ID, Role: role}
	if slices.Contains(r.Task().Links.ChildTasks, link) {
		return t.ID, nil
	}
	return t.ID, r.update(ctx, func(t *records.Task) { t.Links.ChildTasks = append(t.Links.ChildTasks, link) })
}

// RunChild starts a child, waits for it and decodes its result into result (may be nil).
func (r *Run) RunChild(ctx context.Context, owner, role, typ string, inputs, result any, resources ...string) error {
	id, err := r.Child(ctx, owner, role, typ, inputs, resources...)
	if err != nil {
		return err
	}
	r.Log.Info("waiting for child task", "role", role, "child", id)
	t, err := Await(ctx, r.d.S(), id)
	if err != nil {
		if errors.Is(context.Cause(ctx), ErrCancelled) {
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			_ = Cancel(cctx, r.d.S(), id)
		}
		return err
	}
	if t.Status != records.Succeeded {
		message := string(t.Status)
		if t.Error != nil {
			message = t.Error.Message
		}
		return fmt.Errorf("%s task %s %s: %s", role, id, t.Status, message)
	}
	if result == nil {
		return nil
	}
	return json.Unmarshal(t.Result, result)
}

// Await blocks until a task is done, tolerating NATS interruptions.
func Await(ctx context.Context, s *store.Stores, id string) (records.Task, error) {
	changed := make(chan struct{}, 1)
	wctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		for wctx.Err() == nil {
			_ = s.Tasks.Watch(wctx, id, func(store.Change) {
				select {
				case changed <- struct{}{}:
				default:
				}
			})
			select {
			case <-wctx.Done():
			case <-time.After(time.Second):
			}
		}
	}()
	missing := 0
	for {
		e, err := s.Tasks.Get(ctx, id)
		if err == nil && e.Value.Status.Done() {
			return e.Value, nil
		}
		if errors.Is(err, store.ErrNotFound) {
			if missing++; missing > 5 { // a new record can briefly be absent from a follower
				return records.Task{}, err
			}
		}
		select {
		case <-ctx.Done():
			return records.Task{}, context.Cause(ctx)
		case <-changed:
		case <-time.After(3 * time.Second):
		}
	}
}

// Cancel asks the runner to stop a task.
func Cancel(ctx context.Context, s *store.Stores, id string) error {
	return control(ctx, s, id, func(c *records.TaskControl) {
		now := time.Now().UTC()
		c.CancelAt = &now
	})
}

// Approve accepts one specific output.
func Approve(ctx context.Context, s *store.Stores, id, outputID string) error {
	return control(ctx, s, id, func(c *records.TaskControl) {
		now := time.Now().UTC()
		c.ApproveOutputID, c.ApprovedAt = outputID, &now
	})
}

func control(ctx context.Context, s *store.Stores, id string, fn func(*records.TaskControl)) error {
	var c records.TaskControl
	fn(&c)
	_, err := s.TaskControl.Create(ctx, id, c)
	if !errors.Is(err, store.ErrExists) {
		return err
	}
	_, err = s.TaskControl.Update(ctx, id, func(c *records.TaskControl) error { fn(c); return nil })
	return err
}

// Progress publishes the latest progress. Only live viewers see it.
func (r *Run) Progress(phase string, p *records.BuildProgress) {
	t := r.Task()
	raw, _ := json.Marshal(records.Progress{
		TaskID: t.ID, HostID: r.d.HostID, ObservedAt: time.Now().UTC(), TaskType: t.Type, Phase: phase, Progress: p,
	})
	_ = r.d.Link().NC.Publish("progress."+t.ID, raw)
}
