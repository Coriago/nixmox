// Package api is the HTTP surface. Handlers validate, read or write records and
// return; the work happens in tasks and controllers.
package api

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"

	"nixmox/internal/daemon"
	"nixmox/internal/features/catalog"
	"nixmox/internal/features/enrollment"
	"nixmox/internal/features/wifi"
	"nixmox/internal/httpx"
	"nixmox/internal/loop"
	"nixmox/internal/records"
	"nixmox/internal/store"
	"nixmox/internal/tasks"
	"nixmox/internal/wire"
)

type Server struct {
	d       *daemon.Daemon
	tasks   *tasks.Registry
	catalog *catalog.Catalog
	extra   []func(*gin.Engine)
}

func New(d *daemon.Daemon, g *tasks.Registry, c *catalog.Catalog, extra ...func(*gin.Engine)) *Server {
	return &Server{d: d, tasks: g, catalog: c, extra: extra}
}

// Component serves the API for the whole life of the daemon.
func (s *Server) Component() daemon.Component {
	return daemon.Component{Name: "api", Run: func(ctx context.Context, d *daemon.Daemon) error {
		// Streams end when the daemon stops, so shutdown does not wait for viewers.
		srv := &http.Server{Addr: d.Config.Listen, Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
		srv.RegisterOnShutdown(func() {})
		done := make(chan error, 1)
		go func() { done <- srv.ListenAndServe() }()
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if srv.Shutdown(sctx) != nil {
				srv.Close()
			}
			return nil
		}
	}}
}

func (s *Server) Handler() http.Handler {
	r := gin.New()
	r.Use(gin.Recovery(), otelgin.Middleware("nixmox"), sameOrigin, limitBody)
	r.GET("/health", s.health)

	r.GET("/cluster", s.clusterShow)
	r.POST("/cluster", s.clusterCreate)
	r.POST("/cluster/destroy", s.clusterDestroy)
	r.POST("/cluster/recover", s.clusterRecover)
	r.POST("/cluster/seed", s.clusterSeed)
	r.GET("/cluster/quorum", s.clusterQuorum)

	r.GET("/hosts", s.hostList)
	r.GET("/hosts/:id", s.hostShow)
	r.POST("/hosts/:id/promote", s.membership(records.TaskPromotion))
	r.POST("/hosts/:id/demote", s.membership(records.TaskDemotion))
	r.POST("/hosts/:id/remove", s.membership(records.TaskRemoval))
	r.POST("/hosts/:id/reboot", s.power(records.TaskReboot))
	r.POST("/hosts/:id/shutdown", s.power(records.TaskShutdown))
	r.POST("/hosts/:id/restart-daemon", s.power(records.TaskDaemonRestart))
	r.GET("/hosts/:id/metrics/stream", s.metricsStream)
	r.GET("/hosts/:id/logs", s.hostLogs(false))
	r.GET("/hosts/:id/logs/stream", s.hostLogs(true))
	r.GET("/removals", s.removalList)
	r.GET("/removals/:id", s.removalShow)
	r.DELETE("/removals/:id", s.removalClear)

	r.GET("/discovery", s.discoveryList)
	r.GET("/enrollment", s.enrollmentList)
	r.POST("/enrollment/request", s.enrollmentRequest)
	r.GET("/enrollment/:id", s.enrollmentShow)
	r.POST("/enrollment/:id/approve", s.enrollmentDecide(true))
	r.POST("/enrollment/:id/reject", s.enrollmentDecide(false))
	r.POST("/internal/enrollment/request", s.internalRequest)
	r.POST("/internal/enrollment/add", s.internalAdd)
	r.POST("/internal/enrollment/confirm", s.internalConfirm)

	r.GET("/tasks", s.taskList)
	r.GET("/tasks/:id", s.taskShow)
	r.POST("/tasks/:id/cancel", s.taskCancel)
	r.POST("/tasks/:id/retry", s.taskRetry)
	r.POST("/tasks/:id/approve", s.taskApprove)
	r.GET("/tasks/:id/outputs/:output", s.taskOutput)
	r.GET("/tasks/:id/logs", s.taskLogs(false))
	r.GET("/tasks/:id/logs/stream", s.taskLogs(true))
	r.GET("/tasks/:id/events", s.taskEvents)
	r.GET("/events", s.changes)

	s.catalogRoutes(r)
	for _, add := range s.extra {
		add(r)
	}
	return r
}

// sameOrigin stops other websites from driving the unauthenticated API through
// an operator's browser.
func sameOrigin(c *gin.Context) {
	if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
		if site := c.GetHeader("Sec-Fetch-Site"); site == "cross-site" || site == "same-site" {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "cross-origin request refused"})
			return
		}
	}
	c.Next()
}

func limitBody(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
	c.Next()
}

var errBadRequest = errors.New("bad request")

type badRequest struct{ error }

func (badRequest) Is(target error) bool { return target == errBadRequest }

func bad(message string) error { return badRequest{errors.New(message)} }

func fail(c *gin.Context, err error) {
	status := http.StatusInternalServerError
	var remote *httpx.Error
	switch {
	case errors.Is(err, errBadRequest), errors.Is(err, catalog.ErrInvalid):
		status = http.StatusBadRequest
	case errors.Is(err, store.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, store.ErrConflict), errors.Is(err, store.ErrExists), errors.Is(err, enrollment.ErrRefused), errors.Is(err, daemon.ErrUnjoined), errors.Is(err, wifi.ErrUnavailable):
		status = http.StatusConflict
	case errors.As(err, &remote):
		status = remote.Status
	case errors.Is(err, context.DeadlineExceeded):
		status = http.StatusServiceUnavailable
	}
	c.AbortWithStatusJSON(status, gin.H{"error": err.Error()})
}

func body[T any](c *gin.Context) (T, bool) {
	var v T
	if c.Request.ContentLength == 0 {
		return v, true
	}
	if err := c.ShouldBindJSON(&v); err != nil {
		fail(c, bad("invalid request body: "+err.Error()))
		return v, false
	}
	return v, true
}

// stores fetches the shared records or answers the request with the reason.
func (s *Server) stores(c *gin.Context) (*store.Stores, bool) {
	st, err := s.d.Stores()
	if err != nil {
		if !errors.Is(err, daemon.ErrUnjoined) {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": err.Error()})
			return nil, false
		}
		fail(c, err)
		return nil, false
	}
	return st, true
}

type Page[T any] = wire.Page[T]

// page applies ?limit= and ?cursor= to items ordered by key.
func page[T any](c *gin.Context, items []T, key func(T) string) {
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "200"))
	limit = max(1, min(limit, 500))
	if cursor := c.Query("cursor"); cursor != "" {
		for i, it := range items {
			if key(it) == cursor {
				items = items[i+1:]
				break
			}
		}
	}
	p := Page[T]{Items: items}
	if len(items) > limit {
		p.Items = items[:limit]
		p.Next = key(items[limit-1])
	}
	if p.Items == nil {
		p.Items = []T{}
	}
	c.JSON(http.StatusOK, p)
}

// submit creates a task after checking that its host exists.
func (s *Server) submit(c *gin.Context, t records.Task) {
	st, ok := s.stores(c)
	if !ok {
		return
	}
	if owner := t.Owner(); owner != records.ClusterOwner {
		if _, err := st.Members.Get(c, owner); err != nil {
			fail(c, err)
			return
		}
	}
	created, err := s.tasks.Submit(c, st, t)
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusAccepted, created)
}

func newestFirst(list []records.Task) {
	sort.SliceStable(list, func(i, j int) bool { return list[i].CreatedAt.After(list[j].CreatedAt) })
}

// awaitJoined lets create and destroy answer with a usable result.
func (s *Server) awaitState(ctx context.Context, want func(daemon.State) bool) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	return loop.Until(ctx, 100*time.Millisecond, func(context.Context) (bool, error) { return want(s.d.State()), nil })
}
