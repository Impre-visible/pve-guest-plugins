// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Impre-visible/pve-guest-plugins/internal/manifest"
	"github.com/Impre-visible/pve-guest-plugins/internal/pveauth"
	"github.com/Impre-visible/pve-guest-plugins/internal/runner"
	"github.com/Impre-visible/pve-guest-plugins/pkg/provider"
)

type fakeAuth map[string]pveauth.Privs

func (f fakeAuth) Privileges(_ context.Context, cred, path string) (pveauth.Privs, error) {
	if path != "/nodes/pve1" {
		return pveauth.Privs{}, nil
	}
	p, ok := f[cred]
	if !ok {
		return nil, pveauth.ErrUnauthorized
	}
	return p, nil
}

type fakeCaller struct {
	calls atomic.Int32
	list  provider.ListResponse
	get   provider.GetResponse
	err   error
}

func (f *fakeCaller) Call(_ context.Context, _, op string, _, resp any) error {
	f.calls.Add(1)
	if f.err != nil {
		return f.err
	}
	var v any
	switch op {
	case provider.OpList:
		v = f.list
	case provider.OpGet:
		v = f.get
	case provider.OpLogs:
		v = provider.LogsResponse{Lines: []provider.LogLine{{M: "hello"}}}
	}
	b, _ := json.Marshal(v)
	return json.Unmarshal(b, resp)
}

const (
	admin   = "PVEAuthCookie=admin"
	auditor = "PVEAuthCookie=auditor"
	nobody  = "PVEAuthCookie=nobody"
)

// testPlugin loads the real Docker manifest with a dummy provider file.
func testPlugin(t *testing.T) *manifest.LoadedPlugin {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "docker")
	if err := os.MkdirAll(filepath.Join(dir, "icons"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "..", "plugins", "docker")
	for _, f := range []string{"manifest.json", "icons/container.svg", "icons/stack.svg"} {
		data, err := os.ReadFile(filepath.Join(src, f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "provider"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	p, err := manifest.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func newTestServer(t *testing.T, caller *fakeCaller) http.Handler {
	t.Helper()
	s := &Server{
		Version: "test",
		Node:    "pve1",
		Plugins: []*manifest.LoadedPlugin{testPlugin(t)},
		Runner:  caller,
		Auth: fakeAuth{
			admin:   {"VM.Audit": true, "VM.Console": true},
			auditor: {"VM.Audit": true},
			nobody:  {},
		},
		Loader: []byte("/* loader */"),
	}
	return s.Handler()
}

func do(t *testing.T, h http.Handler, method, path, cred string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if cred != "" {
		req.Header.Set("Authorization", cred)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func sampleList() provider.ListResponse {
	return provider.ListResponse{Objects: []provider.Object{
		{Kind: "stack", ID: "demo", Name: "demo", Status: "partial"},
		{Kind: "container", ID: "abc", Name: "web\x00<b>", Status: "exited", Parent: "stack/demo",
			Fields: map[string]any{"image": "nginx", "secret": "should not pass"}},
		{Kind: "container", ID: "bad/id", Name: "x", Status: "running"},
		{Kind: "volume", ID: "v1", Name: "x", Status: "running"},
		{Kind: "container", ID: "def", Name: "", Status: "weird", Parent: "../../etc"},
	}}
}

func TestResourcesRequiresAuth(t *testing.T) {
	h := newTestServer(t, &fakeCaller{list: sampleList()})
	if rec := do(t, h, "GET", "/api/v1/resources", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no credential: got %d", rec.Code)
	}
	if rec := do(t, h, "GET", "/api/v1/resources", "PVEAuthCookie=forged", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("rejected credential: got %d", rec.Code)
	}
	// A cookie must not authenticate: browsers send it cross-site.
	if rec := do(t, h, "GET", "/api/v1/resources", "", map[string]string{"Cookie": "PVEAuthCookie=admin"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("cookie only: got %d", rec.Code)
	}
}

func TestResourcesFiltersAndMaps(t *testing.T) {
	h := newTestServer(t, &fakeCaller{list: sampleList()})
	rec := do(t, h, "GET", "/api/v1/resources", auditor, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rec.Code, rec.Body)
	}
	var out struct {
		Data  []apiObject         `json:"data"`
		Privs map[string][]string `json:"privs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Data) != 3 {
		t.Fatalf("want 3 valid objects, got %+v", out.Data)
	}
	byID := map[string]apiObject{}
	for _, o := range out.Data {
		byID[o.ObjectID] = o
	}
	web := byID["abc"]
	if web.ID != "pgp/pve1/docker/local/container/abc" || web.StatusClass != "stopped" || web.Parent != "stack/demo" {
		t.Errorf("unexpected container: %+v", web)
	}
	if web.Name != "web<b>" {
		t.Errorf("control characters not removed: %q", web.Name)
	}
	if _, leaked := web.Fields["secret"]; leaked {
		t.Error("undeclared field passed through")
	}
	if byID["demo"].StatusClass != "running" {
		t.Errorf("partial stack should map to running: %+v", byID["demo"])
	}
	odd := byID["def"]
	if odd.StatusClass != "unknown" || odd.Parent != "" || odd.Name != "def" {
		t.Errorf("unexpected fallback handling: %+v", odd)
	}
	if strings.Join(out.Privs["pve1"], ",") != "VM.Audit" {
		t.Errorf("privs: %v", out.Privs)
	}
}

func TestResourcesEmptyWithoutAudit(t *testing.T) {
	caller := &fakeCaller{list: sampleList()}
	h := newTestServer(t, caller)
	rec := do(t, h, "GET", "/api/v1/resources", nobody, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"data":[]`) {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if caller.calls.Load() != 0 {
		t.Error("provider must not run for a user without VM.Audit")
	}
}

func TestListIsCached(t *testing.T) {
	caller := &fakeCaller{list: sampleList()}
	h := newTestServer(t, caller)
	for i := 0; i < 3; i++ {
		do(t, h, "GET", "/api/v1/resources", admin, nil)
	}
	if n := caller.calls.Load(); n != 1 {
		t.Fatalf("provider ran %d times, want 1", n)
	}
}

func TestResourcesReportsProviderErrors(t *testing.T) {
	h := newTestServer(t, &fakeCaller{err: &runner.Error{Op: "list", ExitCode: 33, Code: "unreachable", Message: "docker socket: connect: no such file"}})
	rec := do(t, h, "GET", "/api/v1/resources", admin, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "no such file") {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
}

func TestObjectPermissions(t *testing.T) {
	caller := &fakeCaller{get: provider.GetResponse{
		Object:  provider.Object{Kind: "container", ID: "abc", Name: "web", Status: "running"},
		Raw:     map[string]any{"Id": "abc"},
		Metrics: map[string]float64{"cpu": 0.5, "bogus": 1},
	}}
	h := newTestServer(t, caller)
	base := "/api/v1/nodes/pve1/objects/docker/local/container/abc"

	rec := do(t, h, "GET", base, auditor, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("summary: got %d %s", rec.Code, rec.Body)
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["raw"] == nil {
		t.Error("auditor should get the inspect document (json tab needs VM.Audit)")
	}
	if m := out["metrics"].(map[string]any); m["bogus"] != nil || m["cpu"] != 0.5 {
		t.Errorf("metrics not filtered: %v", m)
	}

	if rec := do(t, h, "GET", base, nobody, nil); rec.Code != http.StatusForbidden {
		t.Errorf("nobody: got %d", rec.Code)
	}
	if rec := do(t, h, "GET", base+"/logs", auditor, nil); rec.Code != http.StatusForbidden {
		t.Errorf("logs need VM.Console: got %d", rec.Code)
	}
	if rec := do(t, h, "GET", base+"/logs?tail=10", admin, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "hello") {
		t.Errorf("admin logs: got %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, "GET", base+"/logs?tail=99999", admin, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("bad tail: got %d", rec.Code)
	}
	if rec := do(t, h, "GET", "/api/v1/nodes/pve2/objects/docker/local/container/abc", admin, nil); rec.Code != http.StatusNotImplemented {
		t.Errorf("other node: got %d", rec.Code)
	}
	if rec := do(t, h, "GET", "/api/v1/nodes/pve1/objects/docker/other/container/abc", admin, nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown endpoint: got %d", rec.Code)
	}
}

func TestObjectNotFound(t *testing.T) {
	h := newTestServer(t, &fakeCaller{err: &runner.Error{Op: "get", ExitCode: provider.ExitNotFound, Message: "gone"}})
	rec := do(t, h, "GET", "/api/v1/nodes/pve1/objects/docker/local/container/abc", admin, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d", rec.Code)
	}
}

func TestCORS(t *testing.T) {
	h := newTestServer(t, &fakeCaller{})
	rec := do(t, h, "OPTIONS", "/api/v1/resources", "", map[string]string{
		"Origin": "https://pve1.lan:8006", "Access-Control-Request-Method": "GET",
	})
	if rec.Code != http.StatusNoContent || rec.Header().Get("Access-Control-Allow-Origin") != "https://pve1.lan:8006" ||
		!strings.Contains(rec.Header().Get("Access-Control-Allow-Headers"), "Authorization") {
		t.Fatalf("preflight: %d %v", rec.Code, rec.Header())
	}
	rec = do(t, h, "OPTIONS", "/api/v1/resources", "", map[string]string{"Origin": "https://evil.example"})
	if rec.Code != http.StatusForbidden || rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("foreign preflight: %d %v", rec.Code, rec.Header())
	}
	if rec.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Fatal("credentials must never be allowed")
	}
}

func TestIcons(t *testing.T) {
	h := newTestServer(t, &fakeCaller{})
	rec := do(t, h, "GET", "/api/v1/icons/docker/container.svg", "", nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/svg+xml" ||
		rec.Header().Get("Access-Control-Allow-Origin") != "*" || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("icon: %d %v", rec.Code, rec.Header())
	}
	for _, p := range []string{"/api/v1/icons/docker/..%2Fmanifest.json", "/api/v1/icons/docker/manifest.json", "/api/v1/icons/nope/container.svg"} {
		if rec := do(t, h, "GET", p, "", nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s: got %d", p, rec.Code)
		}
	}
}

func TestTypesAndLoader(t *testing.T) {
	h := newTestServer(t, &fakeCaller{})
	rec := do(t, h, "GET", "/api/v1/types", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"iconUrl":"/api/v1/icons/docker/container.svg"`) ||
		!strings.Contains(rec.Body.String(), `"fr":"Journaux"`) {
		t.Fatalf("types: %d %s", rec.Code, rec.Body)
	}
	rec = do(t, h, "GET", "/loader.js", "", nil)
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") {
		t.Fatalf("loader: %d %v", rec.Code, rec.Header())
	}
}

func TestAuthBackendFailureIsBadGateway(t *testing.T) {
	s := &Server{Node: "pve1", Plugins: []*manifest.LoadedPlugin{testPlugin(t)}, Runner: &fakeCaller{},
		Auth: authFunc(func() (pveauth.Privs, error) { return nil, errors.New("connection refused") })}
	rec := do(t, s.Handler(), "GET", "/api/v1/resources", admin, nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("got %d", rec.Code)
	}
}

type authFunc func() (pveauth.Privs, error)

func (f authFunc) Privileges(context.Context, string, string) (pveauth.Privs, error) { return f() }
