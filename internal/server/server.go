// SPDX-License-Identifier: AGPL-3.0-or-later

// Package server is the HTTP API of pve-guest-pluginsd.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Impre-visible/pve-guest-plugins/internal/manifest"
	"github.com/Impre-visible/pve-guest-plugins/internal/pveauth"
	"github.com/Impre-visible/pve-guest-plugins/internal/runner"
	"github.com/Impre-visible/pve-guest-plugins/pkg/provider"
)

// Authorizer returns a caller's privileges on an ACL path.
type Authorizer interface {
	Privileges(ctx context.Context, cred, path string) (pveauth.Privs, error)
}

// Caller runs a provider operation.
type Caller interface {
	Call(ctx context.Context, exe, op string, req, resp any) error
}

// Server serves the daemon API.
type Server struct {
	Version string
	Node    string
	Plugins []*manifest.LoadedPlugin
	Runner  Caller
	Auth    Authorizer
	Loader  []byte
	// AllowedOrigins lists extra browser origins allowed to call the API
	// (for example a reverse proxy in front of the web interface). Any
	// https origin on port 8006 is always allowed. "*" allows every origin.
	AllowedOrigins []string
	// ListTTL is how long a plugin's object list is reused.
	ListTTL time.Duration
	// StaleFor is how long the last good list is kept when a provider fails.
	StaleFor time.Duration
	Log      *slog.Logger

	mu    sync.Mutex
	lists map[string]*listCache
}

type listCache struct {
	mu       sync.Mutex
	objects  []provider.Object
	err      error
	fetched  time.Time
	lastGood time.Time
}

var (
	objectIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:@-]{0,127}$`)
	iconFileRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}\.svg$`)
)

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	if s.ListTTL == 0 {
		s.ListTTL = 4 * time.Second
	}
	if s.StaleFor == 0 {
		s.StaleFor = time.Minute
	}
	if s.Log == nil {
		s.Log = slog.Default()
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /loader.js", s.handleLoader)
	mux.HandleFunc("GET /api/v1/info", s.handleInfo)
	mux.HandleFunc("GET /api/v1/types", s.handleTypes)
	mux.HandleFunc("GET /api/v1/icons/{plugin}/{file}", s.handleIcon)
	mux.HandleFunc("GET /api/v1/resources", s.handleResources)
	mux.HandleFunc("GET /api/v1/nodes/{node}/objects/{plugin}/{endpoint}/{kind}/{id}", s.handleObject)
	mux.HandleFunc("GET /api/v1/nodes/{node}/objects/{plugin}/{endpoint}/{kind}/{id}/logs", s.handleLogs)
	return s.withCommonHeaders(s.withCORS(mux))
}

func (s *Server) withCommonHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) originAllowed(origin string) bool {
	for _, o := range s.AllowedOrigins {
		if o == "*" || o == origin {
			return true
		}
	}
	u, err := url.Parse(origin)
	return err == nil && u.Scheme == "https" && u.Port() == "8006" && u.Path == ""
}

func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Add("Vary", "Origin")
			if s.originAllowed(origin) {
				h := w.Header()
				h.Set("Access-Control-Allow-Origin", origin)
				if r.Method == http.MethodOptions {
					h.Set("Access-Control-Allow-Methods", "GET, POST")
					h.Set("Access-Control-Allow-Headers", "Authorization, CSRFPreventionToken, Content-Type")
					h.Set("Access-Control-Max-Age", "600")
					w.WriteHeader(http.StatusNoContent)
					return
				}
			} else if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintf(w, "pve-guest-pluginsd %s is running on node %s.\n\n"+
		"If you opened this page to accept its certificate, you can close it now\n"+
		"and reload the Proxmox VE web interface.\n", s.Version, s.Node)
}

func (s *Server) handleLoader(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(s.Loader)
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) {
	ids := make([]string, 0, len(s.Plugins))
	for _, p := range s.Plugins {
		ids = append(ids, p.Manifest.Plugin.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":          s.Version,
		"node":             s.Node,
		"interfaceVersion": provider.InterfaceVersion,
		"plugins":          ids,
	})
}

// typeKind is a manifest kind as sent to the loader.
type typeKind struct {
	manifest.Kind
	IconURL string `json:"iconUrl,omitempty"`
}

func (s *Server) handleTypes(w http.ResponseWriter, r *http.Request) {
	type typePlugin struct {
		ID          string     `json:"id"`
		Version     string     `json:"version"`
		DisplayName string     `json:"displayName"`
		Kinds       []typeKind `json:"kinds"`
	}
	plugins := make([]typePlugin, 0, len(s.Plugins))
	for _, p := range s.Plugins {
		tp := typePlugin{ID: p.Manifest.Plugin.ID, Version: p.Manifest.Plugin.Version, DisplayName: p.Manifest.Plugin.DisplayName}
		for _, k := range p.Manifest.Kinds {
			tk := typeKind{Kind: k}
			if k.Icon.SVG != "" {
				tk.IconURL = "/api/v1/icons/" + p.Manifest.Plugin.ID + "/" + filepath.Base(k.Icon.SVG)
			}
			tp.Kinds = append(tp.Kinds, tk)
		}
		plugins = append(plugins, tp)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":          s.Version,
		"node":             s.Node,
		"interfaceVersion": provider.InterfaceVersion,
		"plugins":          plugins,
	})
}

func (s *Server) handleIcon(w http.ResponseWriter, r *http.Request) {
	p := s.plugin(r.PathValue("plugin"))
	file := r.PathValue("file")
	if p == nil || !iconFileRe.MatchString(file) {
		http.NotFound(w, r)
		return
	}
	known := false
	for _, k := range p.Manifest.Kinds {
		if k.Icon.SVG == "icons/"+file {
			known = true
		}
	}
	if !known {
		http.NotFound(w, r)
		return
	}
	data, err := os.ReadFile(filepath.Join(p.Dir, "icons", file))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/svg+xml")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	h.Set("Cache-Control", "max-age=3600")
	// CSS mask images are fetched in CORS mode.
	h.Set("Access-Control-Allow-Origin", "*")
	_, _ = w.Write(data)
}

func (s *Server) plugin(id string) *manifest.LoadedPlugin {
	for _, p := range s.Plugins {
		if p.Manifest.Plugin.ID == id {
			return p
		}
	}
	return nil
}

// nodeACLPath is the ACL path objects of a node-scoped endpoint are checked
// against. Proxmox VE itself never checks VM.* privileges there, so granting
// them on /nodes/<node> only affects plugin objects.
func nodeACLPath(node string) string { return "/nodes/" + node }

// authorize returns the caller's privileges on path, or writes an error.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request, path string) (pveauth.Privs, bool) {
	cred, ok := pveauth.Credential(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "missing or malformed Authorization header")
		return nil, false
	}
	privs, err := s.Auth.Privileges(r.Context(), cred, path)
	switch {
	case errors.Is(err, pveauth.ErrUnauthorized):
		writeError(w, http.StatusUnauthorized, "authentication failed")
		return nil, false
	case err != nil:
		s.Log.Error("permission check failed", "err", err)
		writeError(w, http.StatusBadGateway, "cannot check permissions with pveproxy")
		return nil, false
	}
	return privs, true
}

// apiObject is an object as sent to the loader.
type apiObject struct {
	ID          string         `json:"id"`
	Node        string         `json:"node"`
	Plugin      string         `json:"plugin"`
	Endpoint    string         `json:"endpoint"`
	Kind        string         `json:"kind"`
	ObjectID    string         `json:"objectId"`
	Name        string         `json:"name"`
	Status      string         `json:"status"`
	StatusClass string         `json:"statusClass"`
	Uptime      int64          `json:"uptime,omitempty"`
	Parent      string         `json:"parent,omitempty"`
	Fields      map[string]any `json:"fields,omitempty"`
}

func (s *Server) handleResources(w http.ResponseWriter, r *http.Request) {
	privs, ok := s.authorize(w, r, nodeACLPath(s.Node))
	if !ok {
		return
	}
	type apiError struct {
		Node     string `json:"node"`
		Plugin   string `json:"plugin"`
		Endpoint string `json:"endpoint"`
		Message  string `json:"message"`
	}
	data := []apiObject{}
	errs := []apiError{}
	if privs.Has(manifest.DefaultPrivilege) {
		for _, p := range s.Plugins {
			ep := p.Manifest.Endpoint.Implicit
			objs, err := s.list(r.Context(), p)
			if err != nil {
				errs = append(errs, apiError{Node: s.Node, Plugin: p.Manifest.Plugin.ID, Endpoint: ep.ID, Message: err.Error()})
			}
			for _, o := range objs {
				k, _ := p.Kind(o.Kind)
				if k == nil || !k.Tree.Show {
					continue
				}
				data = append(data, s.toAPI(p, k, o))
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"data":   data,
		"privs":  map[string][]string{s.Node: privs.List()},
		"errors": errs,
	})
}

// list returns the cached object list of a plugin's implicit endpoint.
func (s *Server) list(ctx context.Context, p *manifest.LoadedPlugin) ([]provider.Object, error) {
	s.mu.Lock()
	if s.lists == nil {
		s.lists = map[string]*listCache{}
	}
	lc := s.lists[p.Manifest.Plugin.ID]
	if lc == nil {
		lc = &listCache{}
		s.lists[p.Manifest.Plugin.ID] = lc
	}
	s.mu.Unlock()

	lc.mu.Lock()
	defer lc.mu.Unlock()
	if time.Since(lc.fetched) < s.ListTTL {
		return lc.objects, lc.err
	}
	kinds := make([]string, 0, len(p.Manifest.Kinds))
	for _, k := range p.Manifest.Kinds {
		kinds = append(kinds, k.Kind)
	}
	ep := p.Manifest.Endpoint.Implicit
	req := provider.ListRequest{Endpoint: provider.Endpoint{ID: ep.ID, Config: ep.Config}, Kinds: kinds}
	var resp provider.ListResponse
	// Detach from the request: one slow browser must not cancel the shared
	// refresh, and the runner bounds the duration anyway.
	err := s.Runner.Call(context.WithoutCancel(ctx), p.Provider, provider.OpList, req, &resp)
	lc.fetched = time.Now()
	if err != nil {
		s.Log.Warn("list failed", "plugin", p.Manifest.Plugin.ID, "err", err)
		lc.err = err
		if time.Since(lc.lastGood) > s.StaleFor {
			lc.objects = nil
		}
		return lc.objects, lc.err
	}
	valid := resp.Objects[:0]
	for _, o := range resp.Objects {
		if verr := validateObject(p, o); verr != nil {
			s.Log.Warn("dropping invalid object", "plugin", p.Manifest.Plugin.ID, "err", verr)
			continue
		}
		valid = append(valid, o)
	}
	lc.objects, lc.err, lc.lastGood = valid, nil, time.Now()
	return lc.objects, nil
}

func validateObject(p *manifest.LoadedPlugin, o provider.Object) error {
	if _, ok := p.Kind(o.Kind); !ok {
		return fmt.Errorf("undeclared kind %q", o.Kind)
	}
	if !objectIDRe.MatchString(o.ID) {
		return fmt.Errorf("invalid object id %q", o.ID)
	}
	return nil
}

// cleanName removes control characters and bounds the length of a label.
func cleanName(name, fallback string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	if runes := []rune(name); len(runes) > 128 {
		name = string(runes[:128])
	}
	if strings.TrimSpace(name) == "" {
		return fallback
	}
	return name
}

func (s *Server) toAPI(p *manifest.LoadedPlugin, k *manifest.Kind, o provider.Object) apiObject {
	ep := p.Manifest.Endpoint.Implicit.ID
	class := "unknown"
	if st, ok := k.Statuses[o.Status]; ok {
		class = st.Class
	}
	fields := map[string]any{}
	for _, f := range k.Fields {
		if v, ok := o.Fields[f.Name]; ok {
			fields[f.Name] = v
		}
	}
	parent := ""
	if pk, pid, ok := strings.Cut(o.Parent, "/"); ok {
		if _, known := p.Kind(pk); known && objectIDRe.MatchString(pid) {
			parent = o.Parent
		}
	}
	return apiObject{
		ID:          strings.Join([]string{"pgp", s.Node, p.Manifest.Plugin.ID, ep, o.Kind, o.ID}, "/"),
		Node:        s.Node,
		Plugin:      p.Manifest.Plugin.ID,
		Endpoint:    ep,
		Kind:        o.Kind,
		ObjectID:    o.ID,
		Name:        cleanName(o.Name, o.ID),
		Status:      o.Status,
		StatusClass: class,
		Uptime:      o.Uptime,
		Parent:      parent,
		Fields:      fields,
	}
}

// objectTarget resolves and authorizes the object named by the URL. It
// returns the plugin, kind and caller privileges, or writes an error.
func (s *Server) objectTarget(w http.ResponseWriter, r *http.Request, tabKind string) (*manifest.LoadedPlugin, *manifest.Kind, pveauth.Privs, bool) {
	node := r.PathValue("node")
	p := s.plugin(r.PathValue("plugin"))
	if p == nil {
		writeError(w, http.StatusNotFound, "unknown plugin")
		return nil, nil, nil, false
	}
	k, ok := p.Kind(r.PathValue("kind"))
	if !ok || r.PathValue("endpoint") != p.Manifest.Endpoint.Implicit.ID || !objectIDRe.MatchString(r.PathValue("id")) {
		writeError(w, http.StatusNotFound, "unknown object")
		return nil, nil, nil, false
	}
	need := k.TabPrivilege(tabKind)
	if need == "" {
		writeError(w, http.StatusNotFound, "this kind has no "+tabKind+" tab")
		return nil, nil, nil, false
	}
	if node != s.Node {
		// Relaying to the other nodes of a cluster comes with milestone J5.
		writeError(w, http.StatusNotImplemented, "objects of other nodes are not reachable yet")
		return nil, nil, nil, false
	}
	privs, ok := s.authorize(w, r, nodeACLPath(node))
	if !ok {
		return nil, nil, nil, false
	}
	if !privs.Has(need) {
		writeError(w, http.StatusForbidden, "permission check failed ("+need+" on "+nodeACLPath(node)+")")
		return nil, nil, nil, false
	}
	return p, k, privs, true
}

func (s *Server) providerError(w http.ResponseWriter, err error) {
	var rerr *runner.Error
	switch {
	case runner.IsNotFound(err):
		writeError(w, http.StatusNotFound, "object not found")
	case errors.As(err, &rerr) && rerr.Code == "timeout":
		writeError(w, http.StatusGatewayTimeout, err.Error())
	default:
		s.Log.Warn("provider call failed", "err", err)
		writeError(w, http.StatusBadGateway, err.Error())
	}
}

func (s *Server) handleObject(w http.ResponseWriter, r *http.Request) {
	p, k, privs, ok := s.objectTarget(w, r, "summary")
	if !ok {
		return
	}
	ep := p.Manifest.Endpoint.Implicit
	req := provider.GetRequest{Endpoint: provider.Endpoint{ID: ep.ID, Config: ep.Config}, Kind: k.Kind, ID: r.PathValue("id")}
	var resp provider.GetResponse
	if err := s.Runner.Call(r.Context(), p.Provider, provider.OpGet, req, &resp); err != nil {
		s.providerError(w, err)
		return
	}
	if err := validateObject(p, resp.Object); err != nil || resp.Object.Kind != k.Kind {
		writeError(w, http.StatusBadGateway, "provider returned an invalid object")
		return
	}
	out := map[string]any{"object": s.toAPI(p, k, resp.Object)}
	if need := k.TabPrivilege("json"); need != "" && privs.Has(need) && resp.Raw != nil {
		out["raw"] = resp.Raw
	}
	if len(resp.Metrics) > 0 {
		metrics := map[string]float64{}
		for name := range k.Metrics {
			if v, ok := resp.Metrics[name]; ok {
				metrics[name] = v
			}
		}
		out["metrics"] = metrics
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	p, k, _, ok := s.objectTarget(w, r, "logs")
	if !ok {
		return
	}
	tail := 500
	if v := r.URL.Query().Get("tail"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 5000 {
			writeError(w, http.StatusBadRequest, "tail must be between 1 and 5000")
			return
		}
		tail = n
	}
	ep := p.Manifest.Endpoint.Implicit
	req := provider.LogsRequest{Endpoint: provider.Endpoint{ID: ep.ID, Config: ep.Config}, Kind: k.Kind, ID: r.PathValue("id"), Tail: tail}
	var resp provider.LogsResponse
	if err := s.Runner.Call(r.Context(), p.Provider, provider.OpLogs, req, &resp); err != nil {
		s.providerError(w, err)
		return
	}
	if resp.Lines == nil {
		resp.Lines = []provider.LogLine{}
	}
	writeJSON(w, http.StatusOK, resp)
}
