// Package term is what the terminal renderers of all components share: styles,
// and a context that collects what can be focused while a page is drawn.
package term

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nixmox/internal/ui/components/button"
	"nixmox/internal/ui/components/theme"
)

// Target is something that can have the focus. It handles its own keys.
type Target struct {
	Enter func()
	// Key gets every key while focused, and reports whether it used it. Text is set
	// for printable characters and pasted text.
	Key  func(key, text string) bool
	Hint string
}

// Context is passed to every renderer.
type Context struct {
	Width   int
	Frame   int // of the spinner
	Focused int
	Targets []Target
	Press   func(button.Button)
	Open    func(page string)
	Set     func(form, field string, value any)
	LogRows int
}

// Mark stands before the focused element, so the shell can scroll to it.
const Mark = "\u2060\u2060"

// Focus registers a target and reports whether it has the focus.
func (c *Context) Focus(t Target) bool {
	c.Targets = append(c.Targets, t)
	return len(c.Targets)-1 == c.Focused
}

// Narrow returns a context for content that is indented by n cells.
func (c *Context) Narrow(n int, draw func(*Context) string) string {
	c.Width -= n
	defer func() { c.Width += n }()
	return draw(c)
}

func Style(t theme.Tone) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Colors[t]))
}

var (
	Bold     = lipgloss.NewStyle().Bold(true)
	Selected = lipgloss.NewStyle().Foreground(lipgloss.Color("#1b1b1b")).Background(lipgloss.Color(theme.Colors[theme.Accent])).Bold(true)
)

// Clean removes control sequences from text that others wrote.
func Clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return ' '
		}
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, ansi.Strip(s))
}

func Cut(s string, width int) string { return ansi.Truncate(s, max(width, 1), "…") }

// Wrap breaks text into lines, keeping its own line breaks.
func Wrap(s string, width int) []string {
	var out []string
	for _, l := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		out = append(out, strings.Split(ansi.Wrap(Clean(l), max(width, 10), ""), "\n")...)
	}
	return out
}

func Title(s string) string {
	if s == "" {
		return ""
	}
	return Bold.Render(Clean(s)) + "\n"
}

func Badges(c *Context, list []theme.Badge) string {
	out := ""
	for _, b := range list {
		text := b.Text
		if b.Busy {
			text = theme.Spinner[c.Frame%len(theme.Spinner)] + " " + text
		}
		out += "  " + Style(b.Tone).Render(Clean(text))
	}
	return out
}

func Indent(s, prefix string) string {
	return prefix + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n"+prefix) + "\n"
}
