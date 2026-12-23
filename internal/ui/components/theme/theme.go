// Package theme holds the meaning of colors, shared by both interfaces.
package theme

type Tone string

const (
	Plain   Tone = ""
	Accent  Tone = "accent"
	Running Tone = "running"
	Success Tone = "success"
	Warning Tone = "warning"
	Danger  Tone = "danger"
	Muted   Tone = "muted"
)

// Colors gives every tone one color. Backgrounds are dark in both interfaces.
var Colors = map[Tone]string{
	Plain: "#e6e6e6", Accent: "#f0883e", Running: "#58a6ff", Success: "#56c271",
	Warning: "#e3b341", Danger: "#f47067", Muted: "#8b949e",
}

// Spinner is shown while something is in progress. Both interfaces advance it.
var Spinner = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// Badge is a short colored word, such as a status.
type Badge struct {
	Text string
	Tone Tone
	Busy bool // show a spinner
}
