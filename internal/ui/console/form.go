package console

import (
	"context"
	"fmt"
	"maps"

	"nixmox/internal/records"
	"nixmox/internal/ui/components/form"
)

// values are what an operator entered, with defaults for untouched fields.
type values map[string]any

func (v values) text(name string) string {
	if v[name] == nil {
		return ""
	}
	return fmt.Sprint(v[name])
}
func (v values) yes(name string) bool { return v[name] == true }

// builder assembles a form over the drafts. Callers hold the lock.
type builder struct {
	a *Console
	form.Form
	defaults values
}

func (a *Console) form(id, title string) *builder {
	return &builder{a: a, Form: form.Form{ID: id, Title: title}, defaults: values{}}
}

func (b *builder) add(f form.Field) *builder {
	b.defaults[f.Name] = f.Value
	if v, ok := b.a.drafts[b.ID][f.Name]; ok {
		f.Value, f.Problem = v, "" // the problem was about the stored value
	}
	b.Fields = append(b.Fields, f)
	return b
}

func (b *builder) text(name, label, value, help string) *builder {
	return b.add(form.Field{Name: name, Label: label, Kind: form.Text, Value: value, Help: help})
}

func (b *builder) check(name, label, help string) *builder {
	return b.add(form.Field{Name: name, Label: label, Kind: form.Bool, Value: false, Help: help})
}

func (b *builder) choose(name, label, value string, options []records.FieldOption, help string) *builder {
	return b.add(form.Field{Name: name, Label: label, Kind: form.Select, Value: value, Options: options, Help: help})
}

// value is what a field holds now.
func (b *builder) value(name string) string {
	return b.a.current(b.ID, b.defaults).text(name)
}

func (a *Console) current(id string, defaults values) values {
	out := maps.Clone(defaults)
	maps.Copy(out, a.drafts[id])
	return out
}

// submit adds a button that receives the values at the time it is used. Drafts
// are forgotten once it succeeded.
func (b *builder) submit(label string, run func(ctx context.Context, v values) (string, error), change ...func(button) button) *builder {
	a, id, defaults := b.a, b.ID, b.defaults
	x := a.action(id, label, func(ctx context.Context) (string, error) {
		a.mu.Lock()
		v := a.current(id, defaults)
		a.mu.Unlock()
		page, err := run(ctx, v)
		if err == nil {
			a.update(func() { delete(a.drafts, id) })
		}
		return page, err
	})
	x = primary(x)
	for _, c := range change {
		x = c(x)
	}
	b.Buttons = append(b.Buttons, x)
	return b
}

func option(value any, label string) records.FieldOption {
	return records.FieldOption{Value: value, Label: label}
}
