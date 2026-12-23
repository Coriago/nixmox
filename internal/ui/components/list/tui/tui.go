// Package tui draws lists in a terminal.
package tui

import (
	"strings"

	buttons "nixmox/internal/ui/components/button/tui"
	"nixmox/internal/ui/components/list"
	"nixmox/internal/ui/components/theme"
	"nixmox/internal/ui/kit/term"
)

func Render(c *term.Context, l list.List) string {
	var out strings.Builder
	out.WriteString(term.Title(l.Title))
	if len(l.Items) == 0 && l.Empty != "" {
		out.WriteString("  " + term.Style(theme.Muted).Render(l.Empty) + "\n")
	}
	for _, it := range l.Items {
		head := term.Cut(term.Clean(it.Title), c.Width-4)
		mark := "  "
		if it.To != "" {
			if c.Focus(term.Target{Enter: func() { c.Open(it.To) }, Hint: "enter: open"}) {
				mark, head = term.Mark+term.Style(theme.Accent).Render("› "), term.Selected.Render(head)
			} else {
				head = term.Bold.Render(head)
			}
		}
		out.WriteString(mark + head + term.Badges(c, it.Badges) + "\n")
		if it.Detail != "" {
			for _, line := range term.Wrap(it.Detail, c.Width-4) {
				out.WriteString("    " + term.Style(theme.Muted).Render(line) + "\n")
			}
		}
		if len(it.Buttons) > 0 {
			out.WriteString(c.Narrow(4, func(c *term.Context) string { return term.Indent(buttons.Row(c, it.Buttons), "    ") }))
		}
	}
	if len(l.Buttons) > 0 {
		out.WriteString(c.Narrow(2, func(c *term.Context) string { return term.Indent(buttons.Row(c, l.Buttons), "  ") }))
	}
	return out.String()
}
