// SPDX-License-Identifier: AGPL-3.0-or-later

// Package tlsutil finds the node certificate Proxmox VE uses for its web
// interface, serves it, and pins it when talking to the local pveproxy.
package tlsutil

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sync"
	"time"
)

// Proxmox VE certificate files. pveproxy prefers the custom (ACME or uploaded)
// pair and falls back to the cluster-CA-signed node certificate.
const (
	customCert = "/etc/pve/local/pveproxy-ssl.pem"
	customKey  = "/etc/pve/local/pveproxy-ssl.key"
	nodeCert   = "/etc/pve/local/pve-ssl.pem"
	nodeKey    = "/etc/pve/local/pve-ssl.key"
)

// NodeCertFiles returns the certificate and key pveproxy serves.
func NodeCertFiles() (cert, key string, err error) {
	if fileExists(customCert) && fileExists(customKey) {
		return customCert, customKey, nil
	}
	if fileExists(nodeCert) && fileExists(nodeKey) {
		return nodeCert, nodeKey, nil
	}
	return "", "", errors.New("no Proxmox VE node certificate found in /etc/pve/local")
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// Reloader serves a certificate pair and reloads it when the files change,
// for example after an ACME renewal.
type Reloader struct {
	certFile, keyFile string

	mu      sync.Mutex
	cert    *tls.Certificate
	modTime time.Time
	checked time.Time
}

// NewReloader loads the pair once to fail early.
func NewReloader(certFile, keyFile string) (*Reloader, error) {
	r := &Reloader{certFile: certFile, keyFile: keyFile}
	if err := r.load(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *Reloader) load() error {
	st, err := os.Stat(r.certFile)
	if err != nil {
		return err
	}
	c, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if err != nil {
		return fmt.Errorf("loading %s: %w", r.certFile, err)
	}
	r.cert, r.modTime = &c, st.ModTime()
	return nil
}

// GetCertificate is a tls.Config callback.
func (r *Reloader) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if time.Since(r.checked) > time.Minute {
		r.checked = time.Now()
		if st, err := os.Stat(r.certFile); err == nil && !st.ModTime().Equal(r.modTime) {
			_ = r.load() // keep the old certificate if the new one is unreadable
		}
	}
	return r.cert, nil
}

// LeafFromFile returns the first certificate of a PEM file.
func LeafFromFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	for {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			return nil, fmt.Errorf("%s: no certificate", path)
		}
		if block.Type == "CERTIFICATE" {
			if _, err := x509.ParseCertificate(block.Bytes); err != nil {
				return nil, err
			}
			return block.Bytes, nil
		}
	}
}

// PinnedClient returns an HTTP client that accepts exactly the certificate
// stored in certFile (re-read on mismatch, to follow renewals). It is meant
// for the local pveproxy at 127.0.0.1, whose certificate does not have to name
// that address.
func PinnedClient(certFile string, timeout time.Duration) *http.Client {
	var (
		mu   sync.Mutex
		leaf []byte
	)
	verify := func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return errors.New("pveproxy sent no certificate")
		}
		got := cs.PeerCertificates[0].Raw
		mu.Lock()
		defer mu.Unlock()
		if leaf != nil && bytes.Equal(leaf, got) {
			return nil
		}
		fresh, err := LeafFromFile(certFile)
		if err != nil {
			return fmt.Errorf("reading pinned certificate: %w", err)
		}
		leaf = fresh
		if !bytes.Equal(leaf, got) {
			return errors.New("pveproxy certificate does not match " + certFile)
		}
		return nil
	}
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{
			// Verification is done by VerifyConnection against the pinned
			// certificate, which is the documented way to pin in Go.
			InsecureSkipVerify: true, //nolint:gosec
			VerifyConnection:   verify,
			MinVersion:         tls.VersionTLS12,
		},
		MaxIdleConns:    8,
		IdleConnTimeout: 60 * time.Second,
	}
	return &http.Client{Transport: tr, Timeout: timeout}
}
