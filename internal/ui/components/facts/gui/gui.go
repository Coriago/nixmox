// Package gui draws facts in a browser.
package gui

import (
	"github.com/maxence-charriere/go-app/v11/pkg/app"

	"nixmox/internal/ui/components/facts"
	"nixmox/internal/ui/kit/web"
)

func Render(_ *web.Context, f facts.Facts) app.UI {
	var rows []app.UI
	for _, it := range f.Items {
		value := app.UI(app.Text(it.Value))
		if it.To != "" {
			value = app.A().Href(web.Href(it.To)).Text(it.Value)
		}
		rows = append(rows, app.Dt().Text(it.Name), app.Dd().Class(web.Tone(it.Tone)).Body(value))
	}
	return app.Section().Class("block").Body(web.Title(f.Title), app.Dl().Class("panel").Body(rows...))
}
