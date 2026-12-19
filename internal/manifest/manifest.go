// SPDX-License-Identifier: AGPL-3.0-or-later

// Package manifest loads and validates plugin manifests.
package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/Impre-visible/pve-guest-plugins/pkg/provider"
)

// FileName is the manifest file in a plugin directory.
const FileName = "manifest.json"

// ProviderName is the provider executable in a plugin directory.
const ProviderName = "provider"

var (
	pluginIDRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)
	kindRe     = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	tabIDRe    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	fieldRe    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
	iconRe     = regexp.MustCompile(`^icons/[a-z0-9][a-z0-9_-]{0,63}\.svg$`)
	faRe       = regexp.MustCompile(`^(fa|x-fa)[a-z0-9 -]{0,80}$`)
)

// StatusClasses are the CSS status classes of the Proxmox VE tree icons
// (www/css/ext6-pve.css) a plugin status may map to.
var StatusClasses = map[string]bool{"running": true, "stopped": true, "paused": true, "unknown": true}

// TabKinds are the tab kinds of manifest version 1. The loader renders the
// ones it knows and shows a placeholder for the others.
var TabKinds = map[string]bool{
	"summary": true, "logs": true, "json": true,
	"config": true, "console": true, "charts": true, "table": true, "tasks": true, "iframe": true,
}

// Privileges are the privilege names of Proxmox VE 9 (pve-access-control,
// PVE::AccessControl, $privgroups). A manifest may only require these.
var Privileges = map[string]bool{}

func init() {
	for _, p := range strings.Fields(`Datastore.Allocate Datastore.AllocateSpace Datastore.AllocateTemplate
		Datastore.Audit Group.Allocate Mapping.Audit Mapping.Modify Mapping.Use Permissions.Modify
		Pool.Allocate Pool.Audit Realm.Allocate Realm.AllocateUser SDN.Allocate SDN.Audit SDN.Use
		Sys.AccessNetwork Sys.Audit Sys.Console Sys.Incoming Sys.Modify Sys.PowerMgmt Sys.Syslog
		User.Modify VM.Allocate VM.Audit VM.Backup VM.Clone VM.Config.CDROM VM.Config.CPU
		VM.Config.Cloudinit VM.Config.Disk VM.Config.HWType VM.Config.Memory VM.Config.Network
		VM.Config.Options VM.Console VM.GuestAgent.Audit VM.GuestAgent.FileRead
		VM.GuestAgent.FileSystemMgmt VM.GuestAgent.FileWrite VM.GuestAgent.Unrestricted VM.Migrate
		VM.PowerMgmt VM.Replicate VM.Snapshot VM.Snapshot.Rollback`) {
		Privileges[p] = true
	}
}

// DefaultPrivilege is required to see an object at all.
const DefaultPrivilege = "VM.Audit"

// Text is a user-visible string: either a plain string or a map from language
// code to string, for example {"en": "Logs", "fr": "Journaux"}.
type Text json.RawMessage

// MarshalJSON keeps the original form.
func (t Text) MarshalJSON() ([]byte, error) {
	if len(t) == 0 {
		return []byte(`""`), nil
	}
	return []byte(t), nil
}

// UnmarshalJSON accepts a string or a map of strings.
func (t *Text) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*t = Text(append([]byte(nil), b...))
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		return errors.New("text must be a string or an object of strings")
	}
	if len(m) == 0 {
		return errors.New("text object is empty")
	}
	*t = Text(append([]byte(nil), b...))
	return nil
}

// String returns the English (or first) form, for logs and error messages.
func (t Text) String() string {
	var s string
	if json.Unmarshal(t, &s) == nil {
		return s
	}
	var m map[string]string
	_ = json.Unmarshal(t, &m)
	if v, ok := m["en"]; ok {
		return v
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) > 0 {
		return m[keys[0]]
	}
	return ""
}

// Manifest is a plugin manifest, version 1.
type Manifest struct {
	ManifestVersion int      `json:"manifestVersion"`
	Plugin          Plugin   `json:"plugin"`
	Endpoint        Endpoint `json:"endpoint"`
	Kinds           []Kind   `json:"kinds"`
}

// Plugin identifies the plugin.
type Plugin struct {
	ID                string            `json:"id"`
	Version           string            `json:"version"`
	DisplayName       string            `json:"displayName"`
	InterfaceVersions []string          `json:"interfaceVersions"`
	Requires          map[string]string `json:"requires,omitempty"`
}

// Endpoint describes where a plugin's objects live. In milestone J2 only an
// implicit per-node endpoint is supported.
type Endpoint struct {
	Scope    string    `json:"scope"`
	Implicit *Implicit `json:"implicit,omitempty"`
}

// Implicit is an endpoint that exists on every node without configuration.
type Implicit struct {
	ID     string          `json:"id"`
	Config json.RawMessage `json:"config,omitempty"`
}

// Kind is one type of object.
type Kind struct {
	Kind     string                `json:"kind"`
	Label    Label                 `json:"label"`
	Icon     Icon                  `json:"icon"`
	Tree     Tree                  `json:"tree"`
	Statuses map[string]Status     `json:"statuses"`
	Fields   []Field               `json:"fields,omitempty"`
	Metrics  map[string]MetricSpec `json:"metrics,omitempty"`
	Tabs     []Tab                 `json:"tabs"`
}

// Label names the kind.
type Label struct {
	Singular Text `json:"singular"`
	Plural   Text `json:"plural"`
}

// Icon is an SVG shipped by the plugin, with a Font Awesome fallback.
type Icon struct {
	SVG      string `json:"svg,omitempty"`
	Fallback string `json:"fallback"`
}

// Tree says whether and where objects of the kind appear in the resource tree.
type Tree struct {
	Show  bool    `json:"show"`
	Order float64 `json:"order"`
}

// Status maps a plugin status to a tree icon class.
type Status struct {
	Class string `json:"class"`
	Label Text   `json:"label,omitempty"`
}

// Field is one value of an object, shown in summaries and tables.
type Field struct {
	Name  string `json:"name"`
	Title Text   `json:"title"`
	Type  string `json:"type"`
}

// MetricSpec is one instantaneous metric returned by "get".
type MetricSpec struct {
	Title Text   `json:"title"`
	Unit  string `json:"unit"`
}

// Tab is one tab of the object panel.
type Tab struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Title     Text   `json:"title"`
	IconCls   string `json:"iconCls,omitempty"`
	Privilege string `json:"privilege,omitempty"`
}

// LoadedPlugin is a validated plugin found on disk.
type LoadedPlugin struct {
	Dir      string
	Manifest Manifest
	// Provider is the absolute path of the provider executable.
	Provider string
}

// Kind returns the kind with the given name.
func (p *LoadedPlugin) Kind(name string) (*Kind, bool) {
	for i := range p.Manifest.Kinds {
		if p.Manifest.Kinds[i].Kind == name {
			return &p.Manifest.Kinds[i], true
		}
	}
	return nil, false
}

// TabPrivilege returns the privilege a tab kind requires on a kind, or "" if
// the kind has no such tab.
func (k *Kind) TabPrivilege(tabKind string) string {
	for _, t := range k.Tabs {
		if t.Kind == tabKind {
			if t.Privilege != "" {
				return t.Privilege
			}
			return DefaultPrivilege
		}
	}
	return ""
}

// Load reads and validates the plugin in dir. The directory name must be the
// plugin ID.
func Load(dir string) (*LoadedPlugin, error) {
	raw, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("%s: %w", FileName, err)
	}
	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", FileName, err)
	}
	if base := filepath.Base(dir); base != m.Plugin.ID {
		return nil, fmt.Errorf("plugin id %q does not match its directory %q", m.Plugin.ID, base)
	}
	prov := filepath.Join(dir, ProviderName)
	st, err := os.Stat(prov)
	if err != nil {
		return nil, fmt.Errorf("provider: %w", err)
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0o111 == 0 {
		return nil, fmt.Errorf("provider %s is not an executable file", prov)
	}
	for _, k := range m.Kinds {
		if k.Icon.SVG == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, k.Icon.SVG)); err != nil {
			return nil, fmt.Errorf("kind %q: icon: %w", k.Kind, err)
		}
	}
	abs, err := filepath.Abs(prov)
	if err != nil {
		return nil, err
	}
	return &LoadedPlugin{Dir: dir, Manifest: m, Provider: abs}, nil
}

// LoadAll loads every plugin directory under root. Invalid plugins are
// skipped and reported in the returned error list, so that one broken plugin
// never takes the others down.
func LoadAll(root string) ([]*LoadedPlugin, []error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, []error{err}
	}
	var (
		plugins []*LoadedPlugin
		errs    []error
		seen    = map[string]bool{}
	)
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		p, err := Load(filepath.Join(root, e.Name()))
		if err != nil {
			errs = append(errs, fmt.Errorf("plugin %s: %w", e.Name(), err))
			continue
		}
		if seen[p.Manifest.Plugin.ID] {
			errs = append(errs, fmt.Errorf("plugin %s: duplicate id", e.Name()))
			continue
		}
		seen[p.Manifest.Plugin.ID] = true
		plugins = append(plugins, p)
	}
	return plugins, errs
}

// Validate checks a manifest.
func (m *Manifest) Validate() error {
	if m.ManifestVersion != 1 {
		return fmt.Errorf("unsupported manifestVersion %d (want 1)", m.ManifestVersion)
	}
	p := m.Plugin
	if !pluginIDRe.MatchString(p.ID) {
		return fmt.Errorf("invalid plugin id %q", p.ID)
	}
	if p.Version == "" || p.DisplayName == "" {
		return errors.New("plugin.version and plugin.displayName are required")
	}
	speaks := false
	for _, v := range p.InterfaceVersions {
		if v == provider.InterfaceVersion {
			speaks = true
		}
	}
	if !speaks {
		return fmt.Errorf("plugin does not speak interface version %s", provider.InterfaceVersion)
	}
	if m.Endpoint.Scope != "node" {
		return fmt.Errorf("endpoint.scope %q is not supported yet (only \"node\")", m.Endpoint.Scope)
	}
	if m.Endpoint.Implicit == nil || !kindRe.MatchString(m.Endpoint.Implicit.ID) {
		return errors.New("endpoint.implicit with a valid id is required in this version")
	}
	if len(m.Kinds) == 0 {
		return errors.New("at least one kind is required")
	}
	kinds := map[string]bool{}
	for i := range m.Kinds {
		if err := m.Kinds[i].validate(); err != nil {
			return fmt.Errorf("kind %q: %w", m.Kinds[i].Kind, err)
		}
		if kinds[m.Kinds[i].Kind] {
			return fmt.Errorf("duplicate kind %q", m.Kinds[i].Kind)
		}
		kinds[m.Kinds[i].Kind] = true
	}
	return nil
}

func (k *Kind) validate() error {
	if !kindRe.MatchString(k.Kind) {
		return errors.New("invalid kind name")
	}
	if len(k.Label.Singular) == 0 || len(k.Label.Plural) == 0 {
		return errors.New("label.singular and label.plural are required")
	}
	if k.Icon.SVG != "" && !iconRe.MatchString(k.Icon.SVG) {
		return fmt.Errorf("icon.svg %q must match icons/<name>.svg", k.Icon.SVG)
	}
	if !faRe.MatchString(k.Icon.Fallback) {
		return fmt.Errorf("icon.fallback %q must be Font Awesome classes", k.Icon.Fallback)
	}
	if len(k.Statuses) == 0 {
		return errors.New("statuses are required")
	}
	for name, s := range k.Statuses {
		if !kindRe.MatchString(name) {
			return fmt.Errorf("invalid status name %q", name)
		}
		if !StatusClasses[s.Class] {
			return fmt.Errorf("status %q: class %q is not one of running, stopped, paused, unknown", name, s.Class)
		}
	}
	fields := map[string]bool{}
	for _, f := range k.Fields {
		if !fieldRe.MatchString(f.Name) || fields[f.Name] {
			return fmt.Errorf("invalid or duplicate field %q", f.Name)
		}
		switch f.Type {
		case "string", "number", "date", "bytes", "boolean":
		default:
			return fmt.Errorf("field %q: unknown type %q", f.Name, f.Type)
		}
		fields[f.Name] = true
	}
	for name, ms := range k.Metrics {
		if !fieldRe.MatchString(name) {
			return fmt.Errorf("invalid metric name %q", name)
		}
		switch ms.Unit {
		case "fraction", "bytes", "count":
		default:
			return fmt.Errorf("metric %q: unknown unit %q", name, ms.Unit)
		}
	}
	if len(k.Tabs) == 0 {
		return errors.New("at least one tab is required")
	}
	tabs := map[string]bool{}
	for _, t := range k.Tabs {
		if !tabIDRe.MatchString(t.ID) || tabs[t.ID] {
			return fmt.Errorf("invalid or duplicate tab id %q", t.ID)
		}
		tabs[t.ID] = true
		if !TabKinds[t.Kind] {
			return fmt.Errorf("tab %q: unknown kind %q", t.ID, t.Kind)
		}
		if t.IconCls != "" && !faRe.MatchString(t.IconCls) {
			return fmt.Errorf("tab %q: iconCls must be Font Awesome classes", t.ID)
		}
		if t.Privilege != "" && !Privileges[t.Privilege] {
			return fmt.Errorf("tab %q: unknown privilege %q", t.ID, t.Privilege)
		}
	}
	return nil
}
