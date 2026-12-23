// Package notice is a message that needs attention.
package notice

import (
	"nixmox/internal/ui/components/button"
	"nixmox/internal/ui/components/theme"
)

type Notice struct {
	Tone    theme.Tone
	Title   string
	Text    string
	Buttons []button.Button
}
