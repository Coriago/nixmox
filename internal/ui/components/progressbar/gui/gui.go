// Package gui draws progress bars in a browser.
package gui

import (
	"github.com/maxence-charriere/go-app/v11/pkg/app"

	"nixmox/internal/ui/components/progressbar"
	"nixmox/internal/ui/kit/web"
)

func Render(_ *web.Context, b progressbar.Bar) app.UI {
	return app.Section().Class("block", "panel", "progress").Body(
		app.Div().Class("row").Body(
			app.Span().Class("badge", "tone-running").Body(web.Spinner(), app.Text(b.Label)),
			app.Span().Class("muted").Text(b.Detail)),
		app.If(b.Done >= 0, func() app.UI {
			return app.Div().Class("bar", "tone-running").Role("progressbar").Aria("valuenow", b.Percent()).Body(app.Div().Style("width", b.Percent()))
		}),
		app.Ul().Body(web.Each(b.Lines, func(l string) app.UI { return app.Li().Text(l) })))
}
