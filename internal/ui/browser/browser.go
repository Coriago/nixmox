// Package browser runs the console in a web browser.
package browser

import (
	"context"
	"fmt"
	"strings"

	"github.com/maxence-charriere/go-app/v11/pkg/app"

	"nixmox/internal/client"
	"nixmox/internal/ui/components/button"
	buttonui "nixmox/internal/ui/components/button/gui"
	"nixmox/internal/ui/components/code"
	codeui "nixmox/internal/ui/components/code/gui"
	"nixmox/internal/ui/components/diff"
	diffui "nixmox/internal/ui/components/diff/gui"
	"nixmox/internal/ui/components/facts"
	factsui "nixmox/internal/ui/components/facts/gui"
	"nixmox/internal/ui/components/form"
	formui "nixmox/internal/ui/components/form/gui"
	"nixmox/internal/ui/components/list"
	listui "nixmox/internal/ui/components/list/gui"
	"nixmox/internal/ui/components/logview"
	logui "nixmox/internal/ui/components/logview/gui"
	"nixmox/internal/ui/components/meter"
	meterui "nixmox/internal/ui/components/meter/gui"
	"nixmox/internal/ui/components/notice"
	noticeui "nixmox/internal/ui/components/notice/gui"
	"nixmox/internal/ui/components/progressbar"
	progressui "nixmox/internal/ui/components/progressbar/gui"
	"nixmox/internal/ui/console"
	"nixmox/internal/ui/kit/web"
)

// Register adds the console to the application. Pages live below /ui, because the
// API uses the names of its resources.
func Register() {
	page := func() app.Composer { return &screen{} }
	app.Route("/", page)
	app.RouteWithRegexp("^/ui.*", page)
}

// screen draws the console. It keeps only what belongs to a browser: the address
// and the scroll position of logs.
type screen struct {
	app.Compo
	c      *console.Console
	cancel context.CancelFunc
	route  string
	tail   bool
	frame  int
}

func (s *screen) OnMount(ctx app.Context) {
	life, cancel := context.WithCancel(context.Background())
	s.cancel, s.tail = cancel, true
	wake := make(chan struct{}, 1)
	s.c = console.New(life, client.New(app.Window().Get("location").Get("origin").String()), func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	ctx.Async(func() {
		for {
			select {
			case <-life.Done():
				return
			case <-wake:
				ctx.Dispatch(s.changed)
			}
		}
	})
}

func (s *screen) OnDismount() {
	if s.cancel != nil {
		s.cancel()
	}
}

func (s *screen) OnNav(ctx app.Context) {
	if s.c == nil {
		return
	}
	s.route = strings.Trim(strings.TrimPrefix(ctx.Page().URL().Path, "/ui"), "/")
	s.tail = true
	s.c.Go(s.route)
}

// changed draws again. The console opens pages by itself after some actions, and
// the address follows.
func (s *screen) changed(ctx app.Context) {
	if r := s.c.Route(); r != s.route {
		s.route = r
		ctx.Navigate(web.Href(r))
	}
	if log := app.Window().GetElementByID(logui.ID); log.Truthy() {
		s.tail = log.Get("scrollHeight").Float()-log.Get("scrollTop").Float()-log.Get("clientHeight").Float() < 40
	}
	ctx.Defer(func(app.Context) {
		if log := app.Window().GetElementByID(logui.ID); s.tail && log.Truthy() {
			log.Set("scrollTop", log.Get("scrollHeight"))
		}
	})
}

func (s *screen) Render() app.UI {
	if s.c == nil {
		return app.Div().Class("shell").Body(app.P().Class("muted").Text("Loading…"))
	}
	v := s.c.View()
	s.frame++
	c := &web.Context{Press: s.c.Press, Set: s.c.Set, Frame: s.frame}
	return app.Div().Class("shell").Body(
		app.Header().Class("top").Body(
			app.A().Class("brand").Href(web.Href("")).Text("nixmox"),
			app.If(v.Cluster != "", func() app.UI { return app.Strong().Text(v.Cluster) }),
			app.Span().Class("on").Text("on "+v.Host),
			web.Badges(append(v.Badges[:0:0], v.Status))),
		app.Nav().Body(web.Each(v.Tabs, func(t console.Tab) app.UI {
			a := app.A().Href(web.Href(t.To)).Body(app.Text(t.Label),
				app.If(t.Count > 0, func() app.UI { return app.Span().Class("count").Text(t.Count) }))
			if t.Active {
				a = a.Aria("current", "page")
			}
			return a
		})),
		app.Main().Body(
			app.Div().Class("head").Body(
				app.If(v.Parent != nil, func() app.UI {
					return app.A().Class("up").Href(web.Href(v.Parent.To)).Text("‹ " + v.Parent.Label)
				}),
				app.H1().Text(v.Title), web.Badges(v.Badges)),
			app.If(v.Notice != nil, func() app.UI { return noticeui.Render(c, *v.Notice) }),
			web.Each(v.Blocks, func(b any) app.UI { return render(c, b) })),
		app.If(v.Dialog != nil, func() app.UI { return s.dialog(c, *v.Dialog) }))
}

func (s *screen) dialog(c *web.Context, d console.Dialog) app.UI {
	no := &web.Context{Press: func(button.Button) { s.c.Dismiss() }, Frame: s.frame}
	return app.Div().Class("shade").Body(app.Div().Class("dialog").Role("alertdialog").Aria("modal", "true").Body(
		app.P().Text(d.Text),
		app.Div().Class("buttons").Body(buttonui.Render(no, d.No), buttonui.Render(c, d.Yes))))
}

func render(c *web.Context, block any) app.UI {
	switch b := block.(type) {
	case notice.Notice:
		return noticeui.Render(c, b)
	case facts.Facts:
		return factsui.Render(c, b)
	case list.List:
		return listui.Render(c, b)
	case form.Form:
		return formui.Render(c, b)
	case progressbar.Bar:
		return progressui.Render(c, b)
	case meter.Meters:
		return meterui.Render(c, b)
	case logview.Log:
		return logui.Render(c, b)
	case diff.Diff:
		return diffui.Render(c, b)
	case code.Code:
		return codeui.Render(c, b)
	}
	return app.P().Text(fmt.Sprintf("cannot draw %T", block))
}
