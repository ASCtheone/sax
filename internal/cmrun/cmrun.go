// Package cmrun is docker run on a sax machine's engine: one container
// from an image, no compose file. sax cm run and the sax_cm_run MCP tool
// both build their containers here.
package cmrun

import (
	"context"
	"fmt"
	"net/netip"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

// Spec is a container as docker run's flags describe it.
type Spec struct {
	Image      string
	Name       string
	Cmd        []string // empty: the image's
	Entrypoint []string // nil: the image's; empty: none
	Env        []string // KEY=VALUE
	Publish    []string // -p: [[ip:]host:]container[/proto]
	Volumes    []string // -v: src:dst[:opts]
	Labels     []string // key=value
	Network    string
	User       string
	WorkDir    string
	Restart    string // no, always, unless-stopped, on-failure[:N]
	Runtime    string // the OCI runtime, e.g. saxvm
	Isolation  string // vm: the container in its own VM
	AutoRemove bool   // the engine removes it when it exits
	// Attached runs: stdout and stderr, and with Interactive stdin.
	Attach, Interactive, TTY bool
	Height, Width            uint // the TTY's size
}

// ParsePublish reads docker run -p: [[ip:]host:]container[/proto].
func ParsePublish(spec string) (network.Port, network.PortBinding, error) {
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

// LabelMap reads key=value labels (a bare key gets an empty value).
func LabelMap(kvs []string) map[string]string {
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

// restartPolicy reads --restart: name[:max retries].
func restartPolicy(s string) (container.RestartPolicy, error) {
	name, retries, hasRetries := strings.Cut(s, ":")
	p := container.RestartPolicy{Name: container.RestartPolicyMode(name)}
	switch p.Name {
	case "no", "always", "unless-stopped":
		if hasRetries {
			return p, fmt.Errorf("restart %q: only on-failure takes a retry count", s)
		}
	case "on-failure":
		if hasRetries {
			if _, err := fmt.Sscanf(retries, "%d", &p.MaximumRetryCount); err != nil || p.MaximumRetryCount < 0 {
				return p, fmt.Errorf("restart %q: bad retry count", s)
			}
		}
	default:
		return p, fmt.Errorf("restart %q: want no, always, unless-stopped or on-failure[:N]", s)
	}
	return p, nil
}

// CreateOptions turns s into the API's create request.
func CreateOptions(s Spec) (client.ContainerCreateOptions, error) {
	if s.Image == "" {
		return client.ContainerCreateOptions{}, fmt.Errorf("no image")
	}
	cfg := &container.Config{Image: s.Image, Cmd: s.Cmd, Env: s.Env, User: s.User, WorkingDir: s.WorkDir,
		Labels: LabelMap(s.Labels), ExposedPorts: network.PortSet{}, Entrypoint: s.Entrypoint,
		Tty: s.TTY, OpenStdin: s.Interactive, StdinOnce: s.Interactive,
		AttachStdin: s.Interactive, AttachStdout: s.Attach, AttachStderr: s.Attach}
	hc := &container.HostConfig{Binds: s.Volumes, PortBindings: network.PortMap{}, AutoRemove: s.AutoRemove,
		Runtime: s.Runtime, Isolation: container.Isolation(s.Isolation)}
	if s.TTY {
		hc.ConsoleSize = [2]uint{s.Height, s.Width}
	}
	if s.Network != "" {
		hc.NetworkMode = container.NetworkMode(s.Network)
	}
	if s.Restart != "" {
		p, err := restartPolicy(s.Restart)
		if err != nil {
			return client.ContainerCreateOptions{}, err
		}
		hc.RestartPolicy = p
	}
	if hc.AutoRemove && hc.RestartPolicy.Name != "" && hc.RestartPolicy.Name != "no" {
		return client.ContainerCreateOptions{}, fmt.Errorf("--rm and --restart %s conflict", s.Restart)
	}
	for _, spec := range s.Publish {
		port, b, err := ParsePublish(spec)
		if err != nil {
			return client.ContainerCreateOptions{}, err
		}
		cfg.ExposedPorts[port] = struct{}{}
		if b.HostPort != "" || b.HostIP.IsValid() {
			hc.PortBindings[port] = append(hc.PortBindings[port], b)
		}
	}
	return client.ContainerCreateOptions{Name: s.Name, Config: cfg, HostConfig: hc}, nil
}

// ImageEngine is the Docker API the image helpers use.
type ImageEngine interface {
	ImageInspect(ctx context.Context, id string, o ...client.ImageInspectOption) (client.ImageInspectResult, error)
	ImagePull(ctx context.Context, ref string, o client.ImagePullOptions) (client.ImagePullResponse, error)
}

// AuthFunc is the X-Registry-Auth value for pulling ref ("" anonymous).
type AuthFunc func(ref string) (string, error)

// EnsureImage pulls ref per policy: missing (default), always or never;
// pulled reports whether it pulled.
func EnsureImage(ctx context.Context, e ImageEngine, ref, policy string, auth AuthFunc) (pulled bool, err error) {
	switch policy {
	case "", "missing":
		_, err := e.ImageInspect(ctx, ref)
		if err == nil {
			return false, nil
		}
		if !cerrdefs.IsNotFound(err) {
			return false, fmt.Errorf("inspect image %s: %w", ref, err)
		}
	case "never":
		return false, nil
	case "always":
	default:
		return false, fmt.Errorf("pull %q: want missing, always or never", policy)
	}
	o := client.ImagePullOptions{}
	var authErr error
	if auth != nil {
		o.RegistryAuth, authErr = auth(ref) // unreadable: try anonymously, as public images need none
	}
	if err := Pull(ctx, e, ref, o); err != nil {
		if authErr != nil {
			return true, fmt.Errorf("%w (the saved registry login could not be read: %v)", err, authErr)
		}
		return true, err
	}
	return true, nil
}

// Pull pulls ref to the end; errors inside the progress stream fail it.
func Pull(ctx context.Context, e ImageEngine, ref string, o client.ImagePullOptions) error {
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
