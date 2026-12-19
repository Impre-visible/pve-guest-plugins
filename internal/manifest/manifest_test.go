// SPDX-License-Identifier: AGPL-3.0-or-later

package manifest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readDockerManifest(t *testing.T) Manifest {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "plugins", "docker", FileName))
	if err != nil {
		t.Fatal(err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestDockerManifestIsValid(t *testing.T) {
	m := readDockerManifest(t)
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	k := &m.Kinds[1]
	if k.Kind != "container" || k.TabPrivilege("logs") != "VM.Console" || k.TabPrivilege("summary") != "VM.Audit" || k.TabPrivilege("console") != "" {
		t.Fatalf("unexpected tabs: %+v", k.Tabs)
	}
	if k.Label.Singular.String() != "Docker container" {
		t.Errorf("text: %q", k.Label.Singular.String())
	}
}

func TestValidateRejects(t *testing.T) {
	cases := map[string]func(m *Manifest){
		"manifestVersion":   func(m *Manifest) { m.ManifestVersion = 2 },
		"invalid plugin id": func(m *Manifest) { m.Plugin.ID = "Docker!" },
		"interface version": func(m *Manifest) { m.Plugin.InterfaceVersions = []string{"0"} },
		"endpoint.scope":    func(m *Manifest) { m.Endpoint.Scope = "cluster" },
		"class":             func(m *Manifest) { m.Kinds[0].Statuses["running"] = Status{Class: "<script>"} },
		"unknown privilege": func(m *Manifest) { m.Kinds[0].Tabs[0].Privilege = "VM.Everything" },
		"unknown kind":      func(m *Manifest) { m.Kinds[0].Tabs[0].Kind = "shell" },
		"icon.svg":          func(m *Manifest) { m.Kinds[0].Icon.SVG = "../../etc/passwd" },
		"icon.fallback":     func(m *Manifest) { m.Kinds[0].Icon.Fallback = `fa" onmouseover="x` },
		"duplicate kind":    func(m *Manifest) { m.Kinds[1].Kind = m.Kinds[0].Kind },
		"invalid or duplicate field": func(m *Manifest) {
			m.Kinds[0].Fields = append(m.Kinds[0].Fields, m.Kinds[0].Fields[0])
		},
	}
	for want, mutate := range cases {
		m := readDockerManifest(t)
		mutate(&m)
		err := m.Validate()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
}

func TestLoadAllSkipsBrokenPlugins(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join("..", "..", "plugins", "docker")
	good := filepath.Join(root, "docker")
	if err := os.MkdirAll(filepath.Join(good, "icons"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{FileName, "icons/container.svg", "icons/stack.svg"} {
		data, _ := os.ReadFile(filepath.Join(src, f))
		_ = os.WriteFile(filepath.Join(good, f), data, 0o644)
	}
	_ = os.WriteFile(filepath.Join(good, ProviderName), []byte("#!/bin/sh\n"), 0o755)

	// Same manifest in a directory with another name: rejected.
	bad := filepath.Join(root, "other")
	_ = os.MkdirAll(bad, 0o755)
	data, _ := os.ReadFile(filepath.Join(src, FileName))
	_ = os.WriteFile(filepath.Join(bad, FileName), data, 0o644)

	plugins, errs := LoadAll(root)
	if len(plugins) != 1 || plugins[0].Manifest.Plugin.ID != "docker" || len(errs) != 1 {
		t.Fatalf("plugins=%d errs=%v", len(plugins), errs)
	}
}

func TestTextAcceptsStringOrMap(t *testing.T) {
	var v struct{ A, B Text }
	if err := json.Unmarshal([]byte(`{"A":"plain","B":{"fr":"bonjour","en":"hello"}}`), &v); err != nil {
		t.Fatal(err)
	}
	if v.A.String() != "plain" || v.B.String() != "hello" {
		t.Fatalf("got %q %q", v.A.String(), v.B.String())
	}
	if err := json.Unmarshal([]byte(`{"A":42}`), &v); err == nil {
		t.Fatal("a number is not a text")
	}
	out, _ := json.Marshal(v)
	if !strings.Contains(string(out), `"fr":"bonjour"`) {
		t.Fatalf("round trip lost the translations: %s", out)
	}
}
