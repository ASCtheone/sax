package proxy

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// HostPortsChain is the node's chain of pods' host ports, as CNI's
// portmap plugin makes them: what comes to the node's address (or the
// one a port asks for, 127.0.0.1 included) on a host port goes to its
// pod, TCP and UDP alike, each address and protocol a port of its own.
const HostPortsChain = "SAXK-HOSTPORTS"

// HostPort is a pod's port published on the node.
type HostPort struct {
	HostIP   string // "" or 0.0.0.0: every node address
	HostPort int32
	Protocol corev1.Protocol
	PodIP    string
	Port     int32 // the pod's
	Pod      string
}

// PodHostPorts are the host ports of the node's pods on the pod network
// that have an address and are not finished; hostNetwork pods listen on
// the node themselves.
func PodHostPorts(pods []*corev1.Pod) []HostPort {
	var out []HostPort
	for _, p := range pods {
		ip, err := netip.ParseAddr(p.Status.PodIP)
		if err != nil || !ip.Is4() || p.Spec.HostNetwork || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		for _, c := range p.Spec.Containers {
			for _, cp := range c.Ports {
				if cp.HostPort <= 0 {
					continue
				}
				proto := cp.Protocol
				if proto == "" {
					proto = corev1.ProtocolTCP
				}
				out = append(out, HostPort{HostIP: cp.HostIP, HostPort: cp.HostPort, Protocol: proto, PodIP: ip.String(),
					Port: cp.ContainerPort, Pod: p.Namespace + "/" + p.Name})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.HostPort != b.HostPort {
			return a.HostPort < b.HostPort
		}
		if a.Protocol != b.Protocol {
			return a.Protocol < b.Protocol
		}
		return a.HostIP > b.HostIP // specific addresses before every address
	})
	return out
}

// hostPortRules are the host ports chain's rules: each port DNATed to
// its pod, connections from the node's loopback (route_localnet lets
// them out) and from the pod itself masqueraded, so that replies return.
func hostPortRules(hps []HostPort) []string {
	var out []string
	for _, hp := range hps {
		proto := strings.ToLower(string(hp.Protocol))
		if proto != "tcp" && proto != "udp" && proto != "sctp" {
			continue
		}
		match := []string{"-m", "comment", "--comment", quote(hp.Pod + " hostport " + fmt.Sprint(hp.HostPort)), "-p", proto, "-m", proto,
			"--dport", fmt.Sprint(hp.HostPort)}
		if ip, err := netip.ParseAddr(hp.HostIP); err == nil && !ip.IsUnspecified() {
			match = append(match, "-d", ip.String()+"/32")
		}
		for _, src := range []string{"127.0.0.0/8", hp.PodIP + "/32"} {
			out = append(out, rule(HostPortsChain, join(match, []string{"-s", src, "-j", MarkChain})...))
		}
		out = append(out, rule(HostPortsChain, join(match, []string{"-j", "DNAT", "--to-destination",
			fmt.Sprintf("%s:%d", hp.PodIP, hp.Port)})...))
	}
	return out
}
