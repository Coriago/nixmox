// Package gui draws measurements in a browser.
package gui

import (
	"fmt"
	"strings"

	"github.com/maxence-charriere/go-app/v11/pkg/app"

	"nixmox/internal/ui/components/meter"
	"nixmox/internal/ui/kit/web"
)

const points = 90

func Render(_ *web.Context, m meter.Meters) app.UI {
	return app.Section().Class("block").Body(
		web.Title(m.Title),
		app.If(len(m.Items) == 0, func() app.UI { return app.Div().Class("panel", "empty").Text(m.Empty) }),
		app.Div().Class("meters").Body(web.Each(m.Items, one)))
}

func one(m meter.Meter) app.UI {
	picture := app.UI(app.Div().Class("bar", web.Tone(m.Tone())).Body(app.Div().Style("width", fmt.Sprintf("%.0f%%", m.Used*100))))
	if len(m.History) > 0 {
		picture = app.Raw(chart(m))
	}
	return app.Div().Class("panel", "meter").Body(
		app.Div().Class("row").Body(app.Span().Title(m.Name).Text(m.Name), app.Strong().Text(m.Value)),
		picture,
		app.Div().Class("detail").Text(m.Detail))
}

// chart is a filled line; the newest point is at the right.
func chart(m meter.Meter) string {
	h := m.Scaled(points)
	var line strings.Builder
	x := func(i int) float64 { return float64(points-len(h)+i) / (points - 1) * 100 }
	for i, v := range h {
		fmt.Fprintf(&line, "%.1f,%.1f ", x(i), 35-v*33)
	}
	return fmt.Sprintf(`<svg viewBox="0 0 100 36" preserveAspectRatio="none" aria-hidden="true"><polygon fill="currentColor" opacity=".16" points="%.1f,36 %s100,36"/><polyline fill="none" stroke="currentColor" stroke-width="1.5" vector-effect="non-scaling-stroke" points="%s"/></svg>`,
		x(0), line.String(), line.String())
}
