// SPDX-License-Identifier: AGPL-3.0-or-later

package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

// Handler answers one operation. It receives the raw JSON request and returns
// a value that is encoded as the JSON response.
type Handler func(ctx context.Context, request json.RawMessage) (any, error)

// Error is an error with a well-known exit code.
type Error struct {
	ExitCode int
	Code     string
	Message  string
}

func (e *Error) Error() string { return e.Message }

// NotFound reports that the requested object does not exist.
func NotFound(format string, args ...any) error {
	return &Error{ExitCode: ExitNotFound, Code: "not-found", Message: fmt.Sprintf(format, args...)}
}

// Unsupported reports an operation or kind the provider does not handle.
func Unsupported(format string, args ...any) error {
	return &Error{ExitCode: ExitUnsupported, Code: "unsupported", Message: fmt.Sprintf(format, args...)}
}

// Unreachable reports that the endpoint cannot be reached.
func Unreachable(format string, args ...any) error {
	return &Error{ExitCode: ExitUnreachable, Code: "unreachable", Message: fmt.Sprintf(format, args...)}
}

// maxRequestSize bounds what a provider reads on its standard input.
const maxRequestSize = 4 << 20

// Main runs a provider: it picks the handler named by the first argument,
// feeds it the request read from standard input, writes the response and
// exits. It never returns.
func Main(handlers map[string]Handler) {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, handlers))
}

func run(args []string, stdin io.Reader, stdout io.Writer, handlers map[string]Handler) int {
	if len(args) != 1 {
		return fail(stdout, &Error{ExitCode: ExitError, Code: "usage", Message: "usage: provider <operation>"})
	}
	handler, ok := handlers[args[0]]
	if !ok {
		return fail(stdout, Unsupported("unsupported operation %q", args[0]))
	}

	raw, err := io.ReadAll(io.LimitReader(stdin, maxRequestSize+1))
	if err != nil {
		return fail(stdout, fmt.Errorf("reading request: %w", err))
	}
	if len(raw) > maxRequestSize {
		return fail(stdout, errors.New("request too large"))
	}
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	if !json.Valid(raw) {
		return fail(stdout, errors.New("request is not valid JSON"))
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	resp, err := handler(ctx, raw)
	if err != nil {
		return fail(stdout, err)
	}
	if err := json.NewEncoder(stdout).Encode(resp); err != nil {
		return ExitError
	}
	return ExitOK
}

func fail(stdout io.Writer, err error) int {
	var body ErrorBody
	code := ExitError
	body.Error.Code = "error"
	body.Error.Message = err.Error()

	var perr *Error
	if errors.As(err, &perr) {
		code = perr.ExitCode
		body.Error.Code = perr.Code
	}
	_ = json.NewEncoder(stdout).Encode(body)
	return code
}

// Decode unmarshals a request. Unknown fields are accepted on purpose: a newer
// daemon may send fields that an older provider does not know.
func Decode(raw json.RawMessage, v any) error {
	if err := json.Unmarshal(raw, v); err != nil {
		return &Error{ExitCode: ExitError, Code: "bad-request", Message: "invalid request: " + err.Error()}
	}
	return nil
}
