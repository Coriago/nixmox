// Package gui draws deployment reviews in a browser.
package gui

import (
	"github.com/maxence-charriere/go-app/v11/pkg/app"

	buttons "nixmox/internal/ui/components/button/gui"
	"nixmox/internal/ui/components/diff"
	"nixmox/internal/ui/kit/web"
)

func Render(c *web.Context, d diff.Diff) app.UI {
	return app.Section().Class("block").Body(web.Title(d.Title),
		app.Div().Class("panel", "diff").Body(
			app.Div().Text(d.Summary),
			app.Table().Body(app.TBody().Body(web.Each(d.Changes, func(x diff.Change) app.UI {
				return app.Tr().Body(app.Td().Class(web.Tone(x.Tone)).Text(x.Sign), app.Td().Text(x.Name), app.Td().Class("muted").Text(x.Text))
			}))),
			app.Div().Class("paths").Text("from "+d.From),
			app.Div().Class("paths").Text("to "+d.To),
			buttons.Row(c, d.Buttons)))
}
