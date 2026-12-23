// Package sysexec runs host commands. The Runner interface lets tests replace the host.
package sysexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

type Cmd struct {
	Name   string
	Args   []string
	Dir    string
	Env    []string // added to the daemon environment
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

type Runner interface {
	Run(ctx context.Context, c Cmd) error
}

// Host runs commands on this machine. Cancelling kills the whole process group,
// and Run returns only after the processes are gone.
type Host struct{}

func (Host) Run(ctx context.Context, c Cmd) error {
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	cmd.Dir, cmd.Stdin, cmd.Stdout = c.Dir, c.Stdin, c.Stdout
	cmd.Env = append(os.Environ(), c.Env...)
	tail := &tailBuffer{}
	cmd.Stderr = tail
	if c.Stderr != nil {
		cmd.Stderr = io.MultiWriter(tail, c.Stderr)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return &Error{Command: c.Name + " " + strings.Join(c.Args, " "), Err: err, Stderr: tail.String()}
	}
	return nil
}

type Error struct {
	Command string
	Err     error
	Stderr  string
}

func (e *Error) Error() string {
	command := e.Command
	if len(command) > 160 {
		command = command[:160] + "…"
	}
	return fmt.Sprintf("%s: %v: %s", command, e.Err, strings.TrimSpace(e.Stderr))
}
func (e *Error) Unwrap() error { return e.Err }

// Output runs a command and returns its stdout.
func Output(ctx context.Context, r Runner, name string, args ...string) ([]byte, error) {
	var out bytes.Buffer
	err := r.Run(ctx, Cmd{Name: name, Args: args, Stdout: &out})
	return out.Bytes(), err
}

// Text is Output without surrounding whitespace.
func Text(ctx context.Context, r Runner, name string, args ...string) (string, error) {
	out, err := Output(ctx, r, name, args...)
	return strings.TrimSpace(string(out)), err
}

// Exists reports whether a command is installed.
func Exists(name string) bool {
	_, err := exec.LookPath(name)
	return !errors.Is(err, exec.ErrNotFound) && err == nil
}

type tailBuffer struct{ b []byte }

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > 4096 {
		t.b = append(t.b[:0], t.b[len(t.b)-4096:]...)
	}
	return len(p), nil
}
func (t *tailBuffer) String() string { return string(t.b) }
