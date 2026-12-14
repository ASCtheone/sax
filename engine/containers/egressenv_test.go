package containers

import (
	"context"
	"net/netip"
	"slices"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
)

// A container on a sandbox network finds its proxy in the usual variables,
// so plain docker run --network works; its own settings win.
func TestSandboxNetworkProxyEnv(t *testing.T) {
	m, s := newTestManager(t, newFakeRuntime())
	ctx := context.Background()
	if _, err := m.NetworkCreate(ctx, network.CreateRequest{Name: "sbx", Internal: true,
		IPAM:    &network.IPAM{Config: []network.IPAMConfig{{Subnet: netip.MustParsePrefix("10.77.0.0/24")}}},
		Options: map[string]string{"sax.egress.allow": "example.com"}}); err != nil {
		t.Fatal(err)
	}
	env := func(cfg container.Config, mode string) []string {
		t.Helper()
		resp, err := m.CreateContainer(ctx, netReq(cfg, container.HostConfig{NetworkMode: container.NetworkMode(mode)}, nil))
		if err != nil {
			t.Fatal(err)
		}
		r, _ := s.Get(resp.ID)
		return r.Config.Env
	}
	got := env(container.Config{Env: []string{"A=1"}}, "sbx")
	for _, want := range []string{"A=1", "HTTPS_PROXY=http://10.77.0.1:3128", "https_proxy=http://10.77.0.1:3128",
		"HTTP_PROXY=http://10.77.0.1:3128", "NO_PROXY=localhost,127.0.0.1,::1,10.77.0.0/24"} {
		if !slices.Contains(got, want) {
			t.Errorf("sandbox env lacks %s: %v", want, got)
		}
	}
	got = env(container.Config{Env: []string{"https_proxy=http://mine:1"}}, "sbx")
	for _, kv := range got {
		if kv == "HTTPS_PROXY=http://10.77.0.1:3128" {
			t.Errorf("the container's own proxy setting was overridden: %v", got)
		}
	}
	got = env(container.Config{Env: []string{"no_proxy=api"}}, "sbx")
	if !slices.Contains(got, "HTTPS_PROXY=http://10.77.0.1:3128") || !slices.Contains(got, "no_proxy=api") || slices.Contains(got, "NO_PROXY=localhost,127.0.0.1,::1,10.77.0.0/24") {
		t.Errorf("own NO_PROXY: %v", got)
	}
	for _, kv := range env(container.Config{}, "bridge") {
		if len(kv) > 10 && kv[:11] == "HTTPS_PROXY" {
			t.Errorf("proxy env on a plain network: %s", kv)
		}
	}
}
