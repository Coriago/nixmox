// Package web is what the browser renderers of all components share.
package web

import (
	_ "embed"
	"fmt"
	"strings"

	"github.com/maxence-charriere/go-app/v11/pkg/app"

	"nixmox/internal/ui/components/button"
	"nixmox/internal/ui/components/theme"
)

//go:embed style.css
var style string

// Style is the stylesheet, with the shared colors as variables.
func Style() string {
	var vars strings.Builder
	for _, t := range []theme.Tone{theme.Plain, theme.Accent, theme.Running, theme.Success, theme.Warning, theme.Danger, theme.Muted} {
		name := string(t)
		if name == "" {
			name = "plain"
		}
		fmt.Fprintf(&vars, "--%s:%s;", name, theme.Colors[t])
	}
	return ":root{" + vars.String() + "}\n" + style
}

// Context is passed to every renderer.
type Context struct {
	Press func(button.Button)
	Set   func(form, field string, value any)
	Frame int // counts renders
}

// Now binds an event handler to this render. Without it go-app keeps the first
// handler of an element, which acts on what the page showed back then.
func (c *Context) Now() app.EventOption { return app.EventScope(c.Frame) }

// Href is the address of a console page.
func Href(page string) string { return "/ui/" + page }

func Tone(t theme.Tone) string {
	if t == "" {
		return "plain"
	}
	return "tone-" + string(t)
}

func Title(s string) app.UI {
	return app.If(s != "", func() app.UI { return app.H2().Text(s) })
}

func Badges(list []theme.Badge) app.UI {
	return app.Span().Class("badges").Body(app.Range(list).Slice(func(i int) app.UI {
		b := list[i]
		return app.Span().Class("badge", Tone(b.Tone)).Body(
			app.If(b.Busy, func() app.UI { return Spinner() }), app.Text(b.Text))
	}))
}

func Spinner() app.UI { return app.Span().Class("spinner").Aria("hidden", "true") }

func Each[T any](items []T, draw func(T) app.UI) app.UI {
	return app.Range(items).Slice(func(i int) app.UI { return draw(items[i]) })
}
