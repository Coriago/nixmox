// Package list shows items with a title, a description, a status and buttons.
package list

import (
	"nixmox/internal/ui/components/button"
	"nixmox/internal/ui/components/theme"
)

type Item struct {
	Title   string
	Detail  string
	Badges  []theme.Badge
	To      string // page to open
	Buttons []button.Button
}

type List struct {
	Title   string
	Items   []Item
	Empty   string // text when there is nothing to show
	Buttons []button.Button
}
