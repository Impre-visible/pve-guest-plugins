# SPDX-License-Identifier: AGPL-3.0-or-later

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
GO ?= go
ARCH ?= $(shell $(GO) env GOARCH)
LDFLAGS = -s -w -X main.version=$(VERSION)
NAME = pve-guest-plugins-$(VERSION)-$(ARCH)
STAGE = dist/$(NAME)
LIB = $(STAGE)/files/usr/lib/pve-guest-plugins
SHELL_SCRIPTS = scripts/pve-guest-plugins-ui packaging/install.sh packaging/uninstall.sh test/demo/demo.sh

.PHONY: all build test dist bench clean

all: build

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o bin/pve-guest-pluginsd ./cmd/pve-guest-pluginsd
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o bin/docker-provider ./plugins/docker/provider

test:
	$(GO) vet ./...
	$(GO) test ./...
	node --check ui/loader.js
	for f in $(SHELL_SCRIPTS); do sh -n $$f || exit 1; done

# A directory and tarball to copy to a node, holding install.sh.
dist: build
	rm -rf $(STAGE)
	install -D -m 0755 bin/pve-guest-pluginsd $(LIB)/pve-guest-pluginsd
	install -D -m 0755 bin/docker-provider $(LIB)/plugins/docker/provider
	install -D -m 0644 plugins/docker/manifest.json $(LIB)/plugins/docker/manifest.json
	install -d $(LIB)/plugins/docker/icons
	install -m 0644 plugins/docker/icons/*.svg $(LIB)/plugins/docker/icons/
	install -D -m 0755 scripts/pve-guest-plugins-ui $(STAGE)/files/usr/sbin/pve-guest-plugins-ui
	install -D -m 0644 packaging/pve-guest-pluginsd.service $(STAGE)/files/etc/systemd/system/pve-guest-pluginsd.service
	install -D -m 0644 packaging/80pve-guest-plugins $(STAGE)/apt/80pve-guest-plugins
	install -m 0755 packaging/install.sh packaging/uninstall.sh $(STAGE)/
	install -m 0644 LICENSE README.md $(STAGE)/
	cp -r test/demo $(STAGE)/demo
	tar -C dist -czf dist/$(NAME).tar.gz $(NAME)
	@echo "ready: $(STAGE)/install.sh (and dist/$(NAME).tar.gz)"

# Browser test bench, see test/ui/README.md (needs PVE_SRC and FA_DIR).
bench:
	node test/ui/run.mjs

clean:
	rm -rf bin dist test/ui/build test/ui/artifacts
