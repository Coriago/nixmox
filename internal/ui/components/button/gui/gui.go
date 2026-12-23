// Package gui draws buttons in a browser.
package gui

import (
	"github.com/maxence-charriere/go-app/v11/pkg/app"

	"nixmox/internal/ui/components/button"
	"nixmox/internal/ui/kit/web"
)

func Render(c *web.Context, b button.Button) app.UI {
	if b.Run == nil && b.Usable() && b.Confirm == "" && b.To != "" {
		return app.A().Class("button", web.Tone(b.Tone)).Href(web.Href(b.To)).Text(b.Label)
	}
	return app.Button().Type("button").Class("button", web.Tone(b.Tone)).Disabled(!b.Usable()).Title(b.Disabled).
		OnClick(func(app.Context, app.Event) { c.Press(b) }, c.Now()).
		Body(app.If(b.Busy, web.Spinner), app.Text(b.Label))
}

func Row(c *web.Context, list []button.Button) app.UI {
	return app.If(len(list) > 0, func() app.UI {
		return app.Div().Class("buttons").Body(web.Each(list, func(b button.Button) app.UI { return Render(c, b) }))
	})
}
