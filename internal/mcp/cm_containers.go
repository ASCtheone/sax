package mcp

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// portInfo is one published or exposed port.
type portInfo struct {
	HostIP        string `json:"host_ip,omitempty"`
	HostPort      uint16 `json:"host_port,omitempty"`
	ContainerPort uint16 `json:"container_port"`
	Protocol      string `json:"protocol"`
}

// containerInfo is a container as the list tools report it.
type containerInfo struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	Image   string     `json:"image"`
	State   string     `json:"state"`
	Status  string     `json:"status,omitempty"`
	Created int64      `json:"created,omitempty"`
	Ports   []portInfo `json:"ports,omitempty"`
	Project string     `json:"compose_project,omitempty"`
	Service string     `json:"compose_service,omitempty"`
}

func summaryPorts(ports []container.PortSummary) []portInfo {
	out := make([]portInfo, 0, len(ports))
	for _, p := range ports {
		pi := portInfo{HostPort: p.PublicPort, ContainerPort: p.PrivatePort, Protocol: p.Type}
		if p.IP.IsValid() {
			pi.HostIP = p.IP.String()
		}
		out = append(out, pi)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ContainerPort < out[j].ContainerPort })
	return out
}

func containerName(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return strings.TrimPrefix(names[0], "/")
}

func toContainerInfo(c container.Summary) containerInfo {
	return containerInfo{
		ID: c.ID, Name: containerName(c.Names), Image: c.Image, State: string(c.State), Status: c.Status,
		Created: c.Created, Ports: summaryPorts(c.Ports),
		Project: c.Labels[composeProjectLabel], Service: c.Labels[composeServiceLabel],
	}
}

// listContainers lists containers sorted by name.
func listContainers(ctx context.Context, e cmEngine, o client.ContainerListOptions) ([]containerInfo, error) {
	res, err := e.ContainerList(ctx, o)
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	out := make([]containerInfo, 0, len(res.Items))
	for _, c := range res.Items {
		out = append(out, toContainerInfo(c))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func cmPs(ctx context.Context, a toolArgs) (any, error) {
	return withEngine(a, func(e cmEngine) (any, error) {
		f := client.Filters{}
		for _, l := range a.strs("label") {
			f = f.Add("label", l)
		}
		if n := a.str("name"); n != "" {
			f = f.Add("name", n)
		}
		return listContainers(ctx, e, client.ContainerListOptions{All: a.boolean("all"), Filters: f})
	})
}

// endpointInfo is a container's address on one network.
type endpointInfo struct {
	IP      string   `json:"ip,omitempty"`
	Aliases []string `json:"aliases,omitempty"`
}

type mountInfo struct {
	Type        string `json:"type"`
	Name        string `json:"name,omitempty"`
	Source      string `json:"source,omitempty"`
	Destination string `json:"destination"`
	RW          bool   `json:"rw"`
}

// containerDetail is sax_cm_inspect's answer.
type containerDetail struct {
	ID           string                  `json:"id"`
	Name         string                  `json:"name"`
	Image        string                  `json:"image"`
	Created      string                  `json:"created,omitempty"`
	State        string                  `json:"state"`
	Running      bool                    `json:"running"`
	ExitCode     int                     `json:"exit_code"`
	Error        string                  `json:"error,omitempty"`
	OOMKilled    bool                    `json:"oom_killed,omitempty"`
	StartedAt    string                  `json:"started_at,omitempty"`
	FinishedAt   string                  `json:"finished_at,omitempty"`
	Health       string                  `json:"health,omitempty"`
	RestartCount int                     `json:"restart_count"`
	Command      []string                `json:"command,omitempty"`
	Env          []string                `json:"env,omitempty"`
	TTY          bool                    `json:"tty"`
	Ports        []portInfo              `json:"ports,omitempty"`
	Networks     map[string]endpointInfo `json:"networks,omitempty"`
	Mounts       []mountInfo             `json:"mounts,omitempty"`
	Labels       map[string]string       `json:"labels,omitempty"`
}

func inspectContainer(ctx context.Context, e cmEngine, id string) (containerDetail, error) {
	res, err := e.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return containerDetail{}, fmt.Errorf("inspect %s: %w", id, err)
	}
	c := res.Container
	d := containerDetail{ID: c.ID, Name: strings.TrimPrefix(c.Name, "/"), Image: c.Image, Created: c.Created,
		RestartCount: c.RestartCount}
	if c.Config != nil {
		d.Image = c.Config.Image
		d.Command = append(append([]string{}, c.Config.Entrypoint...), c.Config.Cmd...)
		d.Env, d.TTY, d.Labels = c.Config.Env, c.Config.Tty, c.Config.Labels
	}
	if st := c.State; st != nil {
		d.State, d.Running, d.ExitCode, d.Error = string(st.Status), st.Running, st.ExitCode, st.Error
		d.OOMKilled, d.StartedAt, d.FinishedAt = st.OOMKilled, st.StartedAt, st.FinishedAt
		if st.Health != nil {
			d.Health = string(st.Health.Status)
		}
	}
	if ns := c.NetworkSettings; ns != nil {
		d.Ports = bindingPorts(ns.Ports)
		d.Networks = map[string]endpointInfo{}
		for name, ep := range ns.Networks {
			if ep == nil {
				continue
			}
			ei := endpointInfo{Aliases: ep.Aliases}
			if ep.IPAddress.IsValid() {
				ei.IP = ep.IPAddress.String()
			}
			d.Networks[name] = ei
		}
	}
	for _, m := range c.Mounts {
		d.Mounts = append(d.Mounts, mountInfo{Type: string(m.Type), Name: m.Name, Source: m.Source, Destination: m.Destination, RW: m.RW})
	}
	return d, nil
}

func cmInspect(ctx context.Context, a toolArgs) (any, error) {
	return withEngine(a, func(e cmEngine) (any, error) { return inspectContainer(ctx, e, a.str("container")) })
}

// containerState is what the lifecycle tools answer: the state after.
type containerState struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	State    string `json:"state"`
	ExitCode int    `json:"exit_code"`
}

func stateOf(ctx context.Context, e cmEngine, id string) (containerState, error) {
	d, err := inspectContainer(ctx, e, id)
	if err != nil {
		return containerState{}, err
	}
	return containerState{ID: d.ID, Name: d.Name, State: d.State, ExitCode: d.ExitCode}, nil
}

// stopTimeout is the timeout argument as the engine's stop timeout
// (nil: the engine's default).
func stopTimeout(a toolArgs) *int {
	if n, ok := a["timeout"].(float64); ok && n >= 0 {
		v := int(n)
		return &v
	}
	return nil
}

// cmLifecycle is start, stop or restart of one container.
func cmLifecycle(verb string) func(ctx context.Context, a toolArgs) (any, error) {
	return func(ctx context.Context, a toolArgs) (any, error) {
		return withEngine(a, func(e cmEngine) (any, error) {
			id := a.str("container")
			var err error
			switch verb {
			case "start":
				_, err = e.ContainerStart(ctx, id, client.ContainerStartOptions{})
			case "stop":
				_, err = e.ContainerStop(ctx, id, client.ContainerStopOptions{Timeout: stopTimeout(a)})
			default:
				_, err = e.ContainerRestart(ctx, id, client.ContainerRestartOptions{Timeout: stopTimeout(a)})
			}
			if err != nil {
				return nil, fmt.Errorf("%s %s: %w", verb, id, err)
			}
			return stateOf(ctx, e, id)
		})
	}
}

// removed is the answer of the rm tools.
type removed struct {
	Removed []string `json:"removed"`
}

func cmRm(ctx context.Context, a toolArgs) (any, error) {
	return withEngine(a, func(e cmEngine) (any, error) {
		id := a.str("container")
		o := client.ContainerRemoveOptions{Force: a.boolean("force"), RemoveVolumes: a.boolean("volumes")}
		if _, err := e.ContainerRemove(ctx, id, o); err != nil {
			return nil, fmt.Errorf("remove %s: %w", id, err)
		}
		return removed{Removed: []string{id}}, nil
	})
}

var containerTools = []cmTool{
	{name: "sax_cm_ps", desc: "List containers on a sax machine as JSON: id, name, image, state, status, ports, compose project/service.",
		props: props("all", boolProp("Include stopped containers"), "label", arrayProp("Only containers with these labels (key or key=value)"),
			"name", stringProp("Only containers whose name contains this")),
		run: cmPs},
	{name: "sax_cm_inspect", desc: "Inspect a container as JSON: state, exit code, health, command, ports, networks and IPs, mounts, labels.",
		props: props("container", stringProp("Container name or id")), required: []string{"container"}, run: cmInspect},
	{name: "sax_cm_start", desc: "Start a created or stopped container; returns its state.",
		props: props("container", stringProp("Container name or id")), required: []string{"container"}, run: cmLifecycle("start")},
	{name: "sax_cm_stop", desc: "Stop a running container (SIGTERM, then SIGKILL after timeout); returns its state and exit code.",
		props:    props("container", stringProp("Container name or id"), "timeout", intProp("Seconds before SIGKILL (default: the engine's, 10)")),
		required: []string{"container"}, run: cmLifecycle("stop")},
	{name: "sax_cm_restart", desc: "Restart a container; returns its state.",
		props:    props("container", stringProp("Container name or id"), "timeout", intProp("Seconds before SIGKILL when stopping")),
		required: []string{"container"}, run: cmLifecycle("restart")},
	{name: "sax_cm_rm", desc: "Remove (delete) a container by name or id. A running container needs force.",
		props: props("container", stringProp("Container name or id"), "force", boolProp("Kill it first if running"),
			"volumes", boolProp("Also remove its anonymous volumes")),
		required: []string{"container"}, run: cmRm},
}
