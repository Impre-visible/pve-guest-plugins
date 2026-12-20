// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Impre-visible/pve-guest-plugins/pkg/provider"
)

func frame(stream byte, payload string) []byte {
	hdr := make([]byte, 8)
	hdr[0] = stream
	binary.BigEndian.PutUint32(hdr[4:], uint32(len(payload)))
	return append(hdr, payload...)
}

func TestDemuxSplitsStreamsAndPartialLines(t *testing.T) {
	var buf bytes.Buffer
	buf.Write(frame(1, "2026-01-01T00:00:01.000000000Z out one\n2026-01-01T00:00:03.0Z out "))
	buf.Write(frame(2, "2026-01-01T00:00:02.000Z err one\n"))
	buf.Write(frame(1, "two\n"))
	buf.Write(frame(2, "no timestamp and no newline"))

	lines, err := demux(&buf, "")
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(lines))
	for i, l := range lines {
		got[i] = l.S + ":" + l.M
	}
	want := []string{"stderr:no timestamp and no newline", "stdout:out one", "stderr:err one", "stdout:out two"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q, want %q", got, want)
	}
	if lines[1].T != 1767225601000 {
		t.Errorf("timestamp: got %d", lines[1].T)
	}
}

func TestDemuxLabelOverridesStream(t *testing.T) {
	lines, err := demux(bytes.NewReader(frame(2, "x\n")), "web")
	if err != nil || len(lines) != 1 || lines[0].S != "web" {
		t.Fatalf("got %+v, %v", lines, err)
	}
}

func TestParseLineCutsLongLinesOnRuneBoundary(t *testing.T) {
	// "é" takes 2 bytes; the leading "a" puts the cut in the middle of a rune.
	long := "a" + strings.Repeat("é", maxLineBytes)
	l := parseLine(long, "stdout")
	if !strings.HasSuffix(l.M, "…") || len(l.M) > maxLineBytes+len("…") {
		t.Fatalf("unexpected length %d", len(l.M))
	}
	if !json.Valid([]byte(`"` + strings.TrimSuffix(l.M, "…") + `"`)) {
		t.Fatal("cut produced invalid UTF-8")
	}
}

func TestFormatPorts(t *testing.T) {
	got := formatPorts([]port{
		{IP: "0.0.0.0", PrivatePort: 80, PublicPort: 8080, Type: "tcp"},
		{IP: "::", PrivatePort: 80, PublicPort: 8080, Type: "tcp"},
		{PrivatePort: 443, Type: "tcp"},
		{IP: "0.0.0.0", PrivatePort: 80, PublicPort: 8080, Type: "tcp"},
	})
	want := "0.0.0.0:8080->80/tcp, 443/tcp, [::]:8080->80/tcp"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestStacksFromAggregatesStatus(t *testing.T) {
	lbl := func(p string) map[string]string { return map[string]string{labelProject: p} }
	stacks := stacksFrom([]containerSummary{
		{ID: "a", State: "running", Labels: lbl("full")},
		{ID: "b", State: "running", Labels: lbl("half")},
		{ID: "c", State: "exited", Labels: lbl("half")},
		{ID: "d", State: "exited", Labels: lbl("down")},
		{ID: "e", State: "running", Labels: map[string]string{}},
	})
	got := map[string]string{}
	for _, s := range stacks {
		got[s.ID] = s.Status + " " + s.Fields["containers"].(string)
	}
	want := map[string]string{"full": "running 1/1", "half": "partial 1/2", "down": "stopped 0/1"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: got %q, want %q", k, got[k], v)
		}
	}
}

func TestRedactInspectHidesEnvValues(t *testing.T) {
	doc := redactInspect(json.RawMessage(`{"Config":{"Env":["PASSWORD=hunter2","PATH=/bin"]}}`))
	env := doc.(map[string]any)["Config"].(map[string]any)["Env"].([]any)
	if env[0] != "PASSWORD=<redacted>" || env[1] != "PATH=<redacted>" {
		t.Fatalf("not redacted: %v", env)
	}
}

func TestStatsMetrics(t *testing.T) {
	var s stats
	s.CPUStats.CPUUsage.TotalUsage = 300
	s.PreCPUStats.CPUUsage.TotalUsage = 100
	s.CPUStats.SystemUsage = 2000
	s.PreCPUStats.SystemUsage = 1000
	s.MemoryStats.Usage = 1000
	s.MemoryStats.Limit = 4000
	s.MemoryStats.Stats = map[string]uint64{"inactive_file": 400}
	m := s.metrics()
	if m["cpu"] != 0.2 || m["mem"] != 600 || m["maxmem"] != 4000 {
		t.Fatalf("got %v", m)
	}
}

// fakeDocker serves a minimal Docker Engine API on a Unix socket.
func fakeDocker(t *testing.T) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "docker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /containers/json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"Id":"abc123","Names":["/web"],"Image":"nginx","State":"running","Status":"Up 1 minute","Created":1,
			"Labels":{"com.docker.compose.project":"site","com.docker.compose.service":"web"},
			"Ports":[{"IP":"0.0.0.0","PrivatePort":80,"PublicPort":8080,"Type":"tcp"}]}]`))
	})
	mux.HandleFunc("GET /containers/{id}/json", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "web" && r.PathValue("id") != "abc123" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"No such container: ` + r.PathValue("id") + `"}`))
			return
		}
		_, _ = w.Write([]byte(`{"Id":"abc123","Name":"/web","Created":"2026-01-01T00:00:00Z",
			"State":{"Status":"exited","StartedAt":"2026-01-01T00:00:00Z"},
			"Config":{"Image":"nginx","Tty":false,"Env":["SECRET=x"],"Labels":{}},
			"HostConfig":{"RestartPolicy":{"Name":"always"}},"NetworkSettings":{"Ports":{}}}`))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "unix://" + sock
}

func endpointFor(socket string) json.RawMessage {
	req, _ := json.Marshal(map[string]any{"endpoint": map[string]any{"id": "local", "config": map[string]string{"socket": socket}}})
	return req
}

func TestListAgainstFakeDocker(t *testing.T) {
	sock := fakeDocker(t)
	resp, err := list(context.Background(), endpointFor(sock))
	if err != nil {
		t.Fatal(err)
	}
	objs := resp.(provider.ListResponse).Objects
	if len(objs) != 2 || objs[0].Kind != kindStack || objs[1].Parent != "stack/site" || objs[1].Fields["ports"] != "0.0.0.0:8080->80/tcp" {
		t.Fatalf("unexpected objects: %+v", objs)
	}
}

func TestGetNotFoundMapsToExitCode(t *testing.T) {
	sock := fakeDocker(t)
	var req map[string]any
	_ = json.Unmarshal(endpointFor(sock), &req)
	req["kind"], req["id"] = kindContainer, "missing"
	raw, _ := json.Marshal(req)
	_, err := get(context.Background(), raw)
	var perr *provider.Error
	if !errors.As(err, &perr) || perr.ExitCode != provider.ExitNotFound {
		t.Fatalf("got %v", err)
	}
}

func TestOnlyUnixSocketsAreAccepted(t *testing.T) {
	_, err := newClient(provider.Endpoint{ID: "x", Config: json.RawMessage(`{"socket":"tcp://1.2.3.4:2375"}`)})
	var perr *provider.Error
	if !errors.As(err, &perr) || perr.ExitCode != provider.ExitUnsupported {
		t.Fatalf("got %v", err)
	}
}
