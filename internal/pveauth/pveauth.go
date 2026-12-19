// SPDX-License-Identifier: AGPL-3.0-or-later

// Package pveauth checks a caller's Proxmox VE credentials and privileges by
// asking the local pveproxy, through the public API only.
package pveauth

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// ErrUnauthorized means the credentials are missing, malformed or rejected.
var ErrUnauthorized = errors.New("not authenticated")

// Privs is the set of privileges a user has on one ACL path.
type Privs map[string]bool

// Has tells whether the privilege is granted.
func (p Privs) Has(priv string) bool { return p[priv] }

// List returns the privileges, sorted.
func (p Privs) List() []string {
	out := make([]string, 0, len(p))
	for k := range p {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Checker asks pveproxy for the effective privileges of the caller on a path,
// with GET /api2/json/access/permissions?path=..., which any authenticated
// user may call for themselves. Answers are cached briefly per credential.
type Checker struct {
	// BaseURL of pveproxy, normally https://127.0.0.1:8006.
	BaseURL string
	Client  *http.Client
	TTL     time.Duration
	// NegativeTTL caches rejections, to blunt credential guessing.
	NegativeTTL time.Duration

	mu    sync.Mutex
	cache map[[32]byte]entry
	now   func() time.Time
}

type entry struct {
	privs   Privs
	err     error
	expires time.Time
}

// maxEntries bounds the cache; expired entries are dropped when it is full.
const maxEntries = 4096

// NewChecker returns a Checker with sensible cache durations.
func NewChecker(baseURL string, client *http.Client) *Checker {
	return &Checker{BaseURL: strings.TrimRight(baseURL, "/"), Client: client, TTL: 15 * time.Second, NegativeTTL: 5 * time.Second}
}

// Credential extracts the Proxmox VE credential of a request: the
// Authorization header, holding either "PVEAuthCookie=<ticket>" or
// "PVEAPIToken=<user>!<token>=<secret>". Cookies are deliberately ignored:
// a browser attaches them to cross-site requests, a header it does not, so
// header-only authentication makes cross-site request forgery impossible.
func Credential(r *http.Request) (string, bool) {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(h, "PVEAuthCookie=") || strings.HasPrefix(h, "PVEAPIToken=") {
		return h, len(h) < 8192
	}
	return "", false
}

// Identity returns the user (or token) named by a credential. It is only
// meaningful once Privileges has accepted the credential.
func Identity(cred string) string {
	switch {
	case strings.HasPrefix(cred, "PVEAuthCookie="):
		ticket, err := url.QueryUnescape(strings.TrimPrefix(cred, "PVEAuthCookie="))
		if err != nil {
			return "?"
		}
		// PVE:<user>:<hex time>::<signature>
		parts := strings.SplitN(ticket, ":", 3)
		if len(parts) == 3 && parts[0] == "PVE" {
			if u, err := url.QueryUnescape(parts[1]); err == nil {
				return u
			}
		}
	case strings.HasPrefix(cred, "PVEAPIToken="):
		id, _, _ := strings.Cut(strings.TrimPrefix(cred, "PVEAPIToken="), "=")
		return id
	}
	return "?"
}

// Privileges returns the caller's privileges on path.
func (c *Checker) Privileges(ctx context.Context, cred, path string) (Privs, error) {
	if cred == "" {
		return nil, ErrUnauthorized
	}
	key := sha256.Sum256([]byte(cred + "\x00" + path))
	now := c.clock()

	c.mu.Lock()
	if e, ok := c.cache[key]; ok && now.Before(e.expires) {
		c.mu.Unlock()
		return e.privs, e.err
	}
	c.mu.Unlock()

	privs, err := c.fetch(ctx, cred, path)
	if err != nil && !errors.Is(err, ErrUnauthorized) {
		return nil, err // do not cache transport errors
	}
	ttl := c.TTL
	if err != nil {
		ttl = c.NegativeTTL
	}
	c.mu.Lock()
	if c.cache == nil {
		c.cache = map[[32]byte]entry{}
	}
	if len(c.cache) >= maxEntries {
		for k, e := range c.cache {
			if !now.Before(e.expires) {
				delete(c.cache, k)
			}
		}
		if len(c.cache) >= maxEntries {
			c.cache = map[[32]byte]entry{}
		}
	}
	c.cache[key] = entry{privs: privs, err: err, expires: now.Add(ttl)}
	c.mu.Unlock()
	return privs, err
}

func (c *Checker) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *Checker) fetch(ctx context.Context, cred, path string) (Privs, error) {
	u := c.BaseURL + "/api2/json/access/permissions?path=" + url.QueryEscape(path)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", cred)
	resp, err := c.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("asking pveproxy: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("reading pveproxy answer: %w", err)
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return nil, ErrUnauthorized
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("pveproxy answered %s", resp.Status)
	}
	var out struct {
		Data map[string]map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decoding pveproxy answer: %w", err)
	}
	privs := Privs{}
	for p := range out.Data[path] {
		privs[p] = true
	}
	return privs, nil
}
