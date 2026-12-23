// Package ctl runs keyed reconcilers. Events only say which key to look at;
// the reconciler reads current state itself.
package ctl

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"nixmox/internal/safe"
	"nixmox/internal/store"
)

// Reconcile compares desired and actual state for key and acts on a difference.
// An error requeues the key with backoff.
type Reconcile func(ctx context.Context, key string) error

// ErrRecheck requeues a key after a short, constant delay without logging a
// failure: the reconciler acted and wants to see the outcome.
var ErrRecheck = errors.New("recheck")

// Source feeds keys into a queue until ctx ends.
type Source func(ctx context.Context, enqueue func(key string)) error

// Watch enqueues toKey(change) for every record change, including a replay of
// current records on start. An empty key is ignored.
func Watch(w store.Watcher, pattern string, toKey func(store.Change) string) Source {
	return func(ctx context.Context, enqueue func(string)) error {
		return w.Watch(ctx, pattern, func(c store.Change) {
			if key := toKey(c); key != "" {
				enqueue(key)
			}
		})
	}
}

// ToKey maps every change to one key, collapsing bursts into one pass.
func ToKey(key string) func(store.Change) string { return func(store.Change) string { return key } }

// RecordKey uses the key of the changed record.
func RecordKey(c store.Change) string { return c.Key }

// Local enqueues key whenever the channel receives.
func Local(events <-chan struct{}, key string) Source {
	return func(ctx context.Context, enqueue func(string)) error {
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-events:
				enqueue(key)
			}
		}
	}
}

// Resync re-enqueues every known key at a jittered interval, as a safety net for
// missed events and for drift outside NATS.
func Resync(interval time.Duration) Source {
	return func(ctx context.Context, enqueue func(string)) error {
		for {
			jitter := time.Duration(rand.Int64N(int64(interval)/5 + 1))
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(interval + jitter):
				enqueue(resyncKey)
			}
		}
	}
}

const resyncKey = "\x00resync"

// Run processes one key at a time until ctx ends. A failed source fails Run, so
// the supervisor restarts the component with fresh watches.
func Run(ctx context.Context, name string, timeout time.Duration, reconcile Reconcile, sources ...Source) error {
	q := &queue{pending: map[string]bool{}, known: map[string]int{}, wake: make(chan struct{}, 1)}
	g, ctx := safe.WithContext(ctx)
	for _, source := range sources {
		g.Go(func() error { return source(ctx, q.add) })
	}
	g.Go(func() error {
		for {
			key, ok := q.next(ctx)
			if !ok {
				return nil
			}
			kctx, cancel := context.WithTimeout(ctx, timeout)
			err := safe.Call(func() error { return reconcile(kctx, key) })
			cancel()
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, ErrRecheck) {
				q.done(key, false)
				time.AfterFunc(500*time.Millisecond, func() { q.add(key) })
				continue
			}
			failures := q.done(key, err != nil)
			if err != nil {
				delay := min(time.Second<<min(failures-1, 5), 30*time.Second)
				slog.Warn("reconcile failed", "controller", name, "key", key, "retryIn", delay, "error", err)
				time.AfterFunc(delay, func() { q.add(key) })
			}
		}
	})
	return g.Wait()
}

// queue is an ordered set of keys, not a log of events.
type queue struct {
	mu      sync.Mutex
	order   []string
	pending map[string]bool
	known   map[string]int // key -> consecutive failures
	wake    chan struct{}
}

func (q *queue) add(key string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	keys := []string{key}
	if key == resyncKey {
		keys = keys[:0]
		for k := range q.known {
			keys = append(keys, k)
		}
	}
	for _, k := range keys {
		if _, ok := q.known[k]; !ok {
			q.known[k] = 0
		}
		if !q.pending[k] {
			q.pending[k] = true
			q.order = append(q.order, k)
		}
	}
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *queue) next(ctx context.Context) (string, bool) {
	for {
		q.mu.Lock()
		if len(q.order) > 0 {
			key := q.order[0]
			q.order = q.order[1:]
			delete(q.pending, key)
			q.mu.Unlock()
			return key, true
		}
		q.mu.Unlock()
		select {
		case <-ctx.Done():
			return "", false
		case <-q.wake:
		}
	}
}

func (q *queue) done(key string, failed bool) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !failed {
		q.known[key] = 0
		return 0
	}
	q.known[key]++
	return q.known[key]
}
