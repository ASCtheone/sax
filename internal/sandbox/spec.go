// Package sandbox is sax cm sandbox (roadmap 7.2): a container for an
// agent whose only way out is the engine's egress proxy. Each sandbox
// gets its own internal network carrying the allow-list (the engine
// serves the proxy on its gateway) and the workspace mounted at the same
// absolute path.
package sandbox

import (
	"fmt"
	"net/netip"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

const (
	// LabelName marks a sandbox's container and network with its name.
	LabelName = "sax.sandbox"
	// LabelWorkspace records the workspace on the container.
	LabelWorkspace = "sax.sandbox.workspace"
	// OptEgressAllow is the engine's network option for the allow-list
	// (engine/networks.OptEgressAllow).
	OptEgressAllow = "sax.egress.allow"
	// ProxyPort is where the engine serves the proxy on the gateway
	// (engine/egress.DefaultPort).
	ProxyPort = "3128"
	// networkPrefix names a sandbox's network.
	networkPrefix = "sax-sandbox-"
)

// Options describe one sandbox run.
type Options struct {
	Name      string   // container name; also names the network
	Image     string   // image to run
	Cmd       []string // command; empty: the image's
	Workspace string   // absolute host path, mounted at the same path ("" for none)
	Allow     []string // egress allow-list rules; empty denies everything
	Env       []string // extra KEY=VALUE
	User      string
	TTY       bool
	Detach    bool
	Rm        bool // remove the container and network on exit
	Width     uint
	Height    uint
	// BeforeAttach runs just before attaching (a raw terminal).
	BeforeAttach func() (restore func(), err error)
}

var nameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// ValidName accepts Docker container names short enough to also name
// the network.
func ValidName(name string) error {
	if !nameRE.MatchString(name) || len(name) > 64 {
		return fmt.Errorf("invalid sandbox name %q: use [a-zA-Z0-9][a-zA-Z0-9_.-], at most 64 characters", name)
	}
	return nil
}

// DefaultName is sandbox-<workspace directory name>, cleaned up to a
// valid name.
func DefaultName(workspace string) string {
	base := strings.ToLower(filepath.Base(workspace))
	var b strings.Builder
	for _, c := range base {
		ok := c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.'
		if ok {
			b.WriteRune(c)
		} else {
			b.WriteRune('-')
		}
	}
	s := strings.Trim(b.String(), "-_.")
	if s == "" {
		return "sandbox"
	}
	if len(s) > 48 {
		s = s[:48]
	}
	return "sandbox-" + s
}

// NetworkName is the network of sandbox name.
func NetworkName(name string) string { return networkPrefix + name }

// AllowSpec joins rules (each may itself be comma separated) into the
// network option's value.
func AllowSpec(rules []string) string {
	var out []string
	for _, r := range rules {
		for _, f := range strings.Split(r, ",") {
			if f = strings.TrimSpace(f); f != "" {
				out = append(out, f)
			}
		}
	}
	return strings.Join(out, ",")
}

// networkOptions is the sandbox network: internal, with the allow-list.
func networkOptions(o Options) client.NetworkCreateOptions {
	return client.NetworkCreateOptions{
		Driver:   "bridge",
		Internal: true,
		Options:  map[string]string{OptEgressAllow: AllowSpec(o.Allow)},
		Labels:   map[string]string{LabelName: o.Name},
	}
}

// ProxyEnv points the usual proxy variables at the gateway's proxy.
func ProxyEnv(gateway netip.Addr) []string {
	u := "http://" + gateway.String() + ":" + ProxyPort
	noProxy := "localhost,127.0.0.1,::1"
	return []string{
		"HTTP_PROXY=" + u, "HTTPS_PROXY=" + u, "ALL_PROXY=" + u,
		"http_proxy=" + u, "https_proxy=" + u, "all_proxy=" + u,
		"NO_PROXY=" + noProxy, "no_proxy=" + noProxy,
	}
}

// createOptions is the sandbox container on network netName.
func createOptions(o Options, netName string, gateway netip.Addr) client.ContainerCreateOptions {
	env := append(ProxyEnv(gateway), "SAX_SANDBOX="+o.Name)
	env = append(env, o.Env...)
	labels := map[string]string{LabelName: o.Name}
	cfg := &container.Config{
		Image: o.Image, Cmd: o.Cmd, Env: env, User: o.User, Labels: labels,
		Tty: o.TTY, OpenStdin: !o.Detach, StdinOnce: !o.Detach,
		AttachStdin: !o.Detach, AttachStdout: !o.Detach, AttachStderr: !o.Detach,
	}
	hc := &container.HostConfig{NetworkMode: container.NetworkMode(netName)}
	if o.Workspace != "" {
		cfg.WorkingDir = o.Workspace
		labels[LabelWorkspace] = o.Workspace
		hc.Mounts = []mount.Mount{{Type: mount.TypeBind, Source: o.Workspace, Target: o.Workspace}}
	}
	if o.TTY {
		hc.ConsoleSize = [2]uint{o.Height, o.Width}
	}
	return client.ContainerCreateOptions{
		Name: o.Name, Config: cfg, HostConfig: hc,
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{netName: {}}},
	}
}

// gatewayOf is the first IPv4 gateway of a network.
func gatewayOf(n network.Inspect) (netip.Addr, error) {
	for _, c := range n.IPAM.Config {
		if c.Gateway.IsValid() && c.Gateway.Is4() {
			return c.Gateway, nil
		}
	}
	return netip.Addr{}, fmt.Errorf("network %s has no gateway", n.Name)
}
