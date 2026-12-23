package tasks

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"nixmox/internal/daemon"
	"nixmox/internal/records"
	"nixmox/internal/store"
)

func TaskLogSubject(id string) string { return "logs.task." + id }
func HostLogSubject(id string) string { return "logs.host." + id }

// logHandler is a slog handler that publishes entries to a retained subject.
type logHandler struct {
	d      *daemon.Daemon
	hostID string
	taskID string
	level  slog.Leveler
	attrs  []slog.Attr
}

func newTaskHandler(d *daemon.Daemon, id string) slog.Handler {
	return &logHandler{d: d, hostID: d.HostID, taskID: id, level: slog.LevelInfo}
}

// NewHostHandler publishes daemon logs while the node is in a cluster.
func NewHostHandler(d *daemon.Daemon) slog.Handler {
	return &logHandler{d: d, hostID: d.HostID, level: slog.LevelInfo}
}

func (h *logHandler) Enabled(_ context.Context, l slog.Level) bool { return l >= h.level.Level() }
func (h *logHandler) WithGroup(string) slog.Handler                { return h }
func (h *logHandler) WithAttrs(a []slog.Attr) slog.Handler {
	c := *h
	c.attrs = append(append([]slog.Attr{}, h.attrs...), a...)
	return &c
}

func (h *logHandler) Handle(_ context.Context, rec slog.Record) error {
	l := h.d.Link()
	if l == nil {
		return nil
	}
	e := records.LogEntry{Time: rec.Time.UTC(), Level: rec.Level.String(), Message: rec.Message, HostID: h.hostID, TaskID: h.taskID, Attrs: map[string]any{}}
	add := func(a slog.Attr) bool {
		v := a.Value.Resolve().Any()
		if err, ok := v.(error); ok {
			v = err.Error()
		}
		if d, ok := v.(time.Duration); ok {
			v = d.String()
		}
		e.Attrs[a.Key] = v
		return true
	}
	for _, a := range h.attrs {
		add(a)
	}
	rec.Attrs(add)
	subject := HostLogSubject(h.hostID)
	if h.taskID != "" {
		subject = TaskLogSubject(h.taskID)
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return l.NC.Publish(subject, raw)
}

// Writer turns command output into log entries, one per line.
func (r *Run) Writer() io.WriteCloser { return &lineWriter{emit: func(s string) { r.Log.Info(s) }} }

type lineWriter struct {
	mu   sync.Mutex
	buf  []byte
	emit func(string)
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexAny(w.buf, "\r\n")
		if i < 0 {
			return len(p), nil
		}
		if line := strings.TrimRight(string(w.buf[:i]), " \t"); line != "" {
			w.emit(line)
		}
		w.buf = w.buf[i+1:]
	}
}

func (w *lineWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.emit(string(w.buf))
		w.buf = nil
	}
	return nil
}

// ReadLogs replays a log subject after the given sequence. With follow it then
// continues live, without a gap; otherwise it stops at the end present when it began.
func ReadLogs(ctx context.Context, s *store.Stores, subject string, after uint64, follow bool, fn func(records.LogEntry) error) error {
	stream, err := s.JS.Stream(ctx, store.LogStream)
	if err != nil {
		return err
	}
	cfg := jetstream.OrderedConsumerConfig{FilterSubjects: []string{subject}, DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: after + 1}
	if !follow {
		// Without a matching message there is nothing to wait for.
		last, err := stream.GetLastMsgForSubject(ctx, subject)
		if err != nil || last.Sequence <= after {
			return nil
		}
	}
	consumer, err := stream.OrderedConsumer(ctx, cfg)
	if err != nil {
		return err
	}
	info, err := consumer.Info(ctx)
	if err != nil {
		return err
	}
	remaining := info.NumPending + uint64(info.NumAckPending)
	it, err := consumer.Messages()
	if err != nil {
		return err
	}
	defer it.Stop()
	stop := context.AfterFunc(ctx, it.Stop)
	defer stop()
	for follow || remaining > 0 {
		msg, err := it.Next()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		remaining--
		var e records.LogEntry
		if json.Unmarshal(msg.Data(), &e) != nil {
			continue
		}
		if meta, err := msg.Metadata(); err == nil {
			e.Seq = meta.Sequence.Stream
		}
		if err := fn(e); err != nil {
			return err
		}
	}
	return nil
}
