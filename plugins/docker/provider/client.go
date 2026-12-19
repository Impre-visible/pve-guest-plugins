// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Impre-visible/pve-guest-plugins/pkg/provider"
)

// endpointConfig is the plugin-specific part of an endpoint.
type endpointConfig struct {
	// Socket is the Docker Engine API socket, "unix:///var/run/docker.sock"
	// by default. Only unix:// sockets are supported in this milestone.
	Socket string `json:"socket"`
}

const defaultSocket = "unix:///var/run/docker.sock"

// client talks to the Docker Engine API over a Unix socket, without the Docker
// SDK: the few calls we need are plain HTTP and JSON. Paths are unversioned,
// so the daemon answers with its own current API version.
type client struct {
	http *http.Client
}

func newClient(ep provider.Endpoint) (*client, error) {
	var cfg endpointConfig
	if len(ep.Config) > 0 {
		if err := json.Unmarshal(ep.Config, &cfg); err != nil {
			return nil, fmt.Errorf("invalid endpoint config: %w", err)
		}
	}
	if cfg.Socket == "" {
		cfg.Socket = defaultSocket
	}
	path, ok := strings.CutPrefix(cfg.Socket, "unix://")
	if !ok || !strings.HasPrefix(path, "/") {
		return nil, provider.Unsupported("socket %q: only unix:///absolute/path is supported", cfg.Socket)
	}

	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		},
		MaxIdleConns:    4,
		IdleConnTimeout: 30 * time.Second,
	}
	return &client{http: &http.Client{Transport: tr}}, nil
}

// apiError is the body Docker returns on errors.
type apiError struct {
	Message string `json:"message"`
}

// do runs a GET request and returns the response body on success. The caller
// must close it.
func (c *client) do(ctx context.Context, path string, query url.Values) (io.ReadCloser, error) {
	u := "http://docker" + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		var opErr *net.OpError
		if errors.As(err, &opErr) {
			return nil, provider.Unreachable("docker socket: %v", opErr.Err)
		}
		return nil, provider.Unreachable("docker: %v", err)
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		var ae apiError
		_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&ae)
		msg := ae.Message
		if msg == "" {
			msg = resp.Status
		}
		if resp.StatusCode == http.StatusNotFound {
			return nil, provider.NotFound("%s", msg)
		}
		return nil, fmt.Errorf("docker %s: %s", path, msg)
	}
	return resp.Body, nil
}

func (c *client) getJSON(ctx context.Context, path string, query url.Values, v any) error {
	body, err := c.do(ctx, path, query)
	if err != nil {
		return err
	}
	defer body.Close()
	if err := json.NewDecoder(io.LimitReader(body, 64<<20)).Decode(v); err != nil {
		return fmt.Errorf("docker %s: decoding response: %w", path, err)
	}
	return nil
}

// containerSummary is one entry of GET /containers/json.
type containerSummary struct {
	ID      string            `json:"Id"`
	Names   []string          `json:"Names"`
	Image   string            `json:"Image"`
	State   string            `json:"State"`
	Status  string            `json:"Status"`
	Created int64             `json:"Created"`
	Labels  map[string]string `json:"Labels"`
	Ports   []port            `json:"Ports"`
}

type port struct {
	IP          string `json:"IP"`
	PrivatePort int    `json:"PrivatePort"`
	PublicPort  int    `json:"PublicPort"`
	Type        string `json:"Type"`
}

func (c *client) listContainers(ctx context.Context, filters map[string][]string) ([]containerSummary, error) {
	q := url.Values{"all": {"1"}}
	if len(filters) > 0 {
		f, err := json.Marshal(filters)
		if err != nil {
			return nil, err
		}
		q.Set("filters", string(f))
	}
	var out []containerSummary
	err := c.getJSON(ctx, "/containers/json", q, &out)
	return out, err
}

// containerInspect is the part of GET /containers/{id}/json we use. The full
// document is kept as raw JSON for the "Inspect" tab.
type containerInspect struct {
	ID      string `json:"Id"`
	Name    string `json:"Name"`
	Created string `json:"Created"`
	State   struct {
		Status    string `json:"Status"`
		StartedAt string `json:"StartedAt"`
		Health    *struct {
			Status string `json:"Status"`
		} `json:"Health"`
	} `json:"State"`
	Config struct {
		Image  string            `json:"Image"`
		Tty    bool              `json:"Tty"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	HostConfig struct {
		RestartPolicy struct {
			Name string `json:"Name"`
		} `json:"RestartPolicy"`
	} `json:"HostConfig"`
	NetworkSettings struct {
		Ports map[string][]struct {
			HostIP   string `json:"HostIp"`
			HostPort string `json:"HostPort"`
		} `json:"Ports"`
	} `json:"NetworkSettings"`
}

func (c *client) inspectContainer(ctx context.Context, id string) (*containerInspect, json.RawMessage, error) {
	var raw json.RawMessage
	if err := c.getJSON(ctx, "/containers/"+url.PathEscape(id)+"/json", nil, &raw); err != nil {
		return nil, nil, err
	}
	var ci containerInspect
	if err := json.Unmarshal(raw, &ci); err != nil {
		return nil, nil, fmt.Errorf("decoding inspect: %w", err)
	}
	return &ci, raw, nil
}

// stats is the part of GET /containers/{id}/stats?stream=false we use.
type stats struct {
	CPUStats    cpuStats `json:"cpu_stats"`
	PreCPUStats cpuStats `json:"precpu_stats"`
	MemoryStats struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
}

type cpuStats struct {
	CPUUsage struct {
		TotalUsage uint64 `json:"total_usage"`
	} `json:"cpu_usage"`
	SystemUsage uint64 `json:"system_cpu_usage"`
	OnlineCPUs  uint32 `json:"online_cpus"`
}

func (c *client) containerStats(ctx context.Context, id string) (*stats, error) {
	var s stats
	err := c.getJSON(ctx, "/containers/"+url.PathEscape(id)+"/stats", url.Values{"stream": {"false"}}, &s)
	return &s, err
}

// metrics turns raw stats into the series the manifest declares. cpu is a
// fraction of the whole host, like the node CPU graph of Proxmox VE.
func (s *stats) metrics() map[string]float64 {
	m := map[string]float64{}
	cpuDelta := float64(s.CPUStats.CPUUsage.TotalUsage) - float64(s.PreCPUStats.CPUUsage.TotalUsage)
	sysDelta := float64(s.CPUStats.SystemUsage) - float64(s.PreCPUStats.SystemUsage)
	if cpuDelta >= 0 && sysDelta > 0 {
		m["cpu"] = cpuDelta / sysDelta
	}
	if s.CPUStats.OnlineCPUs > 0 {
		m["cpus"] = float64(s.CPUStats.OnlineCPUs)
	}
	if s.MemoryStats.Usage > 0 {
		used := s.MemoryStats.Usage
		// Same correction as the docker CLI: page cache is not "used".
		// cgroup v2 reports inactive_file, cgroup v1 total_inactive_file.
		inactive, ok := s.MemoryStats.Stats["inactive_file"]
		if !ok {
			inactive = s.MemoryStats.Stats["total_inactive_file"]
		}
		if inactive < used {
			used -= inactive
		}
		m["mem"] = float64(used)
	}
	if s.MemoryStats.Limit > 0 {
		m["maxmem"] = float64(s.MemoryStats.Limit)
	}
	return m
}
