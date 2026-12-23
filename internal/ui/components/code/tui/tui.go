// Package tui draws files in a terminal.
package tui

import (
	"strings"

	"nixmox/internal/ui/components/code"
	"nixmox/internal/ui/components/theme"
	"nixmox/internal/ui/kit/term"
)

func Render(c *term.Context, f code.Code) string {
	out := term.Title(f.Title)
	for _, l := range strings.Split(strings.TrimRight(f.Text, "\n"), "\n") {
		out += term.Style(theme.Muted).Render("│ ") + term.Cut(term.Clean(strings.ReplaceAll(l, "\t", "  ")), c.Width-2) + "\n"
	}
	return out
}
