// Package form asks for values. Drafts live in the application state, so both
// interfaces only show fields and report changes.
package form

import (
	"fmt"
	"slices"
	"strings"

	"nixmox/internal/records"
	"nixmox/internal/ui/components/button"
)

type Kind string

const (
	Text     Kind = "text"
	Password Kind = "password"
	Select   Kind = "select"
	Multi    Kind = "multiselect"
	Bool     Kind = "boolean"
)

type Field struct {
	Name    string
	Label   string
	Help    string
	Kind    Kind
	Value   any
	Options []records.FieldOption
	Loading bool
	Problem string
}

type Form struct {
	ID      string
	Title   string
	Help    string
	Fields  []Field
	Buttons []button.Button
}

// Changed reports a new value of a field.
type Changed func(form, field string, value any)

func same(a, b any) bool { return fmt.Sprint(a) == fmt.Sprint(b) }

// Text is the current value of a text field.
func (f Field) Text() string {
	if f.Value == nil {
		return ""
	}
	return fmt.Sprint(f.Value)
}

func (f Field) Checked() bool { return f.Value == true }

func (f Field) list() []any {
	switch v := f.Value.(type) {
	case []any:
		return v
	case []string:
		out := make([]any, len(v))
		for i := range v {
			out[i] = v[i]
		}
		return out
	}
	return nil
}

// Chosen tells whether an option is selected.
func (f Field) Chosen(o records.FieldOption) bool {
	if f.Kind == Multi {
		return slices.ContainsFunc(f.list(), func(v any) bool { return same(v, o.Value) })
	}
	return f.Value != nil && same(f.Value, o.Value)
}

// Index is the position of the selected option, or -1.
func (f Field) Index() int { return slices.IndexFunc(f.Options, f.Chosen) }

// Pick returns the value after an operator chose option i.
func (f Field) Pick(i int) any {
	if i < 0 || i >= len(f.Options) {
		return nil
	}
	o := f.Options[i]
	if f.Kind != Multi {
		return o.Value
	}
	out := []any{} // in the order of the options
	for _, x := range f.Options {
		if f.Chosen(x) != same(x.Value, o.Value) {
			out = append(out, x.Value)
		}
	}
	return out
}

// Step returns the neighboring option of a select field.
func (f Field) Step(by int) any {
	if len(f.Options) == 0 {
		return f.Value
	}
	i := f.Index()
	if i < 0 && by < 0 {
		i = 0
	}
	return f.Pick((i + by + len(f.Options)) % len(f.Options))
}

// Summary describes the value in one line.
func (f Field) Summary() string {
	switch f.Kind {
	case Password:
		return strings.Repeat("•", len([]rune(f.Text())))
	case Select, Multi:
		var out []string
		for _, o := range f.Options {
			if f.Chosen(o) {
				out = append(out, o.Label)
			}
		}
		if len(out) == 0 {
			return f.Text()
		}
		return strings.Join(out, ", ")
	case Bool:
		if f.Checked() {
			return "yes"
		}
		return "no"
	}
	return f.Text()
}
