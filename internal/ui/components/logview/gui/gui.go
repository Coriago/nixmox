// Package gui draws logs in a browser.
package gui

import (
	"github.com/maxence-charriere/go-app/v11/pkg/app"

	"nixmox/internal/ui/components/logview"
	"nixmox/internal/ui/kit/web"
)

// ID is the element that scrolls.
const ID = "log"

func Render(_ *web.Context, l logview.Log) app.UI {
	return app.Section().Class("block").Body(web.Title(l.Title),
		app.Div().ID(ID).Class("panel", "log").TabIndex(0).Body(
			app.If(len(l.Lines) == 0, func() app.UI { return app.Span().Class("muted").Text(l.Empty) }),
			web.Each(l.Lines, func(x logview.Line) app.UI {
				return app.Div().Body(app.Time().Text(x.Time), app.Span().Class(web.Tone(x.Tone)).Text(x.Text))
			})))
}
