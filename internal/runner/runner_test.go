// SPDX-License-Identifier: AGPL-3.0-or-later

package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func script(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "provider")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCallPassesRequestAndEnvironment(t *testing.T) {
	exe := script(t, `read req; printf '{"op":"%s","node":"%s","iface":"%s","req":%s,"home":"%s"}' "$1" "$PGP_NODE" "$PGP_INTERFACE_VERSION" "$req" "$HOME"`)
	t.Setenv("HOME", "/should/not/leak")
	var resp struct {
		Op, Node, Iface, Home string
		Req                   map[string]int
	}
	if err := New("pve1").Call(context.Background(), exe, "list", map[string]int{"a": 1}, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Op != "list" || resp.Node != "pve1" || resp.Iface != "1" || resp.Req["a"] != 1 || resp.Home != "" {
		t.Fatalf("unexpected: %+v", resp)
	}
}

func TestCallMapsProviderErrors(t *testing.T) {
	exe := script(t, `echo '{"error":{"code":"not-found","message":"no such container"}}'; exit 30`)
	err := New("pve1").Call(context.Background(), exe, "get", struct{}{}, &struct{}{})
	if !IsNotFound(err) || !strings.Contains(err.Error(), "no such container") {
		t.Fatalf("got %v", err)
	}

	exe = script(t, `echo "boom on stderr" >&2; exit 3`)
	err = New("pve1").Call(context.Background(), exe, "get", struct{}{}, &struct{}{})
	var rerr *Error
	if !errors.As(err, &rerr) || rerr.ExitCode != 3 || rerr.Message != "boom on stderr" {
		t.Fatalf("got %#v", err)
	}

	exe = script(t, `echo 'not json'`)
	err = New("pve1").Call(context.Background(), exe, "get", struct{}{}, &struct{}{})
	if !errors.As(err, &rerr) || rerr.Code != "bad-response" {
		t.Fatalf("got %v", err)
	}
}

func TestCallTimeoutKillsProcessGroup(t *testing.T) {
	// The child sleep would keep stdout open if only the shell were killed.
	exe := script(t, `sleep 30 & wait`)
	r := New("pve1")
	r.Timeouts["slow"] = 300 * time.Millisecond
	start := time.Now()
	err := r.Call(context.Background(), exe, "slow", struct{}{}, &struct{}{})
	var rerr *Error
	if !errors.As(err, &rerr) || rerr.Code != "timeout" {
		t.Fatalf("got %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %s, the process group was not killed", d)
	}
}

func TestCallRejectsHugeOutput(t *testing.T) {
	exe := script(t, `head -c 40000000 /dev/zero`)
	err := New("pve1").Call(context.Background(), exe, "list", struct{}{}, &struct{}{})
	var rerr *Error
	if !errors.As(err, &rerr) || rerr.Code != "too-large" {
		t.Fatalf("got %v", err)
	}
}
