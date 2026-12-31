//go:build linux

package hostnet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/vishvananda/netlink"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/ipc"
	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/wgctrl"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"github.com/asc/sax/kube/internal/agent"
	"github.com/asc/sax/kube/internal/proxy"
)

// routeProto marks the routes the node makes, to find them again.
const routeProto netlink.RouteProtocol = 0x5a

// keepalive keeps NAT mappings to peers open.
const keepalive = 25 * time.Second

type hostNet struct {
	cfg  Config
	key  wgtypes.Key
	mu   sync.Mutex
	user *device.Device // wireguard-go's, when the kernel has none
}

// New is the node's pod network.
func New(cfg Config) (agent.HostNetwork, error) {
	cfg.defaults()
	if os.Geteuid() != 0 {
		return nil, errors.New("the pod network needs root: run the agent as root, or with --pod-network=false")
	}
	return &hostNet{cfg: cfg}, nil
}

// Up implements agent.HostNetwork.
func (h *hostNet) Up(ctx context.Context) (agent.Tunnel, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	key, err := loadKey(h.cfg.DataDir)
	if err != nil {
		return agent.Tunnel{}, fmt.Errorf("the tunnel's key: %w", err)
	}
	h.key = key
	if err := os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1"), 0o644); err != nil {
		return agent.Tunnel{}, fmt.Errorf("enable IP forwarding: %w", err)
	}
	// host ports on 127.0.0.1 (and node ports there): DNAT from loopback
	// to a pod, as kube-proxy and CNI's portmap set it
	if err := os.WriteFile("/proc/sys/net/ipv4/conf/all/route_localnet", []byte("1"), 0o644); err != nil {
		h.cfg.Logf("route_localnet: %v (host ports on 127.0.0.1 may fail)", err)
	}
	// pods reaching services on the same bridge: their replies go
	// through iptables too, to be translated back
	// (br_netfilter: a module, or built in, which modprobe can't load)
	out, modErr := exec.CommandContext(ctx, "modprobe", "br_netfilter").CombinedOutput()
	if err := os.WriteFile("/proc/sys/net/bridge/bridge-nf-call-iptables", []byte("1"), 0o644); err != nil {
		h.cfg.Logf("bridge-nf-call-iptables: %v; modprobe br_netfilter: %v %s (services between pods on one node may fail)",
			err, modErr, strings.TrimSpace(string(out)))
	}
	link, err := h.device()
	if err != nil {
		return agent.Tunnel{}, err
	}
	if err := netlink.LinkSetMTU(link, h.cfg.MTU); err != nil {
		return agent.Tunnel{}, fmt.Errorf("%s MTU: %w", h.cfg.Device, err)
	}
	port := h.cfg.Port
	if err := h.configure(wgtypes.Config{PrivateKey: &key, ListenPort: &port}); err != nil {
		return agent.Tunnel{}, err
	}
	if err := netlink.LinkSetUp(link); err != nil {
		return agent.Tunnel{}, fmt.Errorf("%s up: %w", h.cfg.Device, err)
	}
	return agent.Tunnel{PublicKey: key.PublicKey().String(), Port: port}, nil
}

// device is the tunnel's interface: the kernel's WireGuard, else
// wireguard-go's on a TUN device.
func (h *hostNet) device() (netlink.Link, error) {
	if l, err := netlink.LinkByName(h.cfg.Device); err == nil {
		if l.Type() == "wireguard" && h.cfg.WireGuard != WireGuardUserspace || l.Type() == "tun" && h.user != nil {
			return l, nil
		}
		if err := netlink.LinkDel(l); err != nil { // a stale device, maybe an old userspace one
			return nil, fmt.Errorf("remove the stale %s: %w", h.cfg.Device, err)
		}
	}
	kernelErr := errors.New("not asked for (--wireguard userspace)")
	if h.cfg.WireGuard != WireGuardUserspace {
		kernelErr = netlink.LinkAdd(&netlink.Wireguard{LinkAttrs: netlink.LinkAttrs{Name: h.cfg.Device, MTU: h.cfg.MTU}})
		if kernelErr == nil {
			return netlink.LinkByName(h.cfg.Device)
		}
		if h.cfg.WireGuard == WireGuardKernel {
			return nil, fmt.Errorf("the tunnel: kernel WireGuard (--wireguard kernel): %w", kernelErr)
		}
	}
	h.cfg.Logf("no kernel WireGuard (%v): using wireguard-go", kernelErr)
	if err := h.userspace(); err != nil {
		return nil, fmt.Errorf("the tunnel: kernel WireGuard: %v; wireguard-go: %w", kernelErr, err)
	}
	return netlink.LinkByName(h.cfg.Device)
}

// userspace runs wireguard-go's tunnel, configured through its UAPI
// socket as the kernel's is through netlink.
func (h *hostNet) userspace() error {
	t, err := tun.CreateTUN(h.cfg.Device, h.cfg.MTU)
	if err != nil {
		return err
	}
	logger := device.NewLogger(device.LogLevelError, "wireguard-go "+h.cfg.Device+": ")
	dev := device.NewDevice(t, conn.NewDefaultBind(), logger)
	f, err := ipc.UAPIOpen(h.cfg.Device)
	if err != nil {
		dev.Close()
		return err
	}
	l, err := ipc.UAPIListen(h.cfg.Device, f)
	if err != nil {
		dev.Close()
		return err
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go dev.IpcHandle(c)
		}
	}()
	go func() {
		<-dev.Wait()
		l.Close()
	}()
	if err := dev.Up(); err != nil {
		dev.Close()
		return err
	}
	h.user = dev
	return nil
}

func (h *hostNet) configure(c wgtypes.Config) error {
	wg, err := wgctrl.New()
	if err != nil {
		return fmt.Errorf("wireguard: %w", err)
	}
	defer wg.Close()
	if err := wg.ConfigureDevice(h.cfg.Device, c); err != nil {
		return fmt.Errorf("configure %s: %w", h.cfg.Device, err)
	}
	return nil
}

// Sync implements agent.HostNetwork.
func (h *hostNet) Sync(ctx context.Context, plan agent.NetPlan) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	peers, err := peerConfigs(plan)
	if err != nil {
		return err
	}
	// peers are updated in place, not replaced: a peer behind NAT keeps
	// the endpoint its packets came from
	have, err := h.peerKeys()
	if err != nil {
		return err
	}
	if err := h.configure(wgtypes.Config{Peers: append(peers, stalePeers(have, peers)...)}); err != nil {
		return err
	}
	if err := h.routes(plan); err != nil {
		return err
	}
	return h.rules(ctx, plan)
}

// peerKeys is the tunnel's peers now.
func (h *hostNet) peerKeys() ([]wgtypes.Key, error) {
	wg, err := wgctrl.New()
	if err != nil {
		return nil, fmt.Errorf("wireguard: %w", err)
	}
	defer wg.Close()
	d, err := wg.Device(h.cfg.Device)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", h.cfg.Device, err)
	}
	out := make([]wgtypes.Key, 0, len(d.Peers))
	for _, p := range d.Peers {
		out = append(out, p.PublicKey)
	}
	return out, nil
}

func peerConfigs(plan agent.NetPlan) ([]wgtypes.PeerConfig, error) {
	var out []wgtypes.PeerConfig
	ka := keepalive
	for _, p := range plan.Peers {
		k, err := wgtypes.ParseKey(p.PublicKey)
		if err != nil {
			return nil, fmt.Errorf("node %s's tunnel key: %w", p.Node, err)
		}
		pc := wgtypes.PeerConfig{PublicKey: k, ReplaceAllowedIPs: true, AllowedIPs: []net.IPNet{ipNet(p.PodCIDR)}, PersistentKeepaliveInterval: &ka}
		if p.Endpoint.IsValid() { // else behind NAT: the endpoint WireGuard learns
			pc.Endpoint = net.UDPAddrFromAddrPort(p.Endpoint)
		}
		out = append(out, pc)
	}
	return out, nil
}

// routes sends each peer's pod CIDR through the tunnel, and drops routes
// to nodes that are gone.
func (h *hostNet) routes(plan agent.NetPlan) error {
	link, err := netlink.LinkByName(h.cfg.Device)
	if err != nil {
		return err
	}
	idx := link.Attrs().Index
	// the tunnel's own address, in the node's pod CIDR: what the node
	// sends to other nodes' pods comes from it, which peers accept
	own := tunnelAddr(plan.PodCIDR)
	if err := netlink.AddrReplace(link, &netlink.Addr{IPNet: &net.IPNet{IP: own.AsSlice(), Mask: net.CIDRMask(32, 32)}}); err != nil {
		return fmt.Errorf("%s address %s: %w", h.cfg.Device, own, err)
	}
	want := peerCIDRs(plan)
	for _, p := range want {
		dst := ipNet(p)
		if err := netlink.RouteReplace(&netlink.Route{LinkIndex: idx, Dst: &dst, Protocol: routeProto, Scope: netlink.SCOPE_LINK}); err != nil {
			return fmt.Errorf("route %s: %w", p, err)
		}
	}
	cur, err := netlink.RouteListFiltered(netlink.FAMILY_V4, &netlink.Route{LinkIndex: idx, Protocol: routeProto},
		netlink.RT_FILTER_OIF|netlink.RT_FILTER_PROTOCOL)
	if err != nil {
		return err
	}
	byDst := map[netip.Prefix]netlink.Route{}
	var have []netip.Prefix
	for _, r := range cur {
		if r.Dst == nil {
			continue
		}
		ones, _ := r.Dst.Mask.Size()
		a, _ := netip.AddrFromSlice(r.Dst.IP.To4())
		p := netip.PrefixFrom(a, ones)
		byDst[p] = r
		have = append(have, p)
	}
	for _, p := range staleRoutes(have, want) {
		r := byDst[p]
		if err := netlink.RouteDel(&r); err != nil {
			return fmt.Errorf("remove route %s: %w", p, err)
		}
	}
	return nil
}

// Services implements agent.HostNetwork.
func (h *hostNet) Services(ctx context.Context, t proxy.Tables) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	out, err := exec.CommandContext(ctx, "iptables-save", "-t", "nat").Output()
	if err != nil {
		return fmt.Errorf("iptables-save: %w", err)
	}
	t = t.WithStale(chains(string(out)))
	if err := restore(ctx, t.NAT+t.Filter); err != nil {
		return err
	}
	for _, j := range proxy.Jumps() {
		if err := ensureJump(ctx, j.Table, j.Chain, j.Args); err != nil {
			return err
		}
	}
	return nil
}

// rules sets the node's iptables chains, each table in one step, and
// jumps to them.
func (h *hostNet) rules(ctx context.Context, plan agent.NetPlan) error {
	var b strings.Builder
	table := func(name, chain string, rules [][]string) {
		fmt.Fprintf(&b, "*%s\n:%s - [0:0]\n", name, chain) // declaring it flushes it
		for _, r := range rules {
			fmt.Fprintf(&b, "-A %s %s\n", chain, strings.Join(r, " "))
		}
		b.WriteString("COMMIT\n")
	}
	table("nat", masqChain, masqRules(plan.PodNets))
	table("filter", fwdChain, fwdRules(h.cfg.Device, plan.Bridge))
	if err := restore(ctx, b.String()); err != nil {
		return err
	}
	for _, j := range jumps(plan.PodCIDR) {
		if err := ensureJump(ctx, j.table, j.chain, j.args); err != nil {
			return err
		}
	}
	return nil
}

// restore applies iptables-restore input, keeping what it doesn't name.
func restore(ctx context.Context, input string) error {
	cmd := exec.CommandContext(ctx, "iptables-restore", "-w", "--noflush")
	cmd.Stdin = strings.NewReader(input)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("iptables-restore: %v: %s", err, out)
	}
	return nil
}

// ensureJump puts a rule first in a built-in chain, unless it is there.
func ensureJump(ctx context.Context, table, chain string, args []string) error {
	check := append([]string{"-w", "-t", table, "-C", chain}, args...)
	if exec.CommandContext(ctx, "iptables", check...).Run() == nil {
		return nil
	}
	insert := append([]string{"-w", "-t", table, "-I", chain, "1"}, args...)
	if out, err := exec.CommandContext(ctx, "iptables", insert...).CombinedOutput(); err != nil {
		return fmt.Errorf("iptables %s: %v: %s", strings.Join(insert, " "), err, out)
	}
	return nil
}

func ipNet(p netip.Prefix) net.IPNet {
	return net.IPNet{IP: p.Addr().AsSlice(), Mask: net.CIDRMask(p.Bits(), p.Addr().BitLen())}
}
