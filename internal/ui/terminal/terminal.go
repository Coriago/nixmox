// Package terminal runs the console in a terminal.
package terminal

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nixmox/internal/client"
	"nixmox/internal/ui/components/button"
	buttonui "nixmox/internal/ui/components/button/tui"
	"nixmox/internal/ui/components/code"
	codeui "nixmox/internal/ui/components/code/tui"
	"nixmox/internal/ui/components/diff"
	diffui "nixmox/internal/ui/components/diff/tui"
	"nixmox/internal/ui/components/facts"
	factsui "nixmox/internal/ui/components/facts/tui"
	"nixmox/internal/ui/components/form"
	formui "nixmox/internal/ui/components/form/tui"
	"nixmox/internal/ui/components/list"
	listui "nixmox/internal/ui/components/list/tui"
	"nixmox/internal/ui/components/logview"
	logui "nixmox/internal/ui/components/logview/tui"
	"nixmox/internal/ui/components/meter"
	meterui "nixmox/internal/ui/components/meter/tui"
	"nixmox/internal/ui/components/notice"
	noticeui "nixmox/internal/ui/components/notice/tui"
	"nixmox/internal/ui/components/progressbar"
	progressui "nixmox/internal/ui/components/progressbar/tui"
	"nixmox/internal/ui/components/theme"
	"nixmox/internal/ui/console"
	"nixmox/internal/ui/kit/term"
)

type changed struct{}
type tick struct{}

// screen draws the console and turns keys into actions. It keeps only what
// belongs to a terminal: size, focus and scroll position.
type screen struct {
	c             *console.Console
	width, height int
	frame         int
	focus, top    int
	shown         string // page the focus belongs to
	dialog        bool
	targets       []term.Target
	follow        bool // scroll to the focus on the next draw
	content       string
}

// Run shows the console until the operator leaves.
func Run(ctx context.Context, cl *client.Client) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	wake := make(chan struct{}, 1)
	s := &screen{width: 100, height: 30, focus: -1}
	s.c = console.New(ctx, cl, func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	p := tea.NewProgram(s, tea.WithContext(ctx))
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
				p.Send(changed{})
				time.Sleep(30 * time.Millisecond) // enough for a smooth picture
			}
		}
	}()
	_, err := p.Run()
	return err
}

func next() tea.Cmd { return tea.Tick(120*time.Millisecond, func(time.Time) tea.Msg { return tick{} }) }

func (s *screen) Init() tea.Cmd { return next() }

func (s *screen) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch m := msg.(type) {
	case tea.WindowSizeMsg:
		s.width, s.height = m.Width, m.Height
	case tick:
		s.frame++
		cmd = next()
	case tea.PasteMsg:
		s.key("", m.Content)
	case tea.MouseWheelMsg:
		if m.Button == tea.MouseWheelUp {
			s.top -= 3
		} else {
			s.top += 3
		}
	case tea.KeyPressMsg:
		if m.String() == "ctrl+c" || s.key(m.String(), m.Text) {
			return s, tea.Quit
		}
	}
	s.draw()
	return s, cmd
}

// key reports whether the operator wants to leave.
func (s *screen) key(key, text string) bool {
	var t term.Target
	if s.focus >= 0 && s.focus < len(s.targets) {
		t = s.targets[s.focus]
	}
	s.follow = true
	if t.Key != nil && t.Key(key, text) {
		return false
	}
	switch key {
	case "tab", "down":
		s.move(1)
	case "shift+tab", "up":
		s.move(-1)
	case "enter":
		if t.Enter != nil {
			t.Enter()
		} else {
			s.move(1)
		}
	case "esc":
		if v := s.c.View(); v.Dialog != nil || v.Notice != nil {
			s.c.Dismiss()
		} else {
			s.c.Back()
		}
	case "pgdown", "ctrl+d":
		s.top, s.follow = s.top+s.height/2, false
	case "pgup", "ctrl+b":
		s.top, s.follow = s.top-s.height/2, false
	case "q":
		return true
	default:
		if len(key) == 1 && key[0] >= '1' && key[0] <= '9' {
			if tabs := s.c.View().Tabs; int(key[0]-'1') < len(tabs) {
				s.c.Go(tabs[key[0]-'1'].To)
			}
		}
	}
	return false
}

func (s *screen) move(by int) {
	n := len(s.targets)
	if n == 0 {
		return
	}
	if s.focus < 0 && by < 0 {
		s.focus = 0
	}
	s.focus = (s.focus + by + n) % n
}

// draw renders the page and finds the lines to show.
func (s *screen) draw() {
	v := s.c.View()
	if v.Route != s.shown || (v.Dialog != nil) != s.dialog {
		if v.Route != s.shown {
			s.top = 0
		}
		// Nothing has the focus on a new page, so number keys change the page even
		// when it starts with a text field.
		s.shown, s.dialog, s.focus = v.Route, v.Dialog != nil, -1
		if s.dialog {
			s.focus = 0
		}
	}
	width := max(s.width-2, 30)
	muted := term.Style(theme.Muted)

	head := term.Style(theme.Accent).Bold(true).Render("nixmox")
	if v.Cluster != "" {
		head += "  " + term.Clean(v.Cluster)
	}
	head += muted.Render("  on "+term.Clean(v.Host)) + term.Badges(&term.Context{Frame: s.frame}, []theme.Badge{v.Status})
	tabs := ""
	for i, t := range v.Tabs {
		text := fmt.Sprintf(" %d %s ", i+1, t.Label)
		if t.Count > 0 {
			text = fmt.Sprintf(" %d %s (%d) ", i+1, t.Label, t.Count)
		}
		if t.Active {
			text = term.Selected.Render(text)
		} else if t.Count > 0 {
			text = term.Style(theme.Accent).Render(text)
		}
		tabs += text
	}
	top := []string{term.Cut(head, width), term.Cut(tabs, width), ""}
	rows := max(s.height-len(top)-2, 3)

	c := &term.Context{Width: width, Frame: s.frame, Focused: s.focus, Press: s.c.Press, Open: s.c.Go, Set: s.c.Set, LogRows: max(rows-6, 5)}
	body := ""
	if d := v.Dialog; d != nil {
		body = "\n" + strings.Join(term.Wrap(d.Text, width), "\n") + "\n\n"
		no := d.No
		c.Press = func(b button.Button) {
			if b.Key == no.Key {
				s.c.Dismiss()
			} else {
				s.c.Press(b)
			}
		}
		body += buttonui.Row(c, []button.Button{no, d.Yes})
	} else {
		body = page(c, v)
	}
	s.targets = c.Targets
	if s.focus >= len(s.targets) {
		s.focus = len(s.targets) - 1
	}

	lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
	for i, l := range lines {
		if strings.Contains(l, term.Mark) {
			if s.follow {
				if i < s.top+2 {
					s.top = i - 2
				} else if i >= s.top+rows-2 {
					s.top = i - rows + 3
				}
				if i < rows-2 {
					s.top = 0
				}
			}
			lines[i] = strings.ReplaceAll(l, term.Mark, "")
		}
	}
	s.top = max(0, min(s.top, len(lines)-rows))
	view := lines[s.top:min(len(lines), s.top+rows)]
	hint := "↑/↓: move · esc: back · 1-7: pages · q: quit"
	if s.focus >= 0 && s.focus < len(s.targets) && s.targets[s.focus].Hint != "" {
		hint = s.targets[s.focus].Hint + " · " + hint
	}
	if len(lines) > rows {
		hint = fmt.Sprintf("%d%% · ", min(100, (s.top+rows)*100/len(lines))) + hint
	}
	out := append(top, view...)
	for len(out) < s.height-1 {
		out = append(out, "")
	}
	for i := range out {
		out[i] = " " + ansi.Truncate(out[i], width, "…")
	}
	s.content = strings.Join(append(out, " "+muted.Render(term.Cut(hint, width))), "\n")
}

func (s *screen) View() tea.View {
	if s.content == "" {
		s.draw()
	}
	v := tea.NewView(s.content)
	v.AltScreen = true
	v.WindowTitle = "nixmox"
	return v
}

func page(c *term.Context, v console.View) string {
	parts := []string{}
	title := term.Bold.Render(term.Clean(v.Title)) + term.Badges(c, v.Badges)
	if v.Parent != nil {
		title = buttonui.Render(c, button.Button{Label: "‹ " + v.Parent.Label, To: v.Parent.To}) + "  " + title
	}
	parts = append(parts, title+"\n")
	if v.Notice != nil {
		parts = append(parts, noticeui.Render(c, *v.Notice))
	}
	for _, b := range v.Blocks {
		parts = append(parts, render(c, b))
	}
	return strings.Join(parts, "\n")
}

func render(c *term.Context, block any) string {
	switch b := block.(type) {
	case notice.Notice:
		return noticeui.Render(c, b)
	case facts.Facts:
		return factsui.Render(c, b)
	case list.List:
		return listui.Render(c, b)
	case form.Form:
		return formui.Render(c, b)
	case progressbar.Bar:
		return progressui.Render(c, b)
	case meter.Meters:
		return meterui.Render(c, b)
	case logview.Log:
		return logui.Render(c, b)
	case diff.Diff:
		return diffui.Render(c, b)
	case code.Code:
		return codeui.Render(c, b)
	}
	return fmt.Sprintf("cannot draw %T\n", block)
}
