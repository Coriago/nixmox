// Package store is the typed layer over NATS key-value buckets.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"nixmox/internal/records"
)

var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("record changed concurrently")
	ErrExists   = errors.New("already exists")
)

const requestTimeout = 8 * time.Second

// LogStream retains task and host logs.
const LogStream = "LOGS"

// Bucket declares one KV bucket. Critical buckets use five replicas from five
// member-stable hosts up.
type Bucket struct {
	Name     string
	Critical bool
	TTL      time.Duration
}

var Buckets = []Bucket{
	{Name: "cluster", Critical: true},
	{Name: "members", Critical: true},
	{Name: "hosts", Critical: true},
	{Name: "removals", Critical: true},
	{Name: "tasks", TTL: 30 * 24 * time.Hour},
	{Name: "taskctl", TTL: 30 * 24 * time.Hour},
	{Name: "outputs", TTL: 30 * 24 * time.Hour},
	{Name: "enrollments", TTL: 30 * 24 * time.Hour},
	{Name: "discovery", TTL: time.Minute},
	{Name: "repos"},
	{Name: "repo-status"},
	{Name: "recipes"},
	{Name: "configurations"},
	{Name: "installers"},
}

// Entry is a value with the revision needed to update it.
type Entry[T any] struct {
	Key      string
	Value    T
	Revision uint64
	Created  time.Time
}

// Store reads and writes one record type in one bucket.
type Store[T any] struct {
	Bucket string
	js     jetstream.JetStream
	nc     *nats.Conn
}

func (s *Store[T]) kv(ctx context.Context) (jetstream.KeyValue, context.Context, context.CancelFunc, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	kv, err := s.js.KeyValue(ctx, s.Bucket)
	if err != nil {
		cancel()
		return nil, nil, nil, fmt.Errorf("open %s: %w", s.Bucket, err)
	}
	return kv, ctx, cancel, nil
}

func (s *Store[T]) decode(e jetstream.KeyValueEntry) (Entry[T], error) {
	out := Entry[T]{Key: e.Key(), Revision: e.Revision(), Created: e.Created()}
	if err := json.Unmarshal(e.Value(), &out.Value); err != nil {
		return out, fmt.Errorf("decode %s/%s: %w", s.Bucket, e.Key(), err)
	}
	return out, nil
}

func (s *Store[T]) Get(ctx context.Context, key string) (Entry[T], error) {
	kv, ctx, cancel, err := s.kv(ctx)
	if err != nil {
		return Entry[T]{}, err
	}
	defer cancel()
	e, err := kv.Get(ctx, key)
	if err != nil {
		return Entry[T]{}, s.wrap("get", key, err)
	}
	return s.decode(e)
}

func (s *Store[T]) keys(ctx context.Context, patterns []string) (map[string]bool, error) {
	stream, err := s.js.Stream(ctx, "KV_"+s.Bucket)
	if err != nil {
		return nil, err
	}
	prefix := "$KV." + s.Bucket + "."
	out := map[string]bool{}
	for _, p := range patterns {
		info, err := stream.Info(ctx, jetstream.WithSubjectFilter(prefix+p))
		if err != nil {
			return nil, err
		}
		for subject := range info.State.Subjects {
			out[strings.TrimPrefix(subject, prefix)] = true
		}
	}
	return out, nil
}

// List returns every current entry whose key matches one of the patterns (default all), sorted by key.
func (s *Store[T]) List(ctx context.Context, patterns ...string) ([]Entry[T], error) {
	kv, ctx, cancel, err := s.kv(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	if len(patterns) == 0 {
		patterns = []string{">"}
	}
	// A listing comes from any replica, which can lag behind. The leader knows
	// every key, so what the replica did not have yet is read from there.
	missing, err := s.keys(ctx, patterns)
	if err != nil {
		return nil, s.wrap("list", "", err)
	}
	w, err := kv.WatchFiltered(ctx, patterns)
	if err != nil {
		return nil, s.wrap("list", "", err)
	}
	defer w.Stop()
	out := []Entry[T]{}
	for {
		select {
		case <-ctx.Done():
			return nil, s.wrap("list", "", ctx.Err())
		case e, ok := <-w.Updates():
			if !ok {
				return nil, fmt.Errorf("list %s: watch closed", s.Bucket)
			}
			if e == nil {
				for key := range missing {
					v, err := s.Get(ctx, key)
					if errors.Is(err, ErrNotFound) {
						continue // deleted
					} else if err != nil {
						return nil, err
					}
					out = append(out, v)
				}
				sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
				return out, nil
			}
			delete(missing, e.Key())
			if e.Operation() != jetstream.KeyValuePut {
				continue
			}
			v, err := s.decode(e)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
	}
}

func (s *Store[T]) Create(ctx context.Context, key string, v T) (uint64, error) {
	kv, ctx, cancel, err := s.kv(ctx)
	if err != nil {
		return 0, err
	}
	defer cancel()
	raw, err := json.Marshal(v)
	if err != nil {
		return 0, err
	}
	rev, err := kv.Create(ctx, key, raw)
	return rev, s.wrap("create", key, err)
}

// Put writes unconditionally. Use it only for records with a single writer that
// always writes the whole value.
func (s *Store[T]) Put(ctx context.Context, key string, v T) (uint64, error) {
	kv, ctx, cancel, err := s.kv(ctx)
	if err != nil {
		return 0, err
	}
	defer cancel()
	raw, err := json.Marshal(v)
	if err != nil {
		return 0, err
	}
	rev, err := kv.Put(ctx, key, raw)
	return rev, s.wrap("put", key, err)
}

// CAS replaces the value only if it is still at revision.
func (s *Store[T]) CAS(ctx context.Context, key string, v T, revision uint64) (uint64, error) {
	kv, ctx, cancel, err := s.kv(ctx)
	if err != nil {
		return 0, err
	}
	defer cancel()
	raw, err := json.Marshal(v)
	if err != nil {
		return 0, err
	}
	rev, err := kv.Update(ctx, key, raw, revision)
	return rev, s.wrap("update", key, err)
}

// ErrSkip returned from an Update function leaves the record unchanged.
var ErrSkip = errors.New("no change")

// Update applies fn to the current value with compare-and-swap, retrying on
// conflicts. It returns the resulting entry.
func (s *Store[T]) Update(ctx context.Context, key string, fn func(*T) error) (Entry[T], error) {
	for attempt := 0; ; attempt++ {
		e, err := s.Get(ctx, key)
		if err != nil {
			return e, err
		}
		if err := fn(&e.Value); errors.Is(err, ErrSkip) {
			return e, nil
		} else if err != nil {
			return e, err
		}
		rev, err := s.CAS(ctx, key, e.Value, e.Revision)
		if err == nil {
			e.Revision = rev
			return e, nil
		}
		if !errors.Is(err, ErrConflict) || attempt >= 10 {
			return e, err
		}
		select {
		case <-ctx.Done():
			return e, ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 20 * time.Millisecond):
		}
	}
}

func (s *Store[T]) Delete(ctx context.Context, key string) error {
	kv, ctx, cancel, err := s.kv(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	return s.wrap("delete", key, kv.Delete(ctx, key))
}

func (s *Store[T]) wrap(op, key string, err error) error {
	if err == nil {
		return nil
	}
	var api *jetstream.APIError
	switch {
	case errors.Is(err, jetstream.ErrKeyExists) && op == "create":
		err = ErrExists
	case errors.Is(err, jetstream.ErrKeyNotFound), errors.Is(err, jetstream.ErrKeyDeleted):
		err = ErrNotFound
	case errors.As(err, &api) && api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence:
		err = ErrConflict
	}
	return fmt.Errorf("%s %s/%s: %w", op, s.Bucket, key, err)
}

// Watcher is the untyped view used by controllers and event feeds.
type Watcher interface {
	Watch(ctx context.Context, pattern string, fn func(Change)) error
}

type Change struct {
	Bucket   string `json:"bucket"`
	Key      string `json:"key"`
	Revision uint64 `json:"revision"`
	Deleted  bool   `json:"deleted,omitempty"`
}

// Watch delivers a Change for every current key and then for every update,
// until ctx ends. It returns an error if the watch is lost.
func (s *Store[T]) Watch(ctx context.Context, pattern string, fn func(Change)) error {
	kv, _, cancel, err := s.kv(ctx)
	if err != nil {
		return err
	}
	cancel()
	w, err := kv.Watch(ctx, pattern, jetstream.MetaOnly())
	if err != nil {
		return s.wrap("watch", pattern, err)
	}
	defer w.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case e, ok := <-w.Updates():
			if !ok {
				if ctx.Err() != nil {
					return nil
				}
				return fmt.Errorf("watch %s: closed", s.Bucket)
			}
			if e != nil {
				fn(Change{Bucket: s.Bucket, Key: e.Key(), Revision: e.Revision(), Deleted: e.Operation() != jetstream.KeyValuePut})
			}
		}
	}
}

// Stores is the set of all typed buckets.
type Stores struct {
	JS             jetstream.JetStream
	Cluster        *Store[records.Cluster]
	Secrets        *Store[records.ClusterSecrets]
	Seeds          *Store[records.ClusterSeed]
	Members        *Store[records.Member]
	Hosts          *Store[records.Host]
	Removals       *Store[records.Removal]
	Tasks          *Store[records.Task]
	TaskControl    *Store[records.TaskControl]
	Outputs        *Store[records.Output]
	Enrollments    *Store[records.Enrollment]
	Discovery      *Store[records.Discovery]
	Repos          *Store[records.Repo]
	RepoStatus     *Store[records.RepoStatus]
	Recipes        *Store[records.Recipe]
	Configurations *Store[records.Configuration]
	Installers     *Store[records.InstallerDef]
}

// Keys in the cluster bucket.
const (
	KeyIdentity = "identity"
	KeySecrets  = "secrets"
	SeedPrefix  = "seed."
)

func New(nc *nats.Conn) (*Stores, error) {
	js, err := jetstream.New(nc, jetstream.WithDefaultTimeout(requestTimeout))
	if err != nil {
		return nil, err
	}
	return &Stores{
		JS:             js,
		Cluster:        open[records.Cluster](js, nc, "cluster"),
		Secrets:        open[records.ClusterSecrets](js, nc, "cluster"),
		Seeds:          open[records.ClusterSeed](js, nc, "cluster"),
		Members:        open[records.Member](js, nc, "members"),
		Hosts:          open[records.Host](js, nc, "hosts"),
		Removals:       open[records.Removal](js, nc, "removals"),
		Tasks:          open[records.Task](js, nc, "tasks"),
		TaskControl:    open[records.TaskControl](js, nc, "taskctl"),
		Outputs:        open[records.Output](js, nc, "outputs"),
		Enrollments:    open[records.Enrollment](js, nc, "enrollments"),
		Discovery:      open[records.Discovery](js, nc, "discovery"),
		Repos:          open[records.Repo](js, nc, "repos"),
		RepoStatus:     open[records.RepoStatus](js, nc, "repo-status"),
		Recipes:        open[records.Recipe](js, nc, "recipes"),
		Configurations: open[records.Configuration](js, nc, "configurations"),
		Installers:     open[records.InstallerDef](js, nc, "installers"),
	}, nil
}

func open[T any](js jetstream.JetStream, nc *nats.Conn, bucket string) *Store[T] {
	return &Store[T]{Bucket: bucket, js: js, nc: nc}
}

// Create makes every bucket and the log stream. It is idempotent.
func (s *Stores) Create(ctx context.Context, replicas int) error {
	for _, b := range Buckets {
		_, err := s.JS.CreateOrUpdateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: b.Name, History: 1, TTL: b.TTL, Replicas: replicas})
		if err != nil {
			return fmt.Errorf("create bucket %s: %w", b.Name, err)
		}
		if err := s.readFromLeader(ctx, "KV_"+b.Name); err != nil {
			return fmt.Errorf("create bucket %s: %w", b.Name, err)
		}
	}
	_, err := s.JS.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name: LogStream, Subjects: []string{"logs.>"}, MaxAge: 5 * 24 * time.Hour, Replicas: replicas, AllowDirect: true,
	})
	if err != nil {
		return fmt.Errorf("create stream %s: %w", LogStream, err)
	}
	return nil
}

// readFromLeader turns off reads from replicas. A replica with a slow disk would
// not find a record that was just written.
func (s *Stores) readFromLeader(ctx context.Context, name string) error {
	stream, err := s.JS.Stream(ctx, name)
	if err != nil {
		return err
	}
	cfg := stream.CachedInfo().Config
	if !cfg.AllowDirect {
		return nil
	}
	cfg.AllowDirect = false
	_, err = s.JS.UpdateStream(ctx, cfg)
	return err
}

// Ready reports streams that cannot be used safely. After losing servers, each
// stream takes its own time to notice and to elect a leader, and refuses reads
// and writes until then. An old leader still answers but counts lost replicas.
func (s *Stores) Ready(ctx context.Context) error {
	names := []string{LogStream}
	for _, b := range Buckets {
		names = append(names, "KV_"+b.Name)
	}
	errs := make([]error, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			stream, err := s.JS.Stream(ctx, name)
			if err != nil {
				errs[i] = fmt.Errorf("%s: %w", name, err)
				return
			}
			if c := stream.CachedInfo().Cluster; c != nil {
				for _, r := range c.Replicas {
					if r.Offline || !r.Current {
						errs[i] = fmt.Errorf("%s: replica on %s is lost or behind", name, r.Name)
					}
				}
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// Values drops revisions from a listing.
func Values[T any](entries []Entry[T]) []T {
	out := make([]T, len(entries))
	for i, e := range entries {
		out[i] = e.Value
	}
	return out
}
