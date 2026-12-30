// Package hostnet is a node's side of sax k's pod network on Linux: a
// WireGuard tunnel to the other nodes (the kernel's, or wireguard-go's
// without it), a route through it to each node's pod CIDR, and
// masquerade for pods' traffic that leaves the cluster.
package hostnet

import (
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"github.com/asc/sax/kube/internal/agent"
)

// Config is the node's tunnel.
type Config struct {
	// DataDir keeps the tunnel's private key.
	DataDir string
	// Device is the tunnel's interface; Port its UDP port; MTU its MTU.
	Device string
	Port   int
	MTU    int
	// WireGuard is which tunnel: WireGuardAuto (the kernel's, else
	// wireguard-go's), WireGuardKernel or WireGuardUserspace.
	WireGuard string
	// Logf logs; nil discards.
	Logf func(format string, args ...any)
}

// Config.WireGuard's values.
const (
	WireGuardAuto      = "auto"
	WireGuardKernel    = "kernel"
	WireGuardUserspace = "userspace"
)

// CheckWireGuard checks a Config.WireGuard value.
func CheckWireGuard(v string) error {
	switch v {
	case "", WireGuardAuto, WireGuardKernel, WireGuardUserspace:
		return nil
	}
	return fmt.Errorf("--wireguard %q: auto, kernel or userspace", v)
}

func (c *Config) defaults() {
	if c.Device == "" {
		c.Device = agent.TunnelDevice
	}
	if c.Port == 0 {
		c.Port = agent.DefaultTunnelPort
	}
	if c.MTU == 0 {
		c.MTU = agent.DefaultTunnelMTU
	}
	if c.WireGuard == "" {
		c.WireGuard = WireGuardAuto
	}
	if c.Logf == nil {
		c.Logf = func(string, ...any) {}
	}
}

// keyFile is the tunnel's private key, in the data directory.
const keyFile = "wireguard.key"

// loadKey reads the node's private key, making it the first time.
func loadKey(dir string) (wgtypes.Key, error) {
	path := filepath.Join(dir, keyFile)
	b, err := os.ReadFile(path)
	if err == nil {
		k, err := wgtypes.ParseKey(strings.TrimSpace(string(b)))
		if err != nil {
			return wgtypes.Key{}, fmt.Errorf("%s: %w", path, err)
		}
		return k, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return wgtypes.Key{}, err
	}
	k, err := wgtypes.GeneratePrivateKey()
	if err != nil {
		return wgtypes.Key{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return wgtypes.Key{}, err
	}
	if err := os.WriteFile(path, []byte(k.String()+"\n"), 0o600); err != nil {
		return wgtypes.Key{}, err
	}
	return k, nil
}

// The iptables chains the node's rules are in.
const (
	masqChain = "SAXK-MASQ"
	fwdChain  = "SAXK-FORWARD"
)

// rule is one iptables rule: its table, chain and match.
type rule struct {
	table, chain string
	args         []string
}

// jumps are the rules that send traffic to the node's chains, from the
// built-in ones: pods' traffic to masquerade, and the tunnel's and the
// pods' bridge's forwarded traffic.
func jumps(podCIDR netip.Prefix) []rule {
	return []rule{
		{"nat", "POSTROUTING", []string{"-s", podCIDR.String(), "-m", "comment", "--comment", "sax k pods", "-j", masqChain}},
		{"filter", "FORWARD", []string{"-m", "comment", "--comment", "sax k pods", "-j", fwdChain}},
	}
}

// masqRules are the masquerade chain: traffic to any node's pods keeps
// its address, the rest is masqueraded.
func masqRules(podNets []netip.Prefix) [][]string {
	var out [][]string
	for _, n := range podNets {
		out = append(out, []string{"-d", n.String(), "-j", "RETURN"})
	}
	return append(out, []string{"-j", "MASQUERADE"})
}

// fwdRules accept what the tunnel and the pods' bridge forward, whatever
// the host's FORWARD policy.
func fwdRules(device, bridge string) [][]string {
	return [][]string{
		{"-i", device, "-j", "ACCEPT"},
		{"-o", device, "-j", "ACCEPT"},
		{"-i", bridge, "-j", "ACCEPT"},
		{"-o", bridge, "-j", "ACCEPT"},
	}
}

// staleRoutes are the routes through the tunnel that no peer has now.
func staleRoutes(have, want []netip.Prefix) []netip.Prefix {
	keep := map[netip.Prefix]bool{}
	for _, p := range want {
		keep[p] = true
	}
	var out []netip.Prefix
	for _, p := range have {
		if !keep[p] {
			out = append(out, p)
		}
	}
	return out
}

// tunnelAddr is the tunnel's address: the pod CIDR's network address,
// which no pod gets (as Flannel's).
func tunnelAddr(podCIDR netip.Prefix) netip.Addr {
	return podCIDR.Masked().Addr()
}

// chains are the chains in iptables-save output.
func chains(save string) []string {
	var out []string
	for _, line := range strings.Split(save, "\n") {
		if strings.HasPrefix(line, ":") {
			if name, _, ok := strings.Cut(line[1:], " "); ok {
				out = append(out, name)
			}
		}
	}
	return out
}

// peerCIDRs are plan's peers' pod CIDRs.
func peerCIDRs(plan agent.NetPlan) []netip.Prefix {
	var out []netip.Prefix
	for _, p := range plan.Peers {
		out = append(out, p.PodCIDR)
	}
	return out
}

// stalePeers removes the peers the tunnel has that want doesn't.
func stalePeers(have []wgtypes.Key, want []wgtypes.PeerConfig) []wgtypes.PeerConfig {
	keep := make(map[wgtypes.Key]bool, len(want))
	for _, p := range want {
		keep[p.PublicKey] = true
	}
	var out []wgtypes.PeerConfig
	for _, k := range have {
		if !keep[k] {
			out = append(out, wgtypes.PeerConfig{PublicKey: k, Remove: true})
		}
	}
	return out
}
