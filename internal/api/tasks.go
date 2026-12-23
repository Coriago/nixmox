package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"nixmox/internal/records"
	"nixmox/internal/store"
	"nixmox/internal/tasks"
)

func (s *Server) taskList(c *gin.Context) {
	st, ok := s.stores(c)
	if !ok {
		return
	}
	entries, err := st.Tasks.List(c)
	if err != nil {
		fail(c, err)
		return
	}
	var out []records.Task
	for _, t := range store.Values(entries) {
		if h := c.Query("host"); h != "" && t.HostID != h && t.Owner() != h {
			continue
		}
		if v := c.Query("status"); v != "" && string(t.Status) != v {
			continue
		}
		if v := c.Query("type"); v != "" && t.Type != v {
			continue
		}
		out = append(out, t)
	}
	newestFirst(out)
	page(c, out, func(t records.Task) string { return t.ID })
}

func (s *Server) task(c *gin.Context) (*store.Stores, records.Task, bool) {
	st, ok := s.stores(c)
	if !ok {
		return nil, records.Task{}, false
	}
	e, err := st.Tasks.Get(c, c.Param("id"))
	if err != nil {
		fail(c, err)
		return nil, records.Task{}, false
	}
	return st, e.Value, true
}

func (s *Server) taskShow(c *gin.Context) {
	if _, t, ok := s.task(c); ok {
		c.JSON(http.StatusOK, t)
	}
}

func (s *Server) taskCancel(c *gin.Context) {
	st, t, ok := s.task(c)
	if !ok {
		return
	}
	if t.Status.Done() {
		fail(c, bad("task is already "+string(t.Status)))
		return
	}
	if err := tasks.Cancel(c, st, t.ID); err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusAccepted, t)
}

// taskRetry creates a new task with the same inputs and no inherited progress or approval.
func (s *Server) taskRetry(c *gin.Context) {
	_, t, ok := s.task(c)
	if !ok {
		return
	}
	if !t.Status.Done() {
		fail(c, bad("task is still "+string(t.Status)))
		return
	}
	retry := records.NewTask(t.Owner(), t.Type, t.Inputs, t.Concurrency.ExclusiveResources...)
	retry.Links.RetryOfTaskID = t.ID
	s.submit(c, retry)
}

func (s *Server) taskApprove(c *gin.Context) {
	st, t, ok := s.task(c)
	if !ok {
		return
	}
	in, ok := body[struct {
		OutputID string `json:"outputId"`
	}](c)
	if !ok {
		return
	}
	if t.Status != records.ManualReview || t.Review == nil {
		fail(c, bad("task is not waiting for approval"))
		return
	}
	if in.OutputID != t.Review.OutputID {
		fail(c, bad("approval must name the current review output "+t.Review.OutputID))
		return
	}
	if err := tasks.Approve(c, st, t.ID, in.OutputID); err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusAccepted, t)
}

func (s *Server) taskOutput(c *gin.Context) {
	st, ok := s.stores(c)
	if !ok {
		return
	}
	o, err := st.Outputs.Get(c, c.Param("output"))
	if err == nil && o.Value.TaskID != c.Param("id") {
		err = store.ErrNotFound
	}
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, o.Value)
}
