// SPDX-License-Identifier: AGPL-3.0-or-later

package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestRunDispatchesAndEncodes(t *testing.T) {
	handlers := map[string]Handler{
		"echo": func(_ context.Context, raw json.RawMessage) (any, error) {
			var v map[string]any
			_ = json.Unmarshal(raw, &v)
			return v, nil
		},
		"missing": func(context.Context, json.RawMessage) (any, error) {
			return nil, NotFound("no object %q", "x")
		},
		"boom": func(context.Context, json.RawMessage) (any, error) {
			return nil, errors.New("plain failure")
		},
	}
	cases := []struct {
		args     []string
		stdin    string
		wantCode int
		wantOut  string
	}{
		{[]string{"echo"}, `{"a":1}`, ExitOK, `{"a":1}`},
		{[]string{"echo"}, ``, ExitOK, `{}`},
		{[]string{"echo"}, `{not json`, ExitError, `"request is not valid JSON"`},
		{[]string{"missing"}, `{}`, ExitNotFound, `"code":"not-found"`},
		{[]string{"boom"}, `{}`, ExitError, `"message":"plain failure"`},
		{[]string{"nope"}, `{}`, ExitUnsupported, `"code":"unsupported"`},
		{nil, `{}`, ExitError, `"code":"usage"`},
	}
	for _, c := range cases {
		var out bytes.Buffer
		code := run(c.args, strings.NewReader(c.stdin), &out, handlers)
		if code != c.wantCode || !strings.Contains(out.String(), c.wantOut) {
			t.Errorf("run(%v, %q) = %d %q; want %d containing %q", c.args, c.stdin, code, out.String(), c.wantCode, c.wantOut)
		}
	}
}

func TestRunRejectsOversizedRequest(t *testing.T) {
	var out bytes.Buffer
	big := `{"x":"` + strings.Repeat("a", maxRequestSize) + `"}`
	code := run([]string{"op"}, strings.NewReader(big), &out, map[string]Handler{
		"op": func(context.Context, json.RawMessage) (any, error) { return struct{}{}, nil },
	})
	if code != ExitError || !strings.Contains(out.String(), "too large") {
		t.Fatalf("got %d %q", code, out.String())
	}
}
