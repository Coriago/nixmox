// Package gui draws notices in a browser.
package gui

import (
	"github.com/maxence-charriere/go-app/v11/pkg/app"

	buttons "nixmox/internal/ui/components/button/gui"
	"nixmox/internal/ui/components/notice"
	"nixmox/internal/ui/kit/web"
)

func Render(c *web.Context, n notice.Notice) app.UI {
	return app.Section().Class("block", "notice", web.Tone(n.Tone)).Role("status").Body(
		web.Title(n.Title),
		app.If(n.Text != "", func() app.UI { return app.P().Text(n.Text) }),
		buttons.Row(c, n.Buttons))
}
