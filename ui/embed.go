// SPDX-License-Identifier: AGPL-3.0-or-later

// Package ui embeds the browser-side loader.
package ui

import _ "embed"

// Loader is the JavaScript added to the Proxmox VE web interface.
//
//go:embed loader.js
var Loader []byte
