// Package tui draws notices in a terminal.
package tui

import (
	"strings"

	buttons "nixmox/internal/ui/components/button/tui"
	"nixmox/internal/ui/components/notice"
	"nixmox/internal/ui/kit/term"
)

func Render(c *term.Context, n notice.Notice) string {
	style := term.Style(n.Tone)
	return c.Narrow(2, func(c *term.Context) string {
		body := style.Bold(true).Render(term.Clean(n.Title)) + "\n"
		if n.Text != "" {
			body += strings.Join(term.Wrap(n.Text, c.Width), "\n") + "\n"
		}
		return term.Indent(body+buttons.Row(c, n.Buttons), style.Render("┃")+" ")
	})
}
