// Package safe contains panic isolation for goroutines.
package safe

import (
	"context"
	"fmt"
	"runtime/debug"

	"golang.org/x/sync/errgroup"
)

// Call runs fn and turns a panic into an error.
func Call(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
	}()
	return fn()
}

// Group is an errgroup whose goroutines cannot crash the process.
type Group struct{ g *errgroup.Group }

func WithContext(ctx context.Context) (*Group, context.Context) {
	g, ctx := errgroup.WithContext(ctx)
	return &Group{g}, ctx
}

func (g *Group) Go(fn func() error) { g.g.Go(func() error { return Call(fn) }) }
func (g *Group) Wait() error        { return g.g.Wait() }
