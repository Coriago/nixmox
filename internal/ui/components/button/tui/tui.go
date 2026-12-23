// Package tui draws buttons in a terminal.
package tui

import (
	"github.com/charmbracelet/x/ansi"

	"nixmox/internal/ui/components/button"
	"nixmox/internal/ui/components/theme"
	"nixmox/internal/ui/kit/term"
)

func Render(c *term.Context, b button.Button) string {
	text := "[ " + term.Clean(b.Label) + " ]"
	if b.Busy {
		text = "[ " + theme.Spinner[c.Frame%len(theme.Spinner)] + " " + term.Clean(b.Label) + " ]"
	}
	if !b.Usable() {
		return term.Style(theme.Muted).Render(text)
	}
	if c.Focus(term.Target{Enter: func() { c.Press(b) }, Hint: "enter: " + b.Label}) {
		return term.Mark + term.Selected.Render(text)
	}
	return term.Style(b.Tone).Render(text)
}

// Row places buttons next to each other, on as many lines as needed.
func Row(c *term.Context, list []button.Button) string {
	out, width := "", 0
	for _, b := range list {
		s := Render(c, b)
		w := ansi.StringWidth(s)
		if width > 0 && width+w+1 > c.Width {
			out, width = out+"\n", 0
		} else if width > 0 {
			out, width = out+" ", width+1
		}
		out, width = out+s, width+w
	}
	if out != "" {
		out += "\n"
	}
	return out
}
