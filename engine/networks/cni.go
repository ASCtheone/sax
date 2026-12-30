package networks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"

	"github.com/containernetworking/cni/libcni"
	types100 "github.com/containernetworking/cni/pkg/types/100"
)

// CNI runs a CNI network config list for one container interface.
type CNI interface {
	Add(ctx context.Context, conflist []byte, rc RuntimeConf) (Result, error)
	Del(ctx context.Context, conflist []byte, rc RuntimeConf) error
}

// RuntimeConf is one container interface; IP requests a static address.
type RuntimeConf struct {
	ContainerID, NetNS, IfName string
	IP                         netip.Prefix
}

// Result is what the container interface got.
type Result struct {
	IP      netip.Prefix
	Gateway netip.Addr
	MAC     string
}

const cniVersion = "1.0.0"

// confList is n's CNI config: a bridge with host-local IPAM, masquerading
// and a default route unless the network is internal, plus the firewall
// plugin so a host with a DROP forward policy still passes the traffic.
// A static address may lie anywhere in the subnet (as in Docker), so
// then the range is the whole subnet; the shared lease directory still
// catches collisions.
func confList(n Network, ipamDir string, static bool) []byte {
	rng := map[string]any{"subnet": n.Subnet.String(), "gateway": n.Gateway.String()}
	if n.IPRange.IsValid() && !static {
		start := n.IPRange.Masked().Addr()
		if start == n.Subnet.Masked().Addr() {
			start = start.Next()
		}
		end := lastAddr(n.IPRange)
		if end == lastAddr(n.Subnet) { // the broadcast address is not usable
			end = end.Prev()
		}
		rng["rangeStart"], rng["rangeEnd"] = start.String(), end.String()
	}
	ipam := map[string]any{"type": "host-local", "ranges": [][]any{{rng}}, "dataDir": ipamDir}
	if !n.Internal {
		ipam["routes"] = []any{map[string]any{"dst": "0.0.0.0/0"}}
	}
	bridge := map[string]any{
		"type": "bridge", "bridge": n.Bridge, "isGateway": true, "ipMasq": n.Masquerade(),
		"hairpinMode": true, "ipam": ipam, "capabilities": map[string]bool{"ips": true},
	}
	if mtu := n.MTU(); mtu > 0 {
		bridge["mtu"] = mtu
	}
	plugins := []any{bridge}
	if !n.Internal {
		plugins = append(plugins, map[string]any{"type": "firewall", "backend": "iptables"})
	}
	b, _ := json.Marshal(map[string]any{"cniVersion": cniVersion, "name": "sax-" + n.ID[:12], "plugins": plugins})
	return b
}

// loopbackConf brings up lo in a fresh namespace.
var loopbackConf = []byte(`{"cniVersion":"` + cniVersion + `","name":"sax-lo","plugins":[{"type":"loopback"}]}`)

// LibCNI runs the CNI plugin binaries through libcni.
type LibCNI struct{ cfg *libcni.CNIConfig }

// NewLibCNI uses the plugins in binDir and caches results in cacheDir.
func NewLibCNI(binDir, cacheDir string) *LibCNI {
	return &LibCNI{cfg: libcni.NewCNIConfigWithCacheDir([]string{binDir}, cacheDir, nil)}
}

func runtimeConf(rc RuntimeConf) *libcni.RuntimeConf {
	r := &libcni.RuntimeConf{ContainerID: rc.ContainerID, NetNS: rc.NetNS, IfName: rc.IfName}
	if rc.IP.IsValid() {
		r.CapabilityArgs = map[string]any{"ips": []string{rc.IP.String()}}
	}
	return r
}

// Add implements CNI.
func (l *LibCNI) Add(ctx context.Context, conflist []byte, rc RuntimeConf) (Result, error) {
	list, err := libcni.ConfListFromBytes(conflist)
	if err != nil {
		return Result{}, fmt.Errorf("cni config: %w", err)
	}
	res, err := l.cfg.AddNetworkList(ctx, list, runtimeConf(rc))
	if err != nil {
		return Result{}, fmt.Errorf("cni add %s: %w", rc.IfName, err)
	}
	r, err := types100.NewResultFromResult(res)
	if err != nil {
		return Result{}, fmt.Errorf("cni result: %w", err)
	}
	return parseResult(r, rc.IfName), nil
}

func parseResult(r *types100.Result, ifname string) Result {
	var out Result
	for _, i := range r.Interfaces {
		if i.Sandbox != "" && i.Name == ifname {
			out.MAC = i.Mac
		}
	}
	for _, ip := range r.IPs {
		p, ok := netip.AddrFromSlice(ip.Address.IP.To4())
		if !ok {
			continue
		}
		ones, _ := ip.Address.Mask.Size()
		out.IP = netip.PrefixFrom(p, ones)
		if g, ok := netip.AddrFromSlice(ip.Gateway.To4()); ok {
			out.Gateway = g
		}
		break
	}
	return out
}

// Del implements CNI.
func (l *LibCNI) Del(ctx context.Context, conflist []byte, rc RuntimeConf) error {
	list, err := libcni.ConfListFromBytes(conflist)
	if err != nil {
		return fmt.Errorf("cni config: %w", err)
	}
	if err := l.cfg.DelNetworkList(ctx, list, runtimeConf(rc)); err != nil {
		return fmt.Errorf("cni del %s: %w", rc.IfName, err)
	}
	return nil
}
