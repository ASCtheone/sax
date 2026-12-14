package containers

import (
	"net"
	"strings"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/networks"
)

// proxyVars are the variables a container's tools take their proxy from.
var proxyVars = []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"}

// sandboxEnv adds the proxy variables to env when the container's network
// (hc.NetworkMode) is a sandbox network, so a plain docker run --network
// finds the only way out. A container that sets a proxy itself keeps its
// own; one that sets only NO_PROXY keeps that and gets the proxies.
// NO_PROXY covers the network's own subnet, so containers on it reach
// each other directly.
func (m *Manager) sandboxEnv(env []string, hc container.HostConfig) []string {
	n, err := m.nets.Get(string(hc.NetworkMode))
	if err != nil {
		return env
	}
	if _, ok := n.Options[networks.OptEgressAllow]; !ok || !n.Gateway.IsValid() {
		return env
	}
	ownNoProxy := false
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		for _, v := range proxyVars {
			if strings.EqualFold(k, v) {
				return env
			}
		}
		ownNoProxy = ownNoProxy || strings.EqualFold(k, "NO_PROXY")
	}
	port := n.Options[networks.OptEgressPort]
	if port == "" {
		return env
	}
	u := "http://" + net.JoinHostPort(n.Gateway.String(), port)
	out := append(append([]string(nil), env...),
		"HTTP_PROXY="+u, "HTTPS_PROXY="+u, "ALL_PROXY="+u,
		"http_proxy="+u, "https_proxy="+u, "all_proxy="+u)
	if ownNoProxy {
		return out
	}
	noProxy := "localhost,127.0.0.1,::1"
	if n.Subnet.IsValid() {
		noProxy += "," + n.Subnet.String()
	}
	return append(out, "NO_PROXY="+noProxy, "no_proxy="+noProxy)
}
