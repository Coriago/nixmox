// Package button describes something an operator can start or open.
package button

import (
	"context"

	"nixmox/internal/ui/components/theme"
)

type Button struct {
	Key      string // identifies the button while it works
	Label    string
	Tone     theme.Tone
	Confirm  string // ask this question first
	Disabled string // why it cannot be used now
	Busy     bool

	To string // page to open; used when Run is nil
	// Run starts the operation. A returned page is opened when it succeeded.
	Run func(ctx context.Context) (page string, err error)
}

func (b Button) Usable() bool { return b.Disabled == "" && !b.Busy }
