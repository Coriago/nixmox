// Package tui draws forms in a terminal.
package tui

import (
	"strings"

	buttons "nixmox/internal/ui/components/button/tui"
	"nixmox/internal/ui/components/form"
	"nixmox/internal/ui/components/theme"
	"nixmox/internal/ui/kit/term"
)

func Render(c *term.Context, f form.Form) string {
	muted := term.Style(theme.Muted)
	out := term.Title(f.Title)
	return c.Narrow(2, func(c *term.Context) string {
		body := ""
		if f.Help != "" {
			body += muted.Render(strings.Join(term.Wrap(f.Help, c.Width), "\n")) + "\n"
		}
		for _, x := range f.Fields {
			body += field(c, f.ID, x)
			note, style := x.Help, muted
			if x.Problem != "" {
				note, style = x.Problem, term.Style(theme.Warning)
			}
			if x.Loading {
				note = theme.Spinner[c.Frame%len(theme.Spinner)] + " waiting for the options"
			}
			if note != "" {
				body += "  " + style.Render(strings.Join(term.Wrap(note, c.Width-2), "\n  ")) + "\n"
			}
		}
		if body+buttons.Row(&term.Context{Width: c.Width, Focused: -1}, f.Buttons) == "" {
			return out
		}
		return out + term.Indent(body+buttons.Row(c, f.Buttons), "  ")
	})
}

func field(c *term.Context, id string, f form.Field) string {
	set := func(v any) { c.Set(id, f.Name, v) }
	label := term.Clean(f.Label) + ": "
	switch f.Kind {
	case form.Bool:
		box := "[ ] "
		if f.Checked() {
			box = "[x] "
		}
		toggle := func() { set(!f.Checked()) }
		return line(c, "", box+term.Clean(f.Label), term.Target{Enter: toggle, Key: space(toggle), Hint: "space: change"})
	case form.Multi:
		out := term.Clean(f.Label) + ":\n"
		for i, o := range f.Options {
			box := "[ ] "
			if f.Chosen(o) {
				box = "[x] "
			}
			toggle := func() { set(f.Pick(i)) }
			out += "  " + line(c, "", box+term.Clean(o.Label), term.Target{Enter: toggle, Key: space(toggle), Hint: "space: change"})
		}
		return out
	case form.Select:
		value := term.Clean(f.Summary())
		if value == "" {
			value = "choose…"
		}
		return line(c, label, "‹ "+term.Cut(value, c.Width-len(label)-4)+" ›", term.Target{
			Enter: func() { set(f.Step(1)) },
			Key: func(key, _ string) bool {
				switch key {
				case "left":
					set(f.Step(-1))
				case "right", "space":
					set(f.Step(1))
				default:
					return false
				}
				return true
			}, Hint: "←/→: choose"})
	}
	value := term.Clean(f.Summary())
	target := term.Target{Key: func(key, text string) bool {
		old := []rune(f.Text())
		switch {
		case text != "":
			set(string(old) + term.Clean(text))
		case key == "backspace" && len(old) > 0:
			set(string(old[:len(old)-1]))
		case key == "ctrl+u":
			set("")
		default:
			return key == "backspace"
		}
		return true
	}, Hint: "type to change · ctrl+u: clear"}
	if c.Focus(target) {
		return term.Mark + label + term.Style(theme.Accent).Underline(true).Render(value) + term.Selected.Render(" ") + "\n"
	}
	return label + term.Style(theme.Plain).Underline(true).Render(value+strings.Repeat(" ", max(0, 24-len([]rune(value))))) + "\n"
}

func line(c *term.Context, label, value string, t term.Target) string {
	if c.Focus(t) {
		return term.Mark + label + term.Selected.Render(value) + "\n"
	}
	return label + value + "\n"
}

func space(fn func()) func(string, string) bool {
	return func(key, _ string) bool {
		if key == "space" {
			fn()
			return true
		}
		return false
	}
}
