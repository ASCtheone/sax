package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/tools/cache"

	"github.com/asc/sax/kube/internal/proxy"
)

// The pod network: each node's pods get addresses from its pod CIDR on
// an engine bridge network, and nodes reach each other's pods through a
// WireGuard tunnel, routed by pod CIDR.
const (
	PodNetworkName   = "sax-k-pods"
	PodBridge        = "saxk0"
	TunnelDevice     = "saxk-wg"
	DefaultTunnelMTU = 1420 // 1500 less WireGuard's 80 bytes
	// DefaultTunnelPort is the tunnel's UDP port.
	DefaultTunnelPort = 51820
	// The node annotations peers find each other's tunnel by.
	AnnotationTunnelKey  = "k.sax.dev/wireguard-public-key"
	AnnotationTunnelPort = "k.sax.dev/wireguard-port"
	// AnnotationBehindNAT marks a node other nodes can't reach at its
	// address: they keep the address its tunnel's packets come from.
	AnnotationBehindNAT = "k.sax.dev/behind-nat"
	// netResync is how often the node's routes are set again.
	netResync = 30 * time.Second
)

// HostNetwork is the node's side of the pod network: the tunnel, its
// routes to other nodes' pods, and masquerade for pods' traffic leaving
// the cluster.
type HostNetwork interface {
	// Up readies the tunnel and says how peers reach it.
	Up(ctx context.Context) (Tunnel, error)
	// Sync sets the tunnel's peers, routes and masquerade to plan.
	Sync(ctx context.Context, plan NetPlan) error
	// Services sets the node's service rules.
	Services(ctx context.Context, t proxy.Tables) error
}

// Tunnel is how peers reach this node's tunnel.
type Tunnel struct {
	PublicKey string
	Port      int
}

// NetPlan is what the node's network is to be.
type NetPlan struct {
	PodCIDR netip.Prefix   // this node's
	Bridge  string         // its pods' bridge
	Peers   []Peer         // the other nodes, by name
	PodNets []netip.Prefix // every node's pod CIDR: not masqueraded
}

// Peer is another node's tunnel.
type Peer struct {
	Node      string
	PublicKey string
	Endpoint  netip.AddrPort
	PodCIDR   netip.Prefix
}

// NetworkSpec is an engine bridge network for pods.
type NetworkSpec struct {
	Name, Bridge string
	Subnet       netip.Prefix
	Gateway      netip.Addr
	MTU          int
	Labels       map[string]string
}

// startPodNetwork brings the node's tunnel up, waits for its pod CIDR,
// makes its pods' network and keeps its routes to other nodes' pods.
func (a *Agent) startPodNetwork(ctx context.Context) error {
	hn := a.opts.PodNetwork
	tun, err := hn.Up(ctx)
	if err != nil {
		return fmt.Errorf("the pod network's tunnel: %w", err)
	}
	ann := map[string]any{AnnotationTunnelKey: tun.PublicKey, AnnotationTunnelPort: strconv.Itoa(tun.Port), AnnotationBehindNAT: nil}
	if a.opts.BehindNAT {
		ann[AnnotationBehindNAT] = "true"
	}
	patch, _ := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": ann}})
	if _, err := a.client.CoreV1().Nodes().Patch(ctx, a.opts.NodeName, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("publish the tunnel: %w", err)
	}
	cidr, err := a.waitPodCIDR(ctx)
	if err != nil {
		return err
	}
	gw := cidr.Masked().Addr().Next()
	if err := a.engine.EnsureNetwork(ctx, NetworkSpec{Name: PodNetworkName, Bridge: PodBridge, Subnet: cidr, Gateway: gw,
		MTU: a.opts.TunnelMTU, Labels: map[string]string{ManagedLabel: "true"}}); err != nil {
		return fmt.Errorf("the pods' network %s: %w", cidr, err)
	}
	a.podNet, a.podCIDR = PodNetworkName, cidr
	a.logf("pod network %s on %s, tunnel port %d", cidr, PodBridge, tun.Port)
	if a.opts.BehindNAT {
		// other nodes (and the API server, for logs and exec) reach this
		// one through its tunnel
		a.setNodeIP(TunnelAddr(cidr).String())
		a.logf("behind NAT: the node's address is its tunnel's, %s", a.hostIP())
	}
	// nodes that join, leave or change their tunnel: at once; the rest
	// (routes someone removed): every NetResync
	changed := make(chan struct{}, 1)
	poke := func(any) {
		select {
		case changed <- struct{}{}:
		default:
		}
	}
	f := informers.NewSharedInformerFactory(a.client, 0)
	if _, err := f.Core().V1().Nodes().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: poke, UpdateFunc: func(old, cur any) {
			if netChanged(old.(*corev1.Node), cur.(*corev1.Node)) {
				poke(cur)
			}
		}, DeleteFunc: poke,
	}); err != nil {
		return err
	}
	f.Start(ctx.Done())
	poke(nil)
	go func() {
		defer f.Shutdown()
		t := time.NewTicker(a.opts.NetResync)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-changed:
			}
			if err := a.syncNetwork(ctx, cidr); err != nil && ctx.Err() == nil {
				a.logf("pod network routes: %v (retrying)", err)
			}
		}
	}()
	return nil
}

// TunnelAddr is a node's tunnel address: the first of its pod CIDR.
func TunnelAddr(podCIDR netip.Prefix) netip.Addr { return podCIDR.Masked().Addr() }

// netChanged is whether a node's change matters to the pod network: its
// pod CIDR, tunnel or addresses.
func netChanged(old, cur *corev1.Node) bool {
	return old.Spec.PodCIDR != cur.Spec.PodCIDR ||
		old.Annotations[AnnotationTunnelKey] != cur.Annotations[AnnotationTunnelKey] ||
		old.Annotations[AnnotationTunnelPort] != cur.Annotations[AnnotationTunnelPort] ||
		old.Annotations[AnnotationBehindNAT] != cur.Annotations[AnnotationBehindNAT] ||
		!slices.Equal(old.Status.Addresses, cur.Status.Addresses)
}

// waitPodCIDR waits for the controllers to give the node its pod CIDR.
func (a *Agent) waitPodCIDR(ctx context.Context) (netip.Prefix, error) {
	for {
		n, err := a.client.CoreV1().Nodes().Get(ctx, a.opts.NodeName, metav1.GetOptions{})
		if err == nil && n.Spec.PodCIDR != "" {
			p, err := netip.ParsePrefix(n.Spec.PodCIDR)
			if err != nil || !p.Addr().Is4() {
				return netip.Prefix{}, fmt.Errorf("node %s: pod CIDR %q isn't an IPv4 CIDR", a.opts.NodeName, n.Spec.PodCIDR)
			}
			return p.Masked(), nil
		}
		select {
		case <-ctx.Done():
			return netip.Prefix{}, ctx.Err()
		case <-time.After(a.opts.NetResync / 30):
		}
	}
}

// syncNetwork sets the node's routes from the nodes as they are.
func (a *Agent) syncNetwork(ctx context.Context, cidr netip.Prefix) error {
	nodes, err := a.client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	return a.opts.PodNetwork.Sync(ctx, netPlan(a.opts.NodeName, cidr, nodes.Items))
}

// netPlan is the node's network among nodes: a peer for each other node
// with a pod CIDR, a tunnel and an address.
func netPlan(self string, cidr netip.Prefix, nodes []corev1.Node) NetPlan {
	plan := NetPlan{PodCIDR: cidr, Bridge: PodBridge, PodNets: []netip.Prefix{cidr}}
	for _, n := range nodes {
		if n.Name == self {
			continue
		}
		p, err := netip.ParsePrefix(n.Spec.PodCIDR)
		if err != nil {
			continue
		}
		plan.PodNets = append(plan.PodNets, p.Masked())
		key := n.Annotations[AnnotationTunnelKey]
		port, err := strconv.Atoi(n.Annotations[AnnotationTunnelPort])
		addr, ok := nodeAddr(n)
		ok = ok || n.Annotations[AnnotationBehindNAT] == "true"
		if key == "" || err != nil || port <= 0 || port > 65535 || !ok {
			continue
		}
		peer := Peer{Node: n.Name, PublicKey: key, PodCIDR: p.Masked(), Endpoint: netip.AddrPortFrom(addr, uint16(port))}
		if n.Annotations[AnnotationBehindNAT] == "true" {
			peer.Endpoint = netip.AddrPort{} // the one its packets come from
		}
		plan.Peers = append(plan.Peers, peer)
	}
	slices.SortFunc(plan.Peers, func(x, y Peer) int { return strings.Compare(x.Node, y.Node) })
	slices.SortFunc(plan.PodNets, func(x, y netip.Prefix) int { return x.Addr().Compare(y.Addr()) })
	return plan
}

// nodeAddr is the address other nodes reach n at: its internal IP, else
// its external one.
func nodeAddr(n corev1.Node) (netip.Addr, bool) {
	for _, t := range []corev1.NodeAddressType{corev1.NodeInternalIP, corev1.NodeExternalIP} {
		for _, a := range n.Status.Addresses {
			if a.Type == t {
				if ip, err := netip.ParseAddr(a.Address); err == nil && ip.Is4() {
					return ip, true
				}
			}
		}
	}
	return netip.Addr{}, false
}
