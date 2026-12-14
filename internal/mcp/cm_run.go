package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

func bindingPorts(pm network.PortMap) []portInfo {
	var out []portInfo
	for port, bs := range pm {
		if len(bs) == 0 {
			out = append(out, portInfo{ContainerPort: port.Num(), Protocol: string(port.Proto())})
		}
		for _, b := range bs {
			pi := portInfo{ContainerPort: port.Num(), Protocol: string(port.Proto())}
			if b.HostIP.IsValid() {
				pi.HostIP = b.HostIP.String()
			}
			if hp, err := strconv.Atoi(b.HostPort); err == nil {
				pi.HostPort = uint16(hp)
			}
			out = append(out, pi)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ContainerPort < out[j].ContainerPort })
	return out
}

// parsePublish reads docker run -p: [[ip:]host:]container[/proto].
func parsePublish(spec string) (network.Port, network.PortBinding, error) {
	rest, proto, _ := strings.Cut(spec, "/")
	if proto == "" {
		proto = "tcp"
	}
	var b network.PortBinding
	parts := strings.Split(rest, ":")
	if len(parts) > 3 {
		return network.Port{}, b, fmt.Errorf("port %q: want [[ip:]host:]container[/proto]", spec)
	}
	if len(parts) == 3 {
		ip, err := netip.ParseAddr(parts[0])
		if err != nil {
			return network.Port{}, b, fmt.Errorf("port %q: host ip: %w", spec, err)
		}
		b.HostIP, parts = ip, parts[1:]
	}
	if len(parts) == 2 {
		b.HostPort, parts = parts[0], parts[1:]
	}
	port, err := network.ParsePort(parts[0] + "/" + proto)
	if err != nil {
		return network.Port{}, b, fmt.Errorf("port %q: %w", spec, err)
	}
	return port, b, nil
}

// labelMap reads key=value labels (a bare key gets an empty value).
func labelMap(kvs []string) map[string]string {
	if len(kvs) == 0 {
		return nil
	}
	out := make(map[string]string, len(kvs))
	for _, kv := range kvs {
		k, v, _ := strings.Cut(kv, "=")
		out[k] = v
	}
	return out
}

// createSpec turns sax_cm_run / sax_cm_create arguments into the API's.
func createSpec(a toolArgs) (client.ContainerCreateOptions, error) {
	cfg := &container.Config{Image: a.str("image"), Cmd: a.strs("cmd"), Env: a.strs("env"), User: a.str("user"),
		WorkingDir: a.str("workdir"), Labels: labelMap(a.strs("label")), ExposedPorts: network.PortSet{}}
	if ep := a.strs("entrypoint"); len(ep) > 0 {
		cfg.Entrypoint = ep
	}
	hc := &container.HostConfig{Binds: a.strs("volume"), PortBindings: network.PortMap{}, AutoRemove: a.boolean("rm") && a.boolOr("detach", true)}
	if n := a.str("network"); n != "" {
		hc.NetworkMode = container.NetworkMode(n)
	}
	if r := a.str("restart"); r != "" {
		hc.RestartPolicy = container.RestartPolicy{Name: container.RestartPolicyMode(r)}
	}
	for _, spec := range a.strs("publish") {
		port, b, err := parsePublish(spec)
		if err != nil {
			return client.ContainerCreateOptions{}, err
		}
		cfg.ExposedPorts[port] = struct{}{}
		if b.HostPort != "" || b.HostIP.IsValid() {
			hc.PortBindings[port] = append(hc.PortBindings[port], b)
		}
	}
	return client.ContainerCreateOptions{Name: a.str("name"), Config: cfg, HostConfig: hc}, nil
}

// ensureImage pulls ref per policy: missing (default), always or never.
func ensureImage(ctx context.Context, e cmEngine, ref, policy string) error {
	switch policy {
	case "", "missing":
		_, err := e.ImageInspect(ctx, ref)
		if err == nil {
			return nil
		}
		if !cerrdefs.IsNotFound(err) {
			return fmt.Errorf("inspect image %s: %w", ref, err)
		}
	case "never":
		return nil
	case "always":
	default:
		return fmt.Errorf("pull %q: want missing, always or never", policy)
	}
	return pullImage(ctx, e, ref, client.ImagePullOptions{})
}

// pullImage pulls ref to the end; errors inside the progress stream fail it.
func pullImage(ctx context.Context, e cmEngine, ref string, o client.ImagePullOptions) error {
	resp, err := e.ImagePull(ctx, ref, o)
	if err != nil {
		return fmt.Errorf("pull %s: %w", ref, err)
	}
	defer resp.Close()
	for jm, err := range resp.JSONMessages(ctx) {
		if err != nil {
			return fmt.Errorf("pull %s: %w", ref, err)
		}
		if jm.Error != nil {
			return fmt.Errorf("pull %s: %s", ref, jm.Error.Message)
		}
	}
	return nil
}

// runResult is sax_cm_run's answer.
type runResult struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	State     string   `json:"state"`
	ExitCode  *int     `json:"exit_code,omitempty"`
	Logs      string   `json:"logs,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
	Removed   bool     `json:"removed,omitempty"`
	Warnings  []string `json:"warnings,omitempty"`
}

// cmCreate creates (and with start, starts) a container.
func cmCreate(start bool) func(ctx context.Context, a toolArgs) (any, error) {
	return func(ctx context.Context, a toolArgs) (any, error) {
		return withEngine(a, func(e cmEngine) (any, error) {
			spec, err := createSpec(a)
			if err != nil {
				return nil, err
			}
			if err := ensureImage(ctx, e, spec.Config.Image, a.str("pull")); err != nil {
				return nil, err
			}
			created, err := e.ContainerCreate(ctx, spec)
			if err != nil {
				return nil, fmt.Errorf("create: %w", err)
			}
			if !start {
				st, err := stateOf(ctx, e, created.ID)
				return runResult{ID: st.ID, Name: st.Name, State: st.State, Warnings: created.Warnings}, err
			}
			if _, err := e.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
				return nil, fmt.Errorf("start %s: %w", created.ID, err)
			}
			if a.boolOr("detach", true) {
				st, err := stateOf(ctx, e, created.ID)
				return runResult{ID: st.ID, Name: st.Name, State: st.State, Warnings: created.Warnings}, err
			}
			return waitRun(ctx, e, created.ID, a)
		})
	}
}

// waitRun waits (bounded) for an attached run to exit, then returns its
// exit code and the tail of its output; with rm it removes it.
func waitRun(ctx context.Context, e cmEngine, id string, a toolArgs) (any, error) {
	wctx, cancel := context.WithTimeout(ctx, a.waitSeconds())
	defer cancel()
	w := e.ContainerWait(wctx, id, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	var code int
	select {
	case res := <-w.Result:
		code = int(res.StatusCode)
	case err := <-w.Error:
		return nil, fmt.Errorf("wait %s (still running; see sax_cm_logs, sax_cm_stop): %w", id, err)
	}
	logs, err := containerLogs(ctx, e, id, a.lines(), false)
	if err != nil {
		return nil, err
	}
	st, err := stateOf(ctx, e, id)
	if err != nil {
		return nil, err
	}
	res := runResult{ID: st.ID, Name: st.Name, State: st.State, ExitCode: &code, Logs: logs.Logs, Truncated: logs.Truncated}
	if a.boolean("rm") {
		if _, err := e.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true}); err != nil {
			return nil, fmt.Errorf("remove %s: %w", id, err)
		}
		res.Removed = true
	}
	return res, nil
}

// logsResult is the logs tools' answer.
type logsResult struct {
	Container string `json:"container,omitempty"`
	Project   string `json:"project,omitempty"`
	Lines     int    `json:"lines"`
	Logs      string `json:"logs"`
	Truncated bool   `json:"truncated"`
}

// containerLogs is the last lines of a container's output (stdout and
// stderr interleaved), at most maxOutputBytes of it.
func containerLogs(ctx context.Context, e cmEngine, id string, lines int, timestamps bool) (logsResult, error) {
	insp, err := e.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return logsResult{}, fmt.Errorf("inspect %s: %w", id, err)
	}
	rc, err := e.ContainerLogs(ctx, id, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true,
		Timestamps: timestamps, Tail: strconv.Itoa(lines)})
	if err != nil {
		return logsResult{}, fmt.Errorf("logs %s: %w", id, err)
	}
	defer rc.Close()
	buf := newBoundedBuffer()
	if insp.Container.Config != nil && insp.Container.Config.Tty {
		_, err = io.Copy(buf, rc)
	} else {
		_, err = stdcopy.StdCopy(buf, buf, rc)
	}
	if err != nil {
		return logsResult{}, fmt.Errorf("read logs %s: %w", id, err)
	}
	return logsResult{Container: id, Lines: lines, Logs: buf.String(), Truncated: buf.Truncated()}, nil
}

func cmLogs(ctx context.Context, a toolArgs) (any, error) {
	return withEngine(a, func(e cmEngine) (any, error) {
		return containerLogs(ctx, e, a.str("container"), a.lines(), a.boolean("timestamps"))
	})
}

// execResult is the exec tools' answer.
type execResult struct {
	ExitCode  int    `json:"exit_code"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Truncated bool   `json:"truncated"`
}

// execOptions are an exec's settings from the call's arguments.
func execOptions(a toolArgs) client.ExecCreateOptions {
	return client.ExecCreateOptions{Cmd: a.strs("cmd"), Env: a.strs("env"), User: a.str("user"), WorkingDir: a.str("workdir"),
		AttachStdout: true, AttachStderr: true}
}

// execCapture runs a command in a running container (no stdin, no TTY)
// within timeout and returns its exit code and bounded output.
func execCapture(ctx context.Context, e cmEngine, id string, o client.ExecCreateOptions, a toolArgs) (execResult, error) {
	ctx, cancel := context.WithTimeout(ctx, a.waitSeconds())
	defer cancel()
	created, err := e.ExecCreate(ctx, id, o)
	if err != nil {
		return execResult{}, fmt.Errorf("exec in %s: %w", id, err)
	}
	att, err := e.ExecAttach(ctx, created.ID, client.ExecAttachOptions{})
	if err != nil {
		return execResult{}, fmt.Errorf("attach exec: %w", err)
	}
	defer att.Close()
	stop := context.AfterFunc(ctx, att.Close) // unblock the read on timeout
	defer stop()
	stdout, stderr := newBoundedBuffer(), newBoundedBuffer()
	_, err = stdcopy.StdCopy(stdout, stderr, att.Reader)
	if ctx.Err() != nil {
		return execResult{}, fmt.Errorf("exec in %s: timed out after %v (the command may still run)", id, a.waitSeconds())
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return execResult{}, fmt.Errorf("exec output: %w", err)
	}
	res, err := e.ExecInspect(ctx, created.ID, client.ExecInspectOptions{})
	if err != nil {
		return execResult{}, fmt.Errorf("exec status: %w", err)
	}
	return execResult{ExitCode: res.ExitCode, Stdout: stdout.String(), Stderr: stderr.String(),
		Truncated: stdout.Truncated() || stderr.Truncated()}, nil
}

func cmExec(ctx context.Context, a toolArgs) (any, error) {
	return withEngine(a, func(e cmEngine) (any, error) {
		return execCapture(ctx, e, a.str("container"), execOptions(a), a)
	})
}

// runProps are sax_cm_run's and sax_cm_create's arguments.
func runProps(run bool) map[string]interface{} {
	p := props(
		"image", stringProp("Image to run, e.g. nginx:alpine"),
		"name", stringProp("Container name"),
		"cmd", arrayProp("Command and arguments (default: the image's)"),
		"entrypoint", arrayProp("Entrypoint override"),
		"env", arrayProp("KEY=VALUE entries"),
		"publish", arrayProp("Ports as docker run -p: [[ip:]host:]container[/proto], e.g. 8080:80"),
		"volume", arrayProp("Binds or volumes as docker run -v: src:dst[:ro]"),
		"network", stringProp("Network to join"),
		"label", arrayProp("key=value labels"),
		"user", stringProp("User[:group]"),
		"workdir", stringProp("Working directory"),
		"restart", stringProp("Restart policy: no, always, unless-stopped, on-failure"),
		"pull", stringProp("missing (default), always or never"),
	)
	if run {
		p["detach"] = boolProp("Return once started (default true); false waits for exit and returns exit code and logs")
		p["rm"] = boolProp("Remove the container when it exits")
		p["timeout"] = intProp(fmt.Sprintf("With detach false: seconds to wait for exit (default %d, max %d)", defaultRunWait, maxRunWait))
		p["lines"] = intProp(fmt.Sprintf("With detach false: log lines to return (default %d)", defaultLogLines))
	}
	return p
}

var runTools = []cmTool{
	{name: "sax_cm_run", desc: "Run a container (docker run): pulls the image if missing, creates and starts it. Detached by default; " +
		"with detach false it waits (bounded) and returns the exit code and the last log lines.",
		props: runProps(true), required: []string{"image"}, timeout: longCMTimeout + maxRunWait*time.Second, run: cmCreate(true)},
	{name: "sax_cm_create", desc: "Create a container without starting it (docker create); start it with sax_cm_start.",
		props: runProps(false), required: []string{"image"}, timeout: longCMTimeout, run: cmCreate(false)},
	{name: "sax_cm_logs", desc: fmt.Sprintf("The last lines of a container's output (default %d, max %d; at most %d KiB). Not a stream.",
		defaultLogLines, maxLogLines, maxOutputBytes>>10),
		props: props("container", stringProp("Container name or id"), "lines", intProp("Lines from the end"),
			"timestamps", boolProp("Prefix each line with its timestamp")),
		required: []string{"container"}, run: cmLogs},
	{name: "sax_cm_exec", desc: "Run a command in a running container (no TTY, no stdin) and return exit_code, stdout and stderr (bounded).",
		props: props("container", stringProp("Container name or id"), "cmd", arrayProp("Command and arguments, e.g. [\"ls\", \"-l\"]"),
			"env", arrayProp("KEY=VALUE entries"), "user", stringProp("User[:group]"), "workdir", stringProp("Working directory"),
			"timeout", intProp(fmt.Sprintf("Seconds (default %d, max %d)", defaultRunWait, maxRunWait))),
		required: []string{"container", "cmd"}, timeout: (maxRunWait + 60) * time.Second, run: cmExec},
}
