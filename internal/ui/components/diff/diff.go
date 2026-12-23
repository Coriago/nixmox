// Package diff shows what a deployment changes and lets an operator approve it.
package diff

import (
	"fmt"
	"strings"

	"nixmox/internal/records"
	"nixmox/internal/ui/components/button"
	"nixmox/internal/ui/components/theme"
)

type Change struct {
	Sign string
	Name string
	Text string
	Tone theme.Tone
}

type Diff struct {
	Title   string
	Summary string
	From    string
	To      string
	Changes []Change
	Buttons []button.Button
}

func Of(o records.Output) Diff {
	p := o.Packages
	d := Diff{Title: "Review", From: o.Current.StorePath, To: o.Proposed.StorePath,
		Summary: fmt.Sprintf("%d updated, %d added, %d removed", len(p.Updated), len(p.Added), len(p.Removed))}
	if len(p.Updated)+len(p.Added)+len(p.Removed) == 0 {
		d.Summary = "No package changes; settings may still differ."
	}
	if d.From == d.To {
		d.Summary = "This system is already running."
	}
	for _, x := range p.Updated {
		d.Changes = append(d.Changes, Change{"~", x.Name, blank(x.FromVersion) + " → " + blank(x.ToVersion), theme.Running})
	}
	for _, x := range p.Added {
		d.Changes = append(d.Changes, Change{"+", x.Name, strings.TrimSpace(x.Version), theme.Success})
	}
	for _, x := range p.Removed {
		d.Changes = append(d.Changes, Change{"-", x.Name, strings.TrimSpace(x.Version), theme.Danger})
	}
	return d
}

func blank(v string) string {
	if v == "" {
		return "no version"
	}
	return v
}
