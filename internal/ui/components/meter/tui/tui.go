// Package tui draws measurements in a terminal.
package tui

import (
	"strings"

	"nixmox/internal/ui/components/meter"
	"nixmox/internal/ui/components/theme"
	"nixmox/internal/ui/kit/term"
)

var bars = []rune("▁▂▃▄▅▆▇█")

func Render(c *term.Context, m meter.Meters) string {
	out := term.Title(m.Title)
	if len(m.Items) == 0 {
		return out + "  " + term.Style(theme.Muted).Render(m.Empty) + "\n"
	}
	names, values := 0, 0
	for _, it := range m.Items {
		names, values = max(names, len([]rune(it.Name))), max(values, len([]rune(it.Value)))
	}
	names = min(names, c.Width/3)
	const chart = 20
	for _, it := range m.Items {
		style := term.Style(it.Tone())
		picture := ""
		if len(it.History) > 0 {
			for _, v := range it.Scaled(chart) {
				picture += string(bars[int(v*float64(len(bars)-1)+0.5)])
			}
			picture = strings.Repeat(" ", chart-len([]rune(picture))) + style.Render(picture)
		} else if it.Used >= 0 {
			full := int(min(it.Used, 1)*chart + 0.5)
			picture = style.Render(strings.Repeat("━", full)) + term.Style(theme.Muted).Render(strings.Repeat("─", chart-full))
		}
		name := term.Cut(term.Clean(it.Name), names)
		out += "  " + name + strings.Repeat(" ", names-len([]rune(name))) + "  " + picture + "  " +
			strings.Repeat(" ", values-len([]rune(it.Value))) + term.Bold.Render(it.Value) + "  " +
			term.Style(theme.Muted).Render(term.Cut(term.Clean(it.Detail), c.Width-names-values-chart-8)) + "\n"
	}
	return out
}
