// Package logview shows log lines and follows new ones.
package logview

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"nixmox/internal/records"
	"nixmox/internal/ui/components/theme"
)

// Keep is how many lines an interface holds on to.
const Keep = 2000

type Line struct {
	Time string
	Text string
	Tone theme.Tone
}

type Log struct {
	Title string
	Lines []Line
	Empty string
}

// Add appends an entry and forgets the oldest ones.
func Add(lines []Line, e records.LogEntry) []Line {
	l := Line{Time: e.Time.Local().Format("15:04:05"), Text: e.Message}
	switch e.Level {
	case "ERROR":
		l.Tone = theme.Danger
	case "WARN":
		l.Tone = theme.Warning
	case "DEBUG":
		l.Tone = theme.Muted
	}
	for _, k := range slices.Sorted(maps.Keys(e.Attrs)) {
		l.Text += fmt.Sprintf(" %s=%v", k, e.Attrs[k])
	}
	l.Text = strings.TrimRight(l.Text, "\n")
	if len(lines) >= Keep {
		lines = slices.Clone(lines[len(lines)-Keep+1:])
	}
	return append(lines, l)
}
