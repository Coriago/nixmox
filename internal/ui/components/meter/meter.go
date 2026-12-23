// Package meter shows live measurements with their recent history.
package meter

import "nixmox/internal/ui/components/theme"

type Meter struct {
	Name    string
	Value   string
	Detail  string
	Used    float64   // 0 to 1; negative when there is no limit
	History []float64 // oldest first
}

type Meters struct {
	Title string
	Items []Meter
	Empty string
}

// Tone warns when little is left.
func (m Meter) Tone() theme.Tone {
	switch {
	case m.Used >= 0.95:
		return theme.Danger
	case m.Used >= 0.85:
		return theme.Warning
	}
	return theme.Running
}

// Scaled returns the last n points of the history as fractions of the limit, or
// of the highest point when there is no limit.
func (m Meter) Scaled(n int) []float64 {
	h := m.History[max(0, len(m.History)-n):]
	top := 1.0
	if m.Used < 0 {
		top = 0
		for _, v := range h {
			top = max(top, v)
		}
	}
	out := make([]float64, len(h))
	for i, v := range h {
		if top > 0 {
			out[i] = min(max(v/top, 0), 1)
		}
	}
	return out
}
