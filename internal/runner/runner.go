// SPDX-License-Identifier: AGPL-3.0-or-later

// Package runner executes provider operations.
package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Impre-visible/pve-guest-plugins/pkg/provider"
)

const (
	maxStdout = 32 << 20
	maxStderr = 64 << 10
)

// Error is a failed provider call.
type Error struct {
	Op       string
	ExitCode int
	Code     string
	Message  string
	Stderr   string
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("provider %s: %s", e.Op, e.Message)
	if e.Code != "" {
		msg += " (" + e.Code + ")"
	}
	return msg
}

// IsNotFound tells whether err is a provider "not found" answer.
func IsNotFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.ExitCode == provider.ExitNotFound
}

// IsUnreachable tells whether the provider could not reach its endpoint.
func IsUnreachable(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.ExitCode == provider.ExitUnreachable
}

// Runner runs providers for one node.
type Runner struct {
	Node string
	// Timeouts per operation; Default applies to the others.
	Timeouts map[string]time.Duration
	Default  time.Duration
}

// New returns a Runner with the default timeouts.
func New(node string) *Runner {
	return &Runner{
		Node: node,
		Timeouts: map[string]time.Duration{
			provider.OpDescribe: 5 * time.Second,
			provider.OpList:     15 * time.Second,
			provider.OpGet:      15 * time.Second,
			provider.OpLogs:     20 * time.Second,
		},
		Default: 30 * time.Second,
	}
}

// Call runs `exe op` with req as JSON on stdin and decodes stdout into resp.
func (r *Runner) Call(ctx context.Context, exe, op string, req, resp any) error {
	in, err := json.Marshal(req)
	if err != nil {
		return err
	}
	timeout := r.Default
	if t, ok := r.Timeouts[op]; ok {
		timeout = t
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, exe, op)
	cmd.Dir = filepath.Dir(exe)
	cmd.Env = []string{
		"PATH=/usr/sbin:/usr/bin:/sbin:/bin",
		"LANG=C.UTF-8",
		provider.EnvInterfaceVersion + "=" + provider.InterfaceVersion,
		provider.EnvCommand + "=" + op,
		provider.EnvNode + "=" + r.Node,
		provider.EnvPluginDir + "=" + filepath.Dir(exe),
	}
	cmd.Stdin = bytes.NewReader(in)
	stdout := &limitedBuffer{max: maxStdout}
	stderr := &limitedBuffer{max: maxStderr}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	// Own process group, so that a timeout also kills the provider's children.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second

	runErr := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return &Error{Op: op, ExitCode: -1, Code: "timeout", Message: fmt.Sprintf("no answer within %s", timeout), Stderr: stderr.String()}
	}
	if stdout.overflow {
		return &Error{Op: op, ExitCode: -1, Code: "too-large", Message: "response too large", Stderr: stderr.String()}
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) {
			return &Error{Op: op, ExitCode: -1, Code: "exec", Message: runErr.Error()}
		}
		e := &Error{Op: op, ExitCode: exitErr.ExitCode(), Stderr: stderr.String()}
		var body provider.ErrorBody
		if json.Unmarshal(stdout.Bytes(), &body) == nil && body.Error.Message != "" {
			e.Code, e.Message = body.Error.Code, body.Error.Message
		} else {
			e.Message = firstLine(stderr.String(), "exit status "+fmt.Sprint(e.ExitCode))
		}
		return e
	}
	if err := json.Unmarshal(stdout.Bytes(), resp); err != nil {
		return &Error{Op: op, ExitCode: 0, Code: "bad-response", Message: "invalid JSON on stdout: " + err.Error()}
	}
	return nil
}

func firstLine(s, def string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return def
	}
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// limitedBuffer stops storing after max bytes and remembers it overflowed.
// It deliberately does not embed bytes.Buffer: that would bring a ReadFrom
// method, which io.Copy prefers over Write, and the limit would be bypassed.
type limitedBuffer struct {
	buf      bytes.Buffer
	max      int
	overflow bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.overflow {
		return len(p), nil
	}
	if b.buf.Len()+len(p) > b.max {
		b.overflow = true
		return len(p), nil
	}
	return b.buf.Write(p)
}

func (b *limitedBuffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *limitedBuffer) String() string { return b.buf.String() }

var _ io.Writer = (*limitedBuffer)(nil)
