// Package progressbar shows how far an operation is.
package progressbar

import (
	"fmt"
	"strings"

	"nixmox/internal/records"
)

type Bar struct {
	Label  string
	Done   float64 // 0 to 1; negative when the total is unknown
	Detail string
	Lines  []string // what is being worked on
}

// Percent is ready for display.
func (b Bar) Percent() string {
	if b.Done < 0 {
		return ""
	}
	return fmt.Sprintf("%d%%", int(min(b.Done, 1)*100))
}

// OfTask turns the progress of a task into a bar.
func OfTask(p records.Progress) Bar {
	b := Bar{Label: strings.ReplaceAll(p.Phase, "-", " "), Done: -1}
	n := p.Progress
	if n == nil {
		return b
	}
	if total := n.BuildsTotal + n.DownloadsTotal; total > 0 {
		b.Done = float64(n.BuildsCompleted+n.DownloadsCompleted) / float64(total)
	}
	var detail []string
	if n.BuildsTotal > 0 {
		detail = append(detail, fmt.Sprintf("%d of %d built", n.BuildsCompleted, n.BuildsTotal))
	}
	if n.DownloadsTotal > 0 {
		detail = append(detail, fmt.Sprintf("%d of %d downloaded", n.DownloadsCompleted, n.DownloadsTotal))
	}
	if n.DownloadedBytes > 0 {
		detail = append(detail, Bytes(float64(n.DownloadedBytes)))
	}
	if n.DownloadBytesPerSecond > 0 {
		detail = append(detail, Bytes(float64(n.DownloadBytesPerSecond))+"/s")
	}
	b.Detail, b.Lines = strings.Join(detail, " · "), n.Active
	return b
}

// Bytes formats a size.
func Bytes(n float64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	i := 0
	for n >= 1024 && i < len(units)-1 {
		n /= 1024
		i++
	}
	if i == 0 || n >= 100 {
		return fmt.Sprintf("%.0f %s", n, units[i])
	}
	return fmt.Sprintf("%.1f %s", n, units[i])
}
