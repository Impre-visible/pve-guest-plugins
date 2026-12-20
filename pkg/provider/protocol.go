// SPDX-License-Identifier: AGPL-3.0-or-later

// Package provider defines the contract between pve-guest-pluginsd and a
// plugin's provider executable, and helpers to write providers in Go.
//
// The daemon runs the provider as `provider <operation>`, writes one JSON
// request on its standard input and reads one JSON response from its standard
// output. The exit status tells success from failure (see ExitCode*).
package provider

import "encoding/json"

// InterfaceVersion is the version of this contract. A provider lists the
// versions it speaks in its describe response; the daemon ignores a plugin
// that does not speak this one.
const InterfaceVersion = "1"

// Operations of interface version 1. Milestone J2 only uses the read-only ones.
const (
	OpDescribe = "describe"
	OpList     = "list"
	OpGet      = "get"
	OpLogs     = "logs"
)

// Exit codes. Any other non-zero code is a generic error.
const (
	ExitOK          = 0
	ExitError       = 1
	ExitNotFound    = 30
	ExitConflict    = 31
	ExitUnsupported = 32
	ExitUnreachable = 33
)

// Environment variables set by the daemon. The environment is otherwise
// cleared, apart from PATH and LANG.
const (
	EnvInterfaceVersion = "PGP_INTERFACE_VERSION"
	EnvCommand          = "PGP_COMMAND"
	EnvNode             = "PGP_NODE"
	EnvPluginDir        = "PGP_PLUGIN_DIR"
)

// Endpoint is one place a plugin talks to: a Docker socket, a Kubernetes
// cluster, a BMC… Config holds the plugin-specific settings.
type Endpoint struct {
	ID     string          `json:"id"`
	Config json.RawMessage `json:"config,omitempty"`
}

// Object is one item a plugin manages, as listed in the resource tree.
type Object struct {
	Kind string `json:"kind"`
	// ID must be stable and unique within (endpoint, kind). Allowed
	// characters: letters, digits and ._:@- ; at most 128 characters.
	ID string `json:"id"`
	// Name is the label shown to users.
	Name string `json:"name"`
	// Status must be one of the statuses the manifest declares for the kind.
	Status string `json:"status"`
	// Uptime in seconds, 0 when not running or unknown.
	Uptime int64 `json:"uptime,omitempty"`
	// Parent optionally names another object of the same endpoint, as
	// "<kind>/<id>" (for example a container's Compose stack).
	Parent string `json:"parent,omitempty"`
	// Fields holds the values of the fields the manifest declares.
	Fields map[string]any `json:"fields,omitempty"`
}

// DescribeResponse answers OpDescribe.
type DescribeResponse struct {
	InterfaceVersions []string `json:"interfaceVersions"`
	Kinds             []string `json:"kinds"`
}

// ListRequest asks for every object of the given kinds on one endpoint.
type ListRequest struct {
	Endpoint Endpoint `json:"endpoint"`
	Kinds    []string `json:"kinds"`
}

// ListResponse answers OpList.
type ListResponse struct {
	Objects []Object `json:"objects"`
}

// GetRequest asks for one object in detail.
type GetRequest struct {
	Endpoint Endpoint `json:"endpoint"`
	Kind     string   `json:"kind"`
	ID       string   `json:"id"`
}

// GetResponse answers OpGet. Raw is shown as is in a "json" tab. Metrics holds
// instantaneous values of the series the manifest declares (cpu as a fraction
// of the host, memory in bytes…).
type GetResponse struct {
	Object  Object             `json:"object"`
	Raw     any                `json:"raw,omitempty"`
	Metrics map[string]float64 `json:"metrics,omitempty"`
}

// LogsRequest asks for the last Tail lines of an object's log.
type LogsRequest struct {
	Endpoint Endpoint `json:"endpoint"`
	Kind     string   `json:"kind"`
	ID       string   `json:"id"`
	Tail     int      `json:"tail"`
}

// LogLine is one log line. T is a Unix time in milliseconds (0 if unknown),
// S the stream ("stdout", "stderr" or a free label such as a service name).
type LogLine struct {
	T int64  `json:"t,omitempty"`
	S string `json:"s,omitempty"`
	M string `json:"m"`
}

// LogsResponse answers OpLogs.
type LogsResponse struct {
	Lines []LogLine `json:"lines"`
}

// ErrorBody is written on standard output when a provider fails.
type ErrorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}
