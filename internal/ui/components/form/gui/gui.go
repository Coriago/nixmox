// Package gui draws forms in a browser.
package gui

import (
	"strconv"

	"github.com/maxence-charriere/go-app/v11/pkg/app"

	"nixmox/internal/records"
	buttons "nixmox/internal/ui/components/button/gui"
	"nixmox/internal/ui/components/form"
	"nixmox/internal/ui/kit/web"
)

func Render(c *web.Context, f form.Form) app.UI {
	return app.Section().Class("block").Body(
		web.Title(f.Title),
		app.Div().Class("panel").Body(app.Form().Attr("autocomplete", "off").
			OnSubmit(func(_ app.Context, e app.Event) {
				e.PreventDefault()
				if len(f.Buttons) > 0 && len(f.Fields) > 0 {
					c.Press(f.Buttons[0])
				}
			}, c.Now()).
			Body(
				app.If(f.Help != "", func() app.UI { return app.Div().Class("muted").Text(f.Help) }),
				web.Each(f.Fields, func(x form.Field) app.UI { return field(c, f.ID, x) }),
				buttons.Row(c, f.Buttons))))
}

func field(c *web.Context, formID string, f form.Field) app.UI {
	id := formID + "/" + f.Name
	set := func(v any) { c.Set(formID, f.Name, v) }
	note := app.Div().Body(
		app.If(f.Loading, func() app.UI {
			return app.Span().Class("badge", "help").Body(web.Spinner(), app.Text("waiting for the options"))
		}).ElseIf(f.Problem != "", func() app.UI {
			return app.Div().Class("problem").Text(f.Problem)
		}).ElseIf(f.Help != "", func() app.UI {
			return app.Div().Class("help").Text(f.Help)
		}))
	switch f.Kind {
	case form.Bool:
		return app.Div().Class("field").Body(check(c, id, f.Label, f.Checked(), func() { set(!f.Checked()) }), note)
	case form.Multi:
		return app.Div().Class("field").Role("group").Aria("label", f.Label).Body(
			app.Div().Class("label").Text(f.Label),
			app.Range(f.Options).Slice(func(i int) app.UI {
				return check(c, id+"/"+strconv.Itoa(i), f.Options[i].Label, f.Chosen(f.Options[i]), func() { set(f.Pick(i)) })
			}), note)
	case form.Select:
		i := f.Index()
		return app.Div().Class("field").Body(
			app.Label().For(id).Text(f.Label),
			app.Select().ID(id).Disabled(len(f.Options) == 0).
				OnChange(func(ctx app.Context, _ app.Event) {
					if n, err := strconv.Atoi(ctx.JSSrc().Get("value").String()); err == nil && n >= 0 {
						set(f.Pick(n))
					}
				}, c.Now()).
				Body(
					app.If(i < 0, func() app.UI { return app.Option().Value("-1").Selected(true).Text("Choose…") }),
					app.Range(f.Options).Slice(func(n int) app.UI { return choice(n, f.Options[n], n == i) })),
			note)
	}
	kind := "text"
	if f.Kind == form.Password {
		kind = "password"
	}
	return app.Div().Class("field").Body(
		app.Label().For(id).Text(f.Label),
		app.Input().ID(id).Type(kind).Value(f.Text()).Attr("autocomplete", "off").Attr("spellcheck", "false").
			OnInput(func(ctx app.Context, _ app.Event) { set(ctx.JSSrc().Get("value").String()) }, c.Now()),
		note)
}

func choice(n int, o records.FieldOption, selected bool) app.UI {
	return app.Option().Value(strconv.Itoa(n)).Selected(selected).Text(o.Label)
}

func check(c *web.Context, id, label string, on bool, toggle func()) app.UI {
	return app.Label().Class("check").Body(
		app.Input().ID(id).Type("checkbox").Checked(on).OnChange(func(app.Context, app.Event) { toggle() }, c.Now()),
		app.Span().Text(label))
}
