package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nats-io/nats.go"

	"nixmox/internal/features/telemetry"
	"nixmox/internal/records"
	"nixmox/internal/safe"
	"nixmox/internal/store"
	"nixmox/internal/tasks"
)

// sse writes server-sent events; it is safe for concurrent use.
type sse struct {
	mu sync.Mutex
	c  *gin.Context
}

func startSSE(c *gin.Context) *sse {
	h := c.Writer.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	c.Writer.WriteHeader(http.StatusOK)
	c.Writer.Flush()
	return &sse{c: c}
}

func (s *sse) send(event, id string, data any) error {
	raw, ok := data.([]byte)
	if !ok {
		var err error
		if raw, err = json.Marshal(data); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != "" {
		fmt.Fprintf(s.c.Writer, "id: %s\n", id)
	}
	_, err := fmt.Fprintf(s.c.Writer, "event: %s\ndata: %s\n\n", event, raw)
	s.c.Writer.Flush()
	return err
}

// beat detects dead viewers and keeps proxies from closing quiet streams.
func (s *sse) beat(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(15 * time.Second):
			s.mu.Lock()
			_, err := fmt.Fprint(s.c.Writer, ": keepalive\n\n")
			s.c.Writer.Flush()
			s.mu.Unlock()
			if err != nil {
				return err
			}
		}
	}
}

func after(c *gin.Context) uint64 {
	v := c.GetHeader("Last-Event-ID")
	if v == "" {
		v = c.Query("after")
	}
	n, _ := strconv.ParseUint(v, 10, 64)
	return n
}

func (s *Server) logs(c *gin.Context, subject string, follow bool) {
	st, ok := s.stores(c)
	if !ok {
		return
	}
	if !follow {
		items := []records.LogEntry{}
		err := tasks.ReadLogs(c, st, subject, after(c), false, func(e records.LogEntry) error {
			items = append(items, e)
			return nil
		})
		if err != nil {
			fail(c, err)
			return
		}
		c.JSON(http.StatusOK, Page[records.LogEntry]{Items: items})
		return
	}
	out := startSSE(c)
	g, ctx := safe.WithContext(c.Request.Context())
	g.Go(func() error { return out.beat(ctx) })
	g.Go(func() error {
		err := tasks.ReadLogs(ctx, st, subject, after(c), true, func(e records.LogEntry) error {
			return out.send("log", strconv.FormatUint(e.Seq, 10), e)
		})
		if err == nil {
			err = context.Canceled
		}
		return err
	})
	_ = g.Wait()
}

func (s *Server) taskLogs(follow bool) gin.HandlerFunc {
	return func(c *gin.Context) { s.logs(c, tasks.TaskLogSubject(c.Param("id")), follow) }
}

func (s *Server) hostLogs(follow bool) gin.HandlerFunc {
	return func(c *gin.Context) { s.logs(c, tasks.HostLogSubject(c.Param("id")), follow) }
}

// forward relays NATS messages, dropping old ones when the viewer is slow.
func forward(ctx context.Context, nc *nats.Conn, out *sse, event string, subjects ...string) error {
	ch := make(chan *nats.Msg, 16)
	for _, subject := range subjects {
		sub, err := nc.ChanSubscribe(subject, ch)
		if err != nil {
			return err
		}
		defer sub.Unsubscribe()
	}
	if err := nc.Flush(); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case m := <-ch:
			if err := out.send(event, "", m.Data); err != nil {
				return err
			}
		}
	}
}

func (s *Server) metricsStream(c *gin.Context) {
	if _, ok := s.stores(c); !ok {
		return
	}
	id, nc := c.Param("id"), s.d.Link().NC
	out := startSSE(c)
	g, ctx := safe.WithContext(c.Request.Context())
	g.Go(func() error { return out.beat(ctx) })
	g.Go(func() error {
		return forward(ctx, nc, out, "metrics", telemetry.FastSubject(id), telemetry.SlowSubject(id))
	})
	g.Go(func() error {
		time.Sleep(200 * time.Millisecond) // after the subscription
		return nc.Publish(telemetry.PokeSubject(id), nil)
	})
	_ = g.Wait()
}

// taskEvents streams the task record on every change, and live progress.
func (s *Server) taskEvents(c *gin.Context) {
	st, t, ok := s.task(c)
	if !ok {
		return
	}
	out := startSSE(c)
	g, ctx := safe.WithContext(c.Request.Context())
	g.Go(func() error { return out.beat(ctx) })
	g.Go(func() error { return forward(ctx, s.d.Link().NC, out, "progress", "progress."+t.ID) })
	g.Go(func() error {
		return st.Tasks.Watch(ctx, t.ID, func(store.Change) {
			if e, err := st.Tasks.Get(ctx, t.ID); err == nil {
				_ = out.send("task", "", e.Value)
			}
		})
	})
	_ = g.Wait()
}

// changes tells interfaces which records changed, so they refetch only those.
func (s *Server) changes(c *gin.Context) {
	st, ok := s.stores(c)
	if !ok {
		return
	}
	out := startSSE(c)
	g, ctx := safe.WithContext(c.Request.Context())
	g.Go(func() error { return out.beat(ctx) })
	for _, w := range []store.Watcher{st.Members, st.Hosts, st.Tasks, st.Enrollments, st.Discovery, st.Repos, st.RepoStatus, st.Recipes, st.Configurations, st.Installers, st.Removals} {
		g.Go(func() error {
			return w.Watch(ctx, ">", func(ch store.Change) { _ = out.send("change", "", ch) })
		})
	}
	_ = g.Wait()
}
