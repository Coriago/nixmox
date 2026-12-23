// Package tui draws logs in a terminal.
package tui

import (
	"strings"

	"nixmox/internal/ui/components/logview"
	"nixmox/internal/ui/components/theme"
	"nixmox/internal/ui/kit/term"
)

// Render shows the end of the log. The shell gives it the rest of the screen.
func Render(c *term.Context, l logview.Log) string {
	muted := term.Style(theme.Muted)
	out := term.Title(l.Title)
	if len(l.Lines) == 0 {
		return out + "  " + muted.Render(l.Empty) + "\n"
	}
	var rows []string
	for i := len(l.Lines) - 1; i >= 0 && len(rows) < c.LogRows; i-- {
		x := l.Lines[i]
		parts := term.Wrap(x.Text, c.Width-9)
		for n := len(parts) - 1; n >= 0 && len(rows) < c.LogRows; n-- {
			at := "         "
			if n == 0 {
				at = x.Time + " "
			}
			rows = append(rows, muted.Render(at)+term.Style(x.Tone).Render(parts[n]))
		}
	}
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return out + strings.Join(rows, "\n") + "\n"
}
