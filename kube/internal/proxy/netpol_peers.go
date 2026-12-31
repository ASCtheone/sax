package proxy

import (
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// podAddr is a pod policies apply to, at its address.
type podAddr struct {
	pod *corev1.Pod
	ip  netip.Addr
}

// peers are the cluster's pods and namespaces' labels, to find what a
// policy's peers are.
type peers struct {
	pods     []podAddr // sorted by namespace and name
	nsLabels map[string]labels.Set
}

func newPeers(pods []*corev1.Pod, namespaces []*corev1.Namespace) peers {
	p := peers{nsLabels: map[string]labels.Set{}}
	for _, ns := range namespaces {
		p.nsLabels[ns.Name] = labels.Set(ns.Labels)
	}
	for _, pod := range pods {
		if ip, ok := policyIP(pod); ok {
			p.pods = append(p.pods, podAddr{pod, ip})
		}
	}
	sort.Slice(p.pods, func(i, j int) bool {
		a, b := p.pods[i].pod, p.pods[j].pod
		return a.Namespace+"/"+a.Name < b.Namespace+"/"+b.Name
	})
	return p
}

// policyIP is a pod's address, if policies apply to it: it has one of
// its own (not the node's), and isn't finished (its address may be
// another's by now).
func policyIP(p *corev1.Pod) (netip.Addr, bool) {
	if p.Spec.HostNetwork || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
		return netip.Addr{}, false
	}
	ip, err := netip.ParseAddr(p.Status.PodIP)
	return ip, err == nil && ip.Is4()
}

// local are node's pods.
func (p peers) local(node string) []podAddr {
	var out []podAddr
	for _, pa := range p.pods {
		if pa.pod.Spec.NodeName == node {
			out = append(out, pa)
		}
	}
	return out
}

// podMatches is whether s selects pod; a bad selector selects nothing.
func (p peers) podMatches(s *metav1.LabelSelector, pod *corev1.Pod) bool {
	return matchesSelector(s, labels.Set(pod.Labels))
}

func matchesSelector(s *metav1.LabelSelector, l labels.Set) bool {
	sel, err := metav1.LabelSelectorAsSelector(s)
	return err == nil && sel.Matches(l)
}

// namespaceLabels are a namespace's; one not known yet has its name's.
func (p peers) namespaceLabels(ns string) labels.Set {
	if l, ok := p.nsLabels[ns]; ok {
		return l
	}
	return labels.Set{corev1.LabelMetadataName: ns}
}

// selected are the pods and nets a rule's peers are, from a policy in
// ns; any when it names none (everything).
func (p peers) selected(ns string, list []networkingv1.NetworkPolicyPeer) (pods []podAddr, nets []netip.Prefix, any bool) {
	if len(list) == 0 {
		return nil, nil, true
	}
	seen := map[*corev1.Pod]bool{}
	for _, peer := range list {
		if peer.IPBlock != nil {
			nets = append(nets, ipBlockNets(peer.IPBlock)...)
			continue
		}
		for _, pa := range p.pods {
			if !seen[pa.pod] && p.peerMatches(ns, peer, pa.pod) {
				seen[pa.pod] = true
				pods = append(pods, pa)
			}
		}
	}
	return pods, nets, false
}

// peerMatches: the pod's namespace is the policy's or one the namespace
// selector selects, and the pod selector (if any) selects it.
func (p peers) peerMatches(ns string, peer networkingv1.NetworkPolicyPeer, pod *corev1.Pod) bool {
	if peer.NamespaceSelector == nil && pod.Namespace != ns {
		return false
	}
	if peer.NamespaceSelector != nil && !matchesSelector(peer.NamespaceSelector, p.namespaceLabels(pod.Namespace)) {
		return false
	}
	return peer.PodSelector == nil || p.podMatches(peer.PodSelector, pod)
}

// ipBlockNets are an ipBlock's IPv4 addresses, as prefixes.
func ipBlockNets(b *networkingv1.IPBlock) []netip.Prefix {
	cidr, err := netip.ParsePrefix(b.CIDR)
	if err != nil || !cidr.Addr().Is4() {
		return nil
	}
	var except []netip.Prefix
	for _, e := range b.Except {
		if ep, err := netip.ParsePrefix(e); err == nil && ep.Addr().Is4() {
			except = append(except, ep.Masked())
		}
	}
	return subtract(cidr.Masked(), except)
}

// subtract is p without except, as the fewest prefixes: p's halves,
// split until none overlaps an exception in part.
func subtract(p netip.Prefix, except []netip.Prefix) []netip.Prefix {
	inside := false
	for _, e := range except {
		if e.Bits() <= p.Bits() && e.Contains(p.Addr()) {
			return []netip.Prefix{}
		}
		if p.Contains(e.Addr()) {
			inside = true
		}
	}
	if !inside {
		return []netip.Prefix{p}
	}
	lo := netip.PrefixFrom(p.Addr(), p.Bits()+1)
	b := p.Addr().AsSlice()
	b[p.Bits()/8] |= 0x80 >> (p.Bits() % 8)
	hiAddr, _ := netip.AddrFromSlice(b)
	hi := netip.PrefixFrom(hiAddr, p.Bits()+1)
	return append(subtract(lo, except), subtract(hi, except)...)
}

// targets are the traffic rule r (of a policy in ns) allows pod p in
// direction d. Named ports are the destination pod's: p's for ingress,
// each peer pod's for egress.
func (p peers) targets(pod podAddr, d direction, ns string, r policyRule) []target {
	pods, nets, any := p.selected(ns, r.peers)
	all := slices.Clone(nets)
	for _, pa := range pods {
		all = append(all, netip.PrefixFrom(pa.ip, 32))
	}
	if len(r.ports) == 0 {
		return []target{{any: any, nets: all}}
	}
	var out []target
	for _, port := range r.ports {
		proto := strings.ToLower(string(corev1.ProtocolTCP))
		if port.Protocol != nil {
			proto = strings.ToLower(string(*port.Protocol))
		}
		switch {
		case port.Port == nil:
			out = append(out, target{proto: proto, any: any, nets: all})
		case port.Port.Type == intstr.Int:
			out = append(out, target{proto: proto, ports: portRange(port), any: any, nets: all})
		case d.typ == networkingv1.PolicyTypeIngress:
			if n := namedPort(pod.pod, port.Port.StrVal, proto); n != 0 {
				out = append(out, target{proto: proto, ports: fmt.Sprint(n), any: any, nets: all})
			}
		default:
			if any {
				pods = p.pods
			}
			out = append(out, namedTargets(pods, port.Port.StrVal, proto)...)
		}
	}
	return out
}

func portRange(port networkingv1.NetworkPolicyPort) string {
	if port.EndPort != nil && *port.EndPort > port.Port.IntVal {
		return fmt.Sprintf("%d:%d", port.Port.IntVal, *port.EndPort)
	}
	return fmt.Sprint(port.Port.IntVal)
}

// namedTargets are egress to pods by a named port: the pods grouped by
// the number it is in each.
func namedTargets(pods []podAddr, name, proto string) []target {
	byPort := map[int32][]netip.Prefix{}
	for _, pa := range pods {
		if n := namedPort(pa.pod, name, proto); n != 0 {
			byPort[n] = append(byPort[n], netip.PrefixFrom(pa.ip, 32))
		}
	}
	nums := make([]int32, 0, len(byPort))
	for n := range byPort {
		nums = append(nums, n)
	}
	slices.Sort(nums)
	out := make([]target, 0, len(nums))
	for _, n := range nums {
		out = append(out, target{proto: proto, ports: fmt.Sprint(n), nets: byPort[n]})
	}
	return out
}

// namedPort is the number of pod's container port called name, for
// proto; 0 if it has none.
func namedPort(pod *corev1.Pod, name, proto string) int32 {
	for _, c := range pod.Spec.Containers {
		for _, cp := range c.Ports {
			pp := cp.Protocol
			if pp == "" {
				pp = corev1.ProtocolTCP
			}
			if cp.Name == name && strings.EqualFold(string(pp), proto) {
				return cp.ContainerPort
			}
		}
	}
	return 0
}
