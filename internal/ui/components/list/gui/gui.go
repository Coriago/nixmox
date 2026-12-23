// Package gui draws lists in a browser.
package gui

import (
	"github.com/maxence-charriere/go-app/v11/pkg/app"

	buttons "nixmox/internal/ui/components/button/gui"
	"nixmox/internal/ui/components/list"
	"nixmox/internal/ui/kit/web"
)

func Render(c *web.Context, l list.List) app.UI {
	class := ""
	if len(l.Items) > 0 || l.Empty != "" {
		class = "under"
	}
	return app.Section().Class("block").Body(
		web.Title(l.Title),
		app.If(class != "", func() app.UI {
			return app.Div().Class("panel").Body(
				app.If(len(l.Items) == 0, func() app.UI { return app.Div().Class("empty").Text(l.Empty) }),
				web.Each(l.Items, func(it list.Item) app.UI { return item(c, it) }))
		}),
		app.If(len(l.Buttons) > 0, func() app.UI { return app.Div().Class(class).Body(buttons.Row(c, l.Buttons)) }))
}

func item(c *web.Context, it list.Item) app.UI {
	name := app.UI(app.Span().Text(it.Title))
	if it.To != "" {
		name = app.A().Href(web.Href(it.To)).Text(it.Title)
	}
	return app.Div().Class("item").Body(
		app.Div().Class("what").Body(
			app.Div().Class("name").Body(name, web.Badges(it.Badges)),
			app.If(it.Detail != "", func() app.UI { return app.Div().Class("detail").Text(it.Detail) })),
		buttons.Row(c, it.Buttons))
}
