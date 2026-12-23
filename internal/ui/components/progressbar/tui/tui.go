// Package tui draws progress bars in a terminal.
package tui

import (
	"strings"

	"nixmox/internal/ui/components/progressbar"
	"nixmox/internal/ui/components/theme"
	"nixmox/internal/ui/kit/term"
)

func Render(c *term.Context, b progressbar.Bar) string {
	spin := theme.Spinner[c.Frame%len(theme.Spinner)]
	out := term.Style(theme.Running).Render(spin+" "+b.Label) + "  " + term.Style(theme.Muted).Render(b.Detail) + "\n"
	if b.Done >= 0 {
		width := min(c.Width-8, 60)
		full := int(min(b.Done, 1) * float64(width))
		out += term.Style(theme.Running).Render(strings.Repeat("━", full)) + term.Style(theme.Muted).Render(strings.Repeat("─", width-full)) + " " + b.Percent() + "\n"
	}
	for i, l := range b.Lines {
		if i == 5 {
			out += term.Style(theme.Muted).Render("  …") + "\n"
			break
		}
		out += "  " + term.Cut(term.Clean(l), c.Width-2) + "\n"
	}
	return out
}
