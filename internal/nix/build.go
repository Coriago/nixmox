// Package nix drives the nix command line.
package nix

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"nixmox/internal/records"
	"nixmox/internal/sysexec"
)

// Cache is the cluster cache used as an extra substituter.
type Cache struct{ URL, PublicKey string }

type Client struct {
	Exec  sysexec.Runner
	Cache Cache
	Log   io.Writer                    // readable build output (optional)
	On    func(*records.BuildProgress) // progress updates (optional)
}

var storePath = regexp.MustCompile(`^/nix/store/[0-9a-df-np-sv-z]{32}-[0-9A-Za-z+._?=-]+$`)

func ValidStorePath(p string) bool { return storePath.MatchString(p) }

func (c Client) flags() []string {
	f := []string{"--extra-experimental-features", "nix-command flakes"}
	if c.Cache.URL != "" && c.Cache.PublicKey != "" {
		f = append(f, "--extra-substituters", c.Cache.URL, "--extra-trusted-public-keys", c.Cache.PublicKey)
	}
	return f
}

// Build builds flakeURL#attr and returns its first output path.
func (c Client) Build(ctx context.Context, flakeURL, attr string) (string, error) {
	out, err := c.run(ctx, "build", "--json", "--no-link", "--no-write-lock-file", "--log-format", "internal-json", "-v", flakeURL+"#"+attr)
	if err != nil {
		return "", err
	}
	var built []struct {
		Outputs map[string]string `json:"outputs"`
	}
	if err := json.Unmarshal(out, &built); err != nil {
		return "", fmt.Errorf("nix build output: %w", err)
	}
	if len(built) != 1 {
		return "", fmt.Errorf("nix build returned %d results instead of one", len(built))
	}
	path := built[0].Outputs["out"]
	if path == "" {
		for _, name := range slices.Sorted(maps.Keys(built[0].Outputs)) {
			path = built[0].Outputs[name]
			break
		}
	}
	if !ValidStorePath(path) {
		return "", fmt.Errorf("nix returned invalid store path %q", path)
	}
	return path, nil
}

// Realise copies an existing path and its closure from the cluster cache or
// other substituters into the store (or into the store under root).
func (c Client) Realise(ctx context.Context, path, root string) error {
	if !ValidStorePath(path) {
		return fmt.Errorf("invalid store path %q", path)
	}
	args := []string{"build", "--no-link", "--log-format", "internal-json", "-v"}
	if root != "" {
		args = append(args, "--store", root)
	}
	_, err := c.run(ctx, append(args, path)...)
	return err
}

func (c Client) run(ctx context.Context, args ...string) ([]byte, error) {
	var out bytes.Buffer
	log := NewLogParser(c.Log, c.On)
	cmd := sysexec.Cmd{Name: "nix", Args: append(args, c.flags()...), Stdout: &out, Stderr: log}
	err := c.Exec.Run(ctx, cmd)
	log.Close()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if msg := log.Errors(); msg != "" {
			return nil, fmt.Errorf("nix %s failed: %s", args[0], msg)
		}
		return nil, err
	}
	return out.Bytes(), nil
}

// Eval evaluates flakeURL#attr to JSON.
func (c Client) Eval(ctx context.Context, flakeURL, attr, apply string, v any) error {
	args := []string{"eval", "--json", "--no-write-lock-file", "--extra-experimental-features", "nix-command flakes", flakeURL + "#" + attr}
	if apply != "" {
		args = append(args, "--apply", apply)
	}
	out, err := sysexec.Output(ctx, c.Exec, "nix", args...)
	if err != nil {
		return err
	}
	return json.Unmarshal(out, v)
}

// ---- internal-json log ----

// Activity and result types from Nix's logging.hh.
const (
	actCopyPath     = 100
	actFileTransfer = 101
	actCopyPaths    = 103
	actBuilds       = 104
	actBuild        = 105

	resBuildLogLine = 101
	resProgress     = 105
)

type event struct {
	Action string `json:"action"`
	ID     uint64 `json:"id"`
	Type   int    `json:"type"`
	Level  int    `json:"level"`
	Text   string `json:"text"`
	Msg    string `json:"msg"`
	RawMsg string `json:"raw_msg"`
	Fields []any  `json:"fields"`
}

type activity struct {
	kind        int
	name        string
	done, total int64
}

// LogParser turns Nix's internal-json stream into readable lines and progress,
// in the spirit of nix-output-monitor.
type LogParser struct {
	log io.Writer
	on  func(*records.BuildProgress)
	pw  *io.PipeWriter
	end chan struct{}

	mu       sync.Mutex
	active   map[uint64]*activity
	finished int64 // bytes of completed transfers
	errs     []string
	sent     time.Time
	lastB    int64
	lastT    time.Time
	rate     int64
	builds   [2]int64
	copies   [2]int64
}

func NewLogParser(log io.Writer, on func(*records.BuildProgress)) *LogParser {
	r, w := io.Pipe()
	p := &LogParser{log: log, on: on, pw: w, end: make(chan struct{}), active: map[uint64]*activity{}, lastT: time.Now()}
	go func() {
		defer close(p.end)
		s := bufio.NewReader(r)
		for {
			line, err := s.ReadString('\n')
			if line = strings.TrimRight(line, "\r\n"); line != "" {
				p.line(line)
			}
			if err != nil {
				return
			}
		}
	}()
	return p
}

func (p *LogParser) Write(b []byte) (int, error) { return p.pw.Write(b) }
func (p *LogParser) Close() {
	p.pw.Close()
	<-p.end
	p.report(true)
}

// Errors returns the error messages Nix printed.
func (p *LogParser) Errors() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.TrimSpace(strings.Join(p.errs, "\n"))
}

var ansi = regexp.MustCompile("\x1b\\[[0-9;]*[A-Za-z]")

func (p *LogParser) print(s string) {
	if p.log != nil && strings.TrimSpace(s) != "" {
		fmt.Fprintln(p.log, ansi.ReplaceAllString(s, ""))
	}
}

func number(v any) int64 { f, _ := v.(float64); return int64(f) }

func (p *LogParser) line(line string) {
	raw, ok := strings.CutPrefix(line, "@nix ")
	if !ok {
		p.print(line)
		return
	}
	var e event
	if json.Unmarshal([]byte(raw), &e) != nil {
		return
	}
	p.mu.Lock()
	switch e.Action {
	case "msg":
		if e.Level == 0 {
			p.errs = append(p.errs, ansi.ReplaceAllString(e.Msg, ""))
		}
		if e.Level <= 2 {
			p.print(e.Msg)
		}
	case "start":
		a := &activity{kind: e.Type}
		if len(e.Fields) > 0 {
			a.name, _ = e.Fields[0].(string)
		}
		p.active[e.ID] = a
		if e.Type == actBuild || e.Type == actCopyPath {
			p.print(e.Text)
		}
	case "stop":
		if a := p.active[e.ID]; a != nil && a.kind == actFileTransfer {
			p.finished += a.done
		}
		delete(p.active, e.ID)
	case "result":
		a := p.active[e.ID]
		switch {
		case e.Type == resBuildLogLine && len(e.Fields) > 0:
			prefix := ""
			if a != nil {
				prefix = strings.TrimSuffix(shortName(a.name), ".drv") + "> "
			}
			p.print(prefix + fmt.Sprint(e.Fields[0]))
		case e.Type == resProgress && a != nil && len(e.Fields) >= 2:
			a.done, a.total = number(e.Fields[0]), number(e.Fields[1])
			switch a.kind {
			case actBuilds:
				p.builds = [2]int64{a.done, a.total}
			case actCopyPaths:
				p.copies = [2]int64{a.done, a.total}
			}
		}
	}
	p.mu.Unlock()
	p.report(false)
}

func (p *LogParser) report(final bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.on == nil || !final && time.Since(p.sent) < 500*time.Millisecond {
		return
	}
	now := time.Now()
	p.sent = now
	b := &records.BuildProgress{BuildsCompleted: p.builds[0], BuildsTotal: p.builds[1], DownloadsCompleted: p.copies[0], DownloadsTotal: p.copies[1], DownloadedBytes: p.finished}
	for _, a := range p.active {
		switch a.kind {
		case actFileTransfer:
			b.DownloadedBytes += a.done
		case actBuild:
			b.Active = append(b.Active, strings.TrimSuffix(shortName(a.name), ".drv"))
		}
	}
	sort.Strings(b.Active)
	if dt := now.Sub(p.lastT); dt >= time.Second {
		p.rate = max(0, int64(float64(b.DownloadedBytes-p.lastB)/dt.Seconds()))
		p.lastB, p.lastT = b.DownloadedBytes, now
	}
	b.DownloadBytesPerSecond = p.rate
	if final {
		b.DownloadBytesPerSecond = 0
	}
	p.on(b)
}

func shortName(path string) string {
	name := path[strings.LastIndex(path, "/")+1:]
	if len(name) > 33 && name[32] == '-' {
		return name[33:]
	}
	return name
}
