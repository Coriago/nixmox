// Package gui draws files in a browser.
package gui

import (
	"github.com/maxence-charriere/go-app/v11/pkg/app"

	"nixmox/internal/ui/components/code"
	"nixmox/internal/ui/kit/web"
)

func Render(_ *web.Context, f code.Code) app.UI {
	return app.Section().Class("block").Body(web.Title(f.Title), app.Div().Class("panel", "code").Body(app.Pre().Text(f.Text)))
}
