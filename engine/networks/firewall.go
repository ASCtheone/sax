package networks

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Firewall walls a sandbox network's bridge off from the host: its
// containers may reach the gateway's proxy and DNS ports and nothing
// else, on the host or forwarded beyond it.
type Firewall interface {
	Isolate(r SandboxRules) error
	Release(r SandboxRules) error
}

// SandboxRules says what a sandbox bridge may reach.
type SandboxRules struct {
	Bridge    string
	Gateway   netip.Addr
	ProxyPort string
	DNSPort   string
}

// rules are the iptables rules for r, per chain in their order.
func (r SandboxRules) rules() [][]string {
	gw := r.Gateway.String()
	in := []string{"-i", r.Bridge}
	return [][]string{
		append(append([]string{"INPUT"}, in...), "-d", gw, "-p", "tcp", "--dport", r.ProxyPort, "-j", "ACCEPT"),
		append(append([]string{"INPUT"}, in...), "-d", gw, "-p", "udp", "--dport", r.DNSPort, "-j", "ACCEPT"),
		append(append([]string{"INPUT"}, in...), "-d", gw, "-p", "tcp", "--dport", r.DNSPort, "-j", "ACCEPT"),
		append(append([]string{"INPUT"}, in...), "-j", "DROP"),
		append(append([]string{"FORWARD"}, in...), "-j", "DROP"),
		{"FORWARD", "-o", r.Bridge, "-j", "DROP"},
	}
}

// IPTables is the Firewall on the host's iptables (legacy or nft, as the
// CNI firewall plugin uses), plus IPv6 turned off on the bridge, so the
// host drops every IPv6 packet from it.
type IPTables struct {
	// Run runs iptables with args; nil runs the binary.
	Run func(args ...string) ([]byte, error)
	// SysctlDir is /proc/sys/net/ipv6/conf; tests point it elsewhere.
	SysctlDir string
}

func (t IPTables) run(args ...string) ([]byte, error) {
	if t.Run != nil {
		return t.Run(args...)
	}
	return exec.Command("iptables", args...).CombinedOutput()
}

// Isolate implements Firewall. Rules left from an earlier run are removed
// first, so the order is always right.
func (t IPTables) Isolate(r SandboxRules) error {
	if err := t.disableIPv6(r.Bridge); err != nil {
		return err
	}
	if err := t.Release(r); err != nil {
		return err
	}
	pos := map[string]int{}
	for _, rule := range r.rules() {
		chain := rule[0]
		pos[chain]++
		args := append([]string{"-w", "-I", chain, fmt.Sprint(pos[chain])}, rule[1:]...)
		if out, err := t.run(args...); err != nil {
			return fmt.Errorf("firewall for %s: iptables %s: %w: %s", r.Bridge, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// Release implements Firewall: every copy of r's rules goes.
func (t IPTables) Release(r SandboxRules) error {
	for _, rule := range r.rules() {
		check := append([]string{"-w", "-C"}, rule...)
		for i := 0; i < 16; i++ { // duplicates from a crash between runs
			if _, err := t.run(check...); err != nil {
				break // not there (or no iptables: nothing to remove)
			}
			del := append([]string{"-w", "-D"}, rule...)
			if out, err := t.run(del...); err != nil {
				return fmt.Errorf("firewall for %s: iptables %s: %w: %s", r.Bridge, strings.Join(del, " "), err, strings.TrimSpace(string(out)))
			}
		}
	}
	return nil
}

// disableIPv6 turns IPv6 off on the bridge; a host without IPv6 has
// nothing to turn off.
func (t IPTables) disableIPv6(bridge string) error {
	dir := t.SysctlDir
	if dir == "" {
		dir = "/proc/sys/net/ipv6/conf"
	}
	p := filepath.Join(dir, bridge, "disable_ipv6")
	if _, err := os.Stat(filepath.Join(dir, bridge)); errors.Is(err, os.ErrNotExist) {
		if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
			return nil // no IPv6 at all
		}
		return fmt.Errorf("firewall for %s: no such interface", bridge)
	}
	if err := os.WriteFile(p, []byte("1\n"), 0o644); err != nil {
		return fmt.Errorf("firewall for %s: disable IPv6: %w", bridge, err)
	}
	return nil
}

// hostAddrs are the host's own addresses, which no sandbox may reach
// through the proxy.
func hostAddrs() []netip.Prefix {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var out []netip.Prefix
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(n.IP); ok {
				ip = ip.Unmap()
				out = append(out, netip.PrefixFrom(ip, ip.BitLen()))
			}
		}
	}
	return out
}
