// SPDX-License-Identifier: AGPL-3.0-or-later

// Command pve-guest-pluginsd serves plugin objects to the Proxmox VE web
// interface. It runs on every node, as root, next to pveproxy.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Impre-visible/pve-guest-plugins/internal/manifest"
	"github.com/Impre-visible/pve-guest-plugins/internal/pveauth"
	"github.com/Impre-visible/pve-guest-plugins/internal/runner"
	"github.com/Impre-visible/pve-guest-plugins/internal/server"
	"github.com/Impre-visible/pve-guest-plugins/internal/tlsutil"
	"github.com/Impre-visible/pve-guest-plugins/ui"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	var (
		listen     = flag.String("listen", ":8106", "address to listen on (HTTPS)")
		pluginsDir = flag.String("plugins", "/usr/lib/pve-guest-plugins/plugins", "directory holding one sub-directory per plugin")
		pveproxy   = flag.String("pveproxy", "https://127.0.0.1:8006", "local pveproxy used to check permissions")
		node       = flag.String("node", "", "Proxmox VE node name (default: short host name)")
		certFile   = flag.String("cert", "", "TLS certificate (default: the one pveproxy serves)")
		keyFile    = flag.String("key", "", "TLS key (default: the one pveproxy serves)")
		pinFile    = flag.String("pveproxy-cert", "", "certificate pveproxy is expected to present (default: same as -cert)")
		origins    = flag.String("allowed-origins", "", "comma-separated extra browser origins, for example https://pve.example.com")
		debug      = flag.Bool("debug", false, "verbose logging")
	)
	flag.Parse()

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	if err := run(log, *listen, *pluginsDir, *pveproxy, *node, *certFile, *keyFile, *pinFile, *origins); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger, listen, pluginsDir, pveproxy, node, certFile, keyFile, pinFile, origins string) error {
	if node == "" {
		h, err := os.Hostname()
		if err != nil {
			return err
		}
		// Proxmox VE names a node after the first label of the host name.
		node, _, _ = strings.Cut(h, ".")
	}

	if certFile == "" || keyFile == "" {
		var err error
		certFile, keyFile, err = tlsutil.NodeCertFiles()
		if err != nil {
			return err
		}
	}
	if pinFile == "" {
		pinFile = certFile
	}
	reloader, err := tlsutil.NewReloader(certFile, keyFile)
	if err != nil {
		return err
	}

	plugins, errs := manifest.LoadAll(pluginsDir)
	for _, e := range errs {
		log.Warn("plugin skipped", "err", e)
	}
	for _, p := range plugins {
		log.Info("plugin loaded", "id", p.Manifest.Plugin.ID, "version", p.Manifest.Plugin.Version)
	}

	var allowed []string
	for _, o := range strings.Split(origins, ",") {
		if o = strings.TrimSpace(o); o != "" {
			allowed = append(allowed, o)
		}
	}

	srv := &server.Server{
		Version:        version,
		Node:           node,
		Plugins:        plugins,
		Runner:         runner.New(node),
		Auth:           pveauth.NewChecker(pveproxy, tlsutil.PinnedClient(pinFile, 10*time.Second)),
		Loader:         ui.Loader,
		AllowedOrigins: allowed,
		Log:            log,
	}
	httpSrv := &http.Server{
		Addr:              listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		TLSConfig: &tls.Config{
			MinVersion:     tls.VersionTLS12,
			GetCertificate: reloader.GetCertificate,
		},
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelDebug),
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	errc := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", listen, "node", node, "version", version)
		errc <- httpSrv.ListenAndServeTLS("", "")
	}()
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serving: %w", err)
		}
	case <-ctx.Done():
		log.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return httpSrv.Shutdown(shutdownCtx)
	}
	return nil
}
