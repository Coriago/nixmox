// Package tui draws facts in a terminal.
package tui

import (
	"strings"

	"nixmox/internal/ui/components/facts"
	"nixmox/internal/ui/components/theme"
	"nixmox/internal/ui/kit/term"
)

func Render(c *term.Context, f facts.Facts) string {
	names := 0
	for _, it := range f.Items {
		names = max(names, len([]rune(it.Name)))
	}
	names = min(names, c.Width/2)
	out := term.Title(f.Title)
	for _, it := range f.Items {
		name := term.Cut(term.Clean(it.Name), names)
		value := strings.Join(term.Wrap(it.Value, c.Width-names-4), "\n"+strings.Repeat(" ", names+4))
		style := term.Style(it.Tone)
		if it.To != "" {
			if c.Focus(term.Target{Enter: func() { c.Open(it.To) }, Hint: "enter: open"}) {
				value = term.Mark + term.Selected.Render(value)
			} else {
				value = style.Underline(true).Render(value)
			}
		} else {
			value = style.Render(value)
		}
		out += "  " + term.Style(theme.Muted).Render(name+strings.Repeat(" ", names-len([]rune(name)))) + "  " + value + "\n"
	}
	return out
}
