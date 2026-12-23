// Package facts is a panel of names and values.
package facts

import "nixmox/internal/ui/components/theme"

type Fact struct {
	Name  string
	Value string
	Tone  theme.Tone
	To    string // page to open
}

type Facts struct {
	Title string
	Items []Fact
}

// Add appends a fact unless its value is empty.
func (f *Facts) Add(name, value string, tone ...theme.Tone) {
	if value == "" {
		return
	}
	item := Fact{Name: name, Value: value}
	if len(tone) > 0 {
		item.Tone = tone[0]
	}
	f.Items = append(f.Items, item)
}
