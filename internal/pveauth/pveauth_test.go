// SPDX-License-Identifier: AGPL-3.0-or-later

package pveauth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Impre-visible/pve-guest-plugins/internal/tlsutil"
)

// fakePveproxy answers /access/permissions like Proxmox VE does.
func fakePveproxy(t *testing.T, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/api2/json/access/permissions" {
			http.NotFound(w, r)
			return
		}
		switch r.Header.Get("Authorization") {
		case "PVEAuthCookie=PVE%3Aalice%40pve%3A65A1B2C3%3A%3Asig":
			_, _ = w.Write([]byte(`{"data":{"` + r.URL.Query().Get("path") + `":{"VM.Audit":1,"VM.Console":0}}}`))
		case "PVEAPIToken=bob@pve!ci=secret":
			_, _ = w.Write([]byte(`{"data":{}}`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
}

func pinFor(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "pveproxy.pem")
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPrivilegesAndCache(t *testing.T) {
	var hits atomic.Int32
	srv := fakePveproxy(t, &hits)
	defer srv.Close()
	c := NewChecker(srv.URL, tlsutil.PinnedClient(pinFor(t, srv), 5*time.Second))
	ctx := context.Background()

	alice := "PVEAuthCookie=PVE%3Aalice%40pve%3A65A1B2C3%3A%3Asig"
	for i := 0; i < 3; i++ {
		privs, err := c.Privileges(ctx, alice, "/nodes/pve1")
		if err != nil || !privs.Has("VM.Audit") || !privs.Has("VM.Console") || privs.Has("Sys.Modify") {
			t.Fatalf("got %v %v", privs, err)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("pveproxy asked %d times, want 1 (cache)", hits.Load())
	}
	if Identity(alice) != "alice@pve" {
		t.Errorf("identity: %q", Identity(alice))
	}

	privs, err := c.Privileges(ctx, "PVEAPIToken=bob@pve!ci=secret", "/nodes/pve1")
	if err != nil || len(privs) != 0 {
		t.Fatalf("token without rights: %v %v", privs, err)
	}
	if Identity("PVEAPIToken=bob@pve!ci=secret") != "bob@pve!ci" {
		t.Error("token identity")
	}

	for i := 0; i < 2; i++ {
		if _, err := c.Privileges(ctx, "PVEAuthCookie=forged", "/nodes/pve1"); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("forged: got %v", err)
		}
	}
	if hits.Load() != 3 {
		t.Fatalf("rejections should be cached too, pveproxy asked %d times", hits.Load())
	}
}

// otherCertPin writes a freshly generated self-signed certificate: every
// httptest server shares one built-in certificate, so another server would
// not do.
func otherCertPin(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "not-pveproxy"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "other.pem")
	if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPinnedClientRejectsOtherCertificate(t *testing.T) {
	var hits atomic.Int32
	srv := fakePveproxy(t, &hits)
	defer srv.Close()

	c := NewChecker(srv.URL, tlsutil.PinnedClient(otherCertPin(t), 5*time.Second))
	_, err := c.Privileges(context.Background(), "PVEAuthCookie=x", "/")
	if err == nil || errors.Is(err, ErrUnauthorized) || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("expected a pinning error, got %v", err)
	}
	if hits.Load() != 0 {
		t.Fatal("request reached a server with the wrong certificate")
	}
}

func TestCredential(t *testing.T) {
	cases := map[string]bool{
		"PVEAuthCookie=abc":    true,
		"PVEAPIToken=a@b!c=d":  true,
		"Bearer abc":           false,
		"":                     false,
		"PVEAuthCookieX=abc":   false,
		"pveauthcookie=abc":    false,
		"Basic cm9vdDpwYXNz==": false,
	}
	for h, want := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		if h != "" {
			r.Header.Set("Authorization", h)
		}
		if _, got := Credential(r); got != want {
			t.Errorf("%q: got %v", h, got)
		}
	}
}
