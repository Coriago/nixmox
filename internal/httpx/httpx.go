// Package httpx is a small JSON client shared by daemons and interfaces.
package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Error is a response with a non-success status: the request was received and refused.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("%s (HTTP %d)", e.Message, e.Status) }

// UnknownSubmission means a mutation may or may not have happened.
type UnknownSubmission struct{ Err error }

func (e *UnknownSubmission) Error() string {
	return "the request may have been accepted, check before repeating it: " + e.Err.Error()
}
func (e *UnknownSubmission) Unwrap() error { return e.Err }

const maxResponse = 64 << 20

// Do sends in as JSON (nil: no body) and decodes the response into out (may be nil).
func Do(ctx context.Context, c *http.Client, method, url string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	uncertain := func(err error) error {
		if method == http.MethodGet || strings.Contains(err.Error(), "connection refused") {
			return err
		}
		return &UnknownSubmission{err}
	}
	resp, err := c.Do(req)
	if err != nil {
		return uncertain(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &e) != nil || e.Error == "" {
			e.Error = strings.TrimSpace(string(raw))
		}
		if e.Error == "" {
			e.Error = resp.Status
		}
		return &Error{resp.StatusCode, e.Error}
	}
	if err != nil {
		return uncertain(err)
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return uncertain(err)
	}
	return nil
}
