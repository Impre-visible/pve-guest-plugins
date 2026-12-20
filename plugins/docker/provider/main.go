// SPDX-License-Identifier: AGPL-3.0-or-later

// Command provider is the Docker plugin of pve-guest-plugins. It lists the
// containers and Compose stacks of the Docker Engine running on the node, in
// read-only mode (milestone J2).
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Impre-visible/pve-guest-plugins/pkg/provider"
)

const (
	kindContainer = "container"
	kindStack     = "stack"

	labelProject     = "com.docker.compose.project"
	labelService     = "com.docker.compose.service"
	labelWorkingDir  = "com.docker.compose.project.working_dir"
	labelConfigFiles = "com.docker.compose.project.config_files"

	// maxStackLogContainers bounds the work for a stack's merged log.
	maxStackLogContainers = 20
)

func main() {
	provider.Main(map[string]provider.Handler{
		provider.OpDescribe: describe,
		provider.OpList:     list,
		provider.OpGet:      get,
		provider.OpLogs:     logs,
	})
}

func describe(context.Context, json.RawMessage) (any, error) {
	return provider.DescribeResponse{
		InterfaceVersions: []string{provider.InterfaceVersion},
		Kinds:             []string{kindContainer, kindStack},
	}, nil
}

func list(ctx context.Context, raw json.RawMessage) (any, error) {
	var req provider.ListRequest
	if err := provider.Decode(raw, &req); err != nil {
		return nil, err
	}
	c, err := newClient(req.Endpoint)
	if err != nil {
		return nil, err
	}
	containers, err := c.listContainers(ctx, nil)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, k := range req.Kinds {
		want[k] = true
	}
	if len(want) == 0 {
		want[kindContainer], want[kindStack] = true, true
	}

	resp := provider.ListResponse{Objects: []provider.Object{}}
	if want[kindStack] {
		resp.Objects = append(resp.Objects, stacksFrom(containers)...)
	}
	if want[kindContainer] {
		for _, ct := range containers {
			resp.Objects = append(resp.Objects, containerObject(ct))
		}
	}
	return resp, nil
}

func containerName(names []string, id string) string {
	if len(names) > 0 {
		return strings.TrimPrefix(names[0], "/")
	}
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func containerObject(ct containerSummary) provider.Object {
	obj := provider.Object{
		Kind:   kindContainer,
		ID:     ct.ID,
		Name:   containerName(ct.Names, ct.ID),
		Status: ct.State,
		Fields: map[string]any{
			"image":   ct.Image,
			"state":   ct.Status,
			"created": ct.Created,
		},
	}
	if p := formatPorts(ct.Ports); p != "" {
		obj.Fields["ports"] = p
	}
	if project := ct.Labels[labelProject]; project != "" {
		obj.Fields["stack"] = project
		obj.Fields["service"] = ct.Labels[labelService]
		obj.Parent = kindStack + "/" + project
	}
	return obj
}

func formatPorts(ports []port) string {
	seen := map[string]bool{}
	var out []string
	for _, p := range ports {
		var s string
		if p.PublicPort > 0 {
			ip := p.IP
			if ip == "" {
				ip = "0.0.0.0"
			}
			if strings.Contains(ip, ":") {
				ip = "[" + ip + "]"
			}
			s = fmt.Sprintf("%s:%d->%d/%s", ip, p.PublicPort, p.PrivatePort, p.Type)
		} else {
			s = fmt.Sprintf("%d/%s", p.PrivatePort, p.Type)
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// stacksFrom groups containers by Compose project label.
func stacksFrom(containers []containerSummary) []provider.Object {
	type agg struct {
		total, running int
		workingDir     string
		configFiles    string
	}
	byProject := map[string]*agg{}
	for _, ct := range containers {
		project := ct.Labels[labelProject]
		if project == "" {
			continue
		}
		a := byProject[project]
		if a == nil {
			a = &agg{}
			byProject[project] = a
		}
		a.total++
		if ct.State == "running" {
			a.running++
		}
		if a.workingDir == "" {
			a.workingDir = ct.Labels[labelWorkingDir]
		}
		if a.configFiles == "" {
			a.configFiles = ct.Labels[labelConfigFiles]
		}
	}
	names := make([]string, 0, len(byProject))
	for name := range byProject {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]provider.Object, 0, len(names))
	for _, name := range names {
		a := byProject[name]
		status := "stopped"
		switch {
		case a.running == a.total:
			status = "running"
		case a.running > 0:
			status = "partial"
		}
		obj := provider.Object{
			Kind:   kindStack,
			ID:     name,
			Name:   name,
			Status: status,
			Fields: map[string]any{
				"containers": fmt.Sprintf("%d/%d", a.running, a.total),
			},
		}
		if a.workingDir != "" {
			obj.Fields["workingDir"] = a.workingDir
		}
		if a.configFiles != "" {
			obj.Fields["configFiles"] = a.configFiles
		}
		out = append(out, obj)
	}
	return out
}

func get(ctx context.Context, raw json.RawMessage) (any, error) {
	var req provider.GetRequest
	if err := provider.Decode(raw, &req); err != nil {
		return nil, err
	}
	c, err := newClient(req.Endpoint)
	if err != nil {
		return nil, err
	}
	switch req.Kind {
	case kindContainer:
		return getContainer(ctx, c, req.ID)
	case kindStack:
		return getStack(ctx, c, req.ID)
	default:
		return nil, provider.Unsupported("unknown kind %q", req.Kind)
	}
}

func getContainer(ctx context.Context, c *client, id string) (any, error) {
	ci, rawInspect, err := c.inspectContainer(ctx, id)
	if err != nil {
		return nil, err
	}
	obj := provider.Object{
		Kind:   kindContainer,
		ID:     ci.ID,
		Name:   strings.TrimPrefix(ci.Name, "/"),
		Status: ci.State.Status,
		Fields: map[string]any{
			"image":   ci.Config.Image,
			"restart": ci.HostConfig.RestartPolicy.Name,
		},
	}
	if t, err := time.Parse(time.RFC3339Nano, ci.Created); err == nil {
		obj.Fields["created"] = t.Unix()
	}
	if ci.State.Health != nil {
		obj.Fields["health"] = ci.State.Health.Status
	}
	if p := inspectPorts(ci); p != "" {
		obj.Fields["ports"] = p
	}
	if project := ci.Config.Labels[labelProject]; project != "" {
		obj.Fields["stack"] = project
		obj.Fields["service"] = ci.Config.Labels[labelService]
		obj.Parent = kindStack + "/" + project
	}
	if ci.State.Status == "running" {
		if t, err := time.Parse(time.RFC3339Nano, ci.State.StartedAt); err == nil {
			obj.Uptime = int64(time.Since(t).Seconds())
		}
	}

	resp := provider.GetResponse{Object: obj, Raw: redactInspect(rawInspect)}
	if ci.State.Status == "running" {
		// Docker waits for a second sample so that precpu_stats is filled.
		sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if st, err := c.containerStats(sctx, ci.ID); err == nil {
			resp.Metrics = st.metrics()
		}
	}
	return resp, nil
}

// redactInspect hides the values of environment variables, which often hold
// passwords and tokens, before the inspect document reaches the browser. The
// variable names stay visible.
func redactInspect(raw json.RawMessage) any {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	if cfg, ok := doc["Config"].(map[string]any); ok {
		if env, ok := cfg["Env"].([]any); ok {
			for i, v := range env {
				if s, ok := v.(string); ok {
					name, _, _ := strings.Cut(s, "=")
					env[i] = name + "=<redacted>"
				}
			}
		}
	}
	return doc
}

func inspectPorts(ci *containerInspect) string {
	var ports []port
	for spec, bindings := range ci.NetworkSettings.Ports {
		num, proto, _ := strings.Cut(spec, "/")
		private, _ := strconv.Atoi(num)
		if len(bindings) == 0 {
			ports = append(ports, port{PrivatePort: private, Type: proto})
			continue
		}
		for _, b := range bindings {
			public, _ := strconv.Atoi(b.HostPort)
			ports = append(ports, port{IP: b.HostIP, PrivatePort: private, PublicPort: public, Type: proto})
		}
	}
	return formatPorts(ports)
}

func projectFilter(name string) map[string][]string {
	return map[string][]string{"label": {labelProject + "=" + name}}
}

func getStack(ctx context.Context, c *client, name string) (any, error) {
	containers, err := c.listContainers(ctx, projectFilter(name))
	if err != nil {
		return nil, err
	}
	stacks := stacksFrom(containers)
	if len(stacks) == 0 {
		return nil, provider.NotFound("no Compose stack named %q", name)
	}
	services := make([]map[string]any, 0, len(containers))
	for _, ct := range containers {
		services = append(services, map[string]any{
			"service":   ct.Labels[labelService],
			"container": containerName(ct.Names, ct.ID),
			"image":     ct.Image,
			"state":     ct.State,
			"status":    ct.Status,
		})
	}
	return provider.GetResponse{Object: stacks[0], Raw: map[string]any{"containers": services}}, nil
}

func logs(ctx context.Context, raw json.RawMessage) (any, error) {
	var req provider.LogsRequest
	if err := provider.Decode(raw, &req); err != nil {
		return nil, err
	}
	c, err := newClient(req.Endpoint)
	if err != nil {
		return nil, err
	}
	tail := clampTail(req.Tail)

	switch req.Kind {
	case kindContainer:
		ci, _, err := c.inspectContainer(ctx, req.ID)
		if err != nil {
			return nil, err
		}
		lines, err := c.containerLogs(ctx, ci.ID, ci.Config.Tty, tail, "")
		if err != nil {
			return nil, err
		}
		return provider.LogsResponse{Lines: nonNil(lines)}, nil

	case kindStack:
		containers, err := c.listContainers(ctx, projectFilter(req.ID))
		if err != nil {
			return nil, err
		}
		if len(containers) == 0 {
			return nil, provider.NotFound("no Compose stack named %q", req.ID)
		}
		if len(containers) > maxStackLogContainers {
			containers = containers[:maxStackLogContainers]
		}
		var all []provider.LogLine
		for _, ct := range containers {
			ci, _, err := c.inspectContainer(ctx, ct.ID)
			if err != nil {
				continue
			}
			label := ct.Labels[labelService]
			if label == "" {
				label = containerName(ct.Names, ct.ID)
			}
			lines, err := c.containerLogs(ctx, ci.ID, ci.Config.Tty, tail, label)
			if err != nil {
				continue
			}
			all = append(all, lines...)
		}
		sort.SliceStable(all, func(i, j int) bool { return all[i].T < all[j].T })
		return provider.LogsResponse{Lines: nonNil(lastN(all, tail))}, nil

	default:
		return nil, provider.Unsupported("unknown kind %q", req.Kind)
	}
}

func nonNil(lines []provider.LogLine) []provider.LogLine {
	if lines == nil {
		return []provider.LogLine{}
	}
	return lines
}
