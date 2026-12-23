// Package tui draws deployment reviews in a terminal.
package tui

import (
	buttons "nixmox/internal/ui/components/button/tui"
	"nixmox/internal/ui/components/diff"
	"nixmox/internal/ui/components/theme"
	"nixmox/internal/ui/kit/term"
)

func Render(c *term.Context, d diff.Diff) string {
	muted := term.Style(theme.Muted)
	out := term.Title(d.Title) + "  " + d.Summary + "\n"
	out += "  " + muted.Render(term.Cut("from "+d.From, c.Width-2)) + "\n  " + muted.Render(term.Cut("to   "+d.To, c.Width-2)) + "\n"
	for _, x := range d.Changes {
		out += "  " + term.Style(x.Tone).Render(x.Sign+" "+term.Clean(x.Name)) + "  " + muted.Render(term.Clean(x.Text)) + "\n"
	}
	if len(d.Buttons) > 0 {
		out += term.Indent(buttons.Row(c, d.Buttons), "  ")
	}
	return out
}
