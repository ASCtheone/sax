// Package proxy turns Services and their EndpointSlices into a node's
// iptables rules, as kube-proxy's iptables mode does: a service's
// cluster IP and node ports lead to one of its ready endpoints, at
// random or by client IP, and nowhere (rejected) when it has none.
package proxy

import (
	"crypto/sha256"
	"encoding/base32"
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
)

// The node's chains: nat's (services, node ports, masquerade) and
// filter's (rejects), and each service port's and endpoint's.
const (
	ServicesChain    = "SAXK-SERVICES"
	NodePortsChain   = "SAXK-NODEPORTS"
	MarkChain        = "SAXK-MARK-MASQ"
	PostroutingChain = "SAXK-POSTROUTING"
	svcPrefix        = "SAXK-SVC-"
	sepPrefix        = "SAXK-SEP-"
	// masqMark marks connections to masquerade as they leave.
	masqMark = "0x4000"
)

// Jump is a rule in a built-in chain that leads to the node's.
type Jump struct {
	Table, Chain string
	Args         []string
}

// Jumps are the rules from the built-in chains into the node's.
func Jumps() []Jump {
	c := []string{"-m", "comment", "--comment", "sax k services"}
	return []Jump{
		{"nat", "PREROUTING", append(slices.Clone(c), "-j", ServicesChain)},
		{"nat", "OUTPUT", append(slices.Clone(c), "-j", ServicesChain)},
		{"nat", "POSTROUTING", append(slices.Clone(c), "-j", PostroutingChain)},
		{"filter", "INPUT", append(slices.Clone(c), "-j", ServicesChain)},
		{"filter", "FORWARD", append(slices.Clone(c), "-j", ServicesChain)},
		{"filter", "OUTPUT", append(slices.Clone(c), "-j", ServicesChain)},
	}
}

// Tables are the node's rules, as iptables-restore input for each table,
// and the per-service chains they have.
type Tables struct {
	NAT, Filter string
	// Chains are the per-service and per-endpoint chains in NAT.
	Chains map[string]bool
}

// endpoint is a ready endpoint of a service port.
type endpoint struct {
	ip   string
	port int32
}

// Rules are the node's rules for svcs and their slices; podCIDR is the
// node's pods': what else reaches a cluster IP is masqueraded, so that
// replies come back through this node. hostPorts are the node's pods' host
// ports (PodHostPorts), first: they take the node's own addresses.
func Rules(svcs []*corev1.Service, eps []*discoveryv1.EndpointSlice, podCIDR netip.Prefix, hostPorts ...HostPort) Tables {
	byService := map[string][]*discoveryv1.EndpointSlice{}
	for _, es := range eps {
		key := es.Namespace + "/" + es.Labels[discoveryv1.LabelServiceName]
		byService[key] = append(byService[key], es)
	}
	sorted := slices.Clone(svcs)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Namespace+"/"+sorted[i].Name < sorted[j].Namespace+"/"+sorted[j].Name
	})
	t := Tables{Chains: map[string]bool{}}
	var natChains, nat, filter []string
	natChains = append(natChains, ServicesChain, NodePortsChain, MarkChain, PostroutingChain, HostPortsChain)
	nat = append(nat, rule(ServicesChain, "-m", "comment", "--comment", `"sax k host ports"`, "-m", "addrtype", "--dst-type", "LOCAL",
		"-j", HostPortsChain))
	nat = append(nat, hostPortRules(hostPorts)...)
	nat = append(nat,
		rule(MarkChain, "-j", "MARK", "--or-mark", masqMark),
		rule(PostroutingChain, "-m", "mark", "!", "--mark", masqMark+"/"+masqMark, "-j", "RETURN"),
		rule(PostroutingChain, "-j", "MARK", "--xor-mark", masqMark),
		rule(PostroutingChain, "-m", "comment", "--comment", `"sax k service traffic requiring SNAT"`, "-j", "MASQUERADE", "--random-fully"))
	for _, svc := range sorted {
		if !proxied(svc) {
			continue
		}
		for _, sp := range svc.Spec.Ports {
			name := fmt.Sprintf("%s/%s:%s", svc.Namespace, svc.Name, sp.Name)
			proto := strings.ToLower(string(sp.Protocol))
			ready := readyEndpoints(byService[svc.Namespace+"/"+svc.Name], sp)
			comment := []string{"-m", "comment", "--comment", quote(name)}
			dst := []string{"-d", svc.Spec.ClusterIP + "/32", "-p", proto, "-m", proto, "--dport", fmt.Sprint(sp.Port)}
			if len(ready) == 0 {
				filter = append(filter, rule(ServicesChain, join(comment, dst, []string{"-j", "REJECT"})...))
				if sp.NodePort != 0 {
					filter = append(filter, rule(ServicesChain, join(comment, []string{"-m", "addrtype", "--dst-type", "LOCAL",
						"-p", proto, "-m", proto, "--dport", fmt.Sprint(sp.NodePort), "-j", "REJECT"})...))
				}
				continue
			}
			svcChain := chainName(svcPrefix, name)
			natChains = append(natChains, svcChain)
			t.Chains[svcChain] = true
			nat = append(nat,
				rule(ServicesChain, join(comment, []string{"!", "-s", podCIDR.String()}, dst, []string{"-j", MarkChain})...),
				rule(ServicesChain, join(comment, dst, []string{"-j", svcChain})...))
			if sp.NodePort != 0 {
				np := []string{"-p", proto, "-m", proto, "--dport", fmt.Sprint(sp.NodePort)}
				nat = append(nat,
					rule(NodePortsChain, join(comment, np, []string{"-j", MarkChain})...),
					rule(NodePortsChain, join(comment, np, []string{"-j", svcChain})...))
			}
			affinity := affinitySeconds(svc)
			var seps []string
			for _, ep := range ready {
				sep := chainName(sepPrefix, fmt.Sprintf("%s %s:%d", name, ep.ip, ep.port))
				seps = append(seps, sep)
				natChains = append(natChains, sep)
				t.Chains[sep] = true
				set := []string{}
				if affinity > 0 {
					set = []string{"-m", "recent", "--name", sep, "--set"}
				}
				nat = append(nat,
					rule(sep, join(comment, []string{"-s", ep.ip + "/32", "-j", MarkChain})...),
					rule(sep, join(comment, []string{"-p", proto}, set, []string{"-m", proto, "-j", "DNAT", "--to-destination",
						fmt.Sprintf("%s:%d", ep.ip, ep.port)})...))
			}
			if affinity > 0 {
				for _, sep := range seps {
					nat = append(nat, rule(svcChain, join(comment, []string{"-m", "recent", "--name", sep, "--rcheck",
						"--seconds", fmt.Sprint(affinity), "--reap", "-j", sep})...))
				}
			}
			for i, sep := range seps {
				left := len(seps) - i
				if left > 1 {
					nat = append(nat, rule(svcChain, join(comment, []string{"-m", "statistic", "--mode", "random",
						"--probability", fmt.Sprintf("%.10f", 1/float64(left)), "-j", sep})...))
				} else {
					nat = append(nat, rule(svcChain, join(comment, []string{"-j", sep})...))
				}
			}
		}
	}
	// node ports: what is addressed to the node itself, last
	nat = append(nat, rule(ServicesChain, "-m", "comment", "--comment", `"sax k node ports"`,
		"-m", "addrtype", "--dst-type", "LOCAL", "-j", NodePortsChain))
	t.NAT = table("nat", natChains, nat)
	t.Filter = table("filter", []string{ServicesChain}, filter)
	return t
}

// WithStale adds to the nat table's input the removal of the
// per-service chains the node has (existing) that t no longer does.
func (t Tables) WithStale(existing []string) Tables {
	var stale []string
	for _, c := range existing {
		if (strings.HasPrefix(c, svcPrefix) || strings.HasPrefix(c, sepPrefix)) && !t.Chains[c] {
			stale = append(stale, c)
		}
	}
	if len(stale) == 0 {
		return t
	}
	sort.Strings(stale)
	var decl, del strings.Builder
	for _, c := range stale {
		fmt.Fprintf(&decl, ":%s - [0:0]\n", c) // declared: flushed
		fmt.Fprintf(&del, "-X %s\n", c)
	}
	nat := strings.Replace(t.NAT, "*nat\n", "*nat\n"+decl.String(), 1)
	t.NAT = strings.Replace(nat, "COMMIT\n", del.String()+"COMMIT\n", 1)
	return t
}

// proxied is whether the node routes the service: it has a cluster IP.
func proxied(svc *corev1.Service) bool {
	ip, err := netip.ParseAddr(svc.Spec.ClusterIP)
	return err == nil && ip.Is4() && svc.Spec.Type != corev1.ServiceTypeExternalName
}

func affinitySeconds(svc *corev1.Service) int32 {
	if svc.Spec.SessionAffinity != corev1.ServiceAffinityClientIP {
		return 0
	}
	if c := svc.Spec.SessionAffinityConfig; c != nil && c.ClientIP != nil && c.ClientIP.TimeoutSeconds != nil {
		return *c.ClientIP.TimeoutSeconds
	}
	return corev1.DefaultClientIPServiceAffinitySeconds
}

// readyEndpoints are the ready endpoints that serve sp, by address.
func readyEndpoints(eps []*discoveryv1.EndpointSlice, sp corev1.ServicePort) []endpoint {
	seen := map[endpoint]bool{}
	var out []endpoint
	for _, es := range eps {
		if es.AddressType != discoveryv1.AddressTypeIPv4 {
			continue
		}
		port := int32(-1)
		for _, p := range es.Ports {
			if p.Name != nil && *p.Name == sp.Name && p.Port != nil && (p.Protocol == nil || *p.Protocol == sp.Protocol) {
				port = *p.Port
			}
		}
		if port < 0 {
			continue
		}
		for _, ep := range es.Endpoints {
			if ep.Conditions.Ready != nil && !*ep.Conditions.Ready || len(ep.Addresses) == 0 {
				continue
			}
			e := endpoint{ip: ep.Addresses[0], port: port}
			if !seen[e] {
				seen[e] = true
				out = append(out, e)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, _ := netip.ParseAddr(out[i].ip)
		b, _ := netip.ParseAddr(out[j].ip)
		return a.Less(b) || a == b && out[i].port < out[j].port
	})
	return out
}

// chainName is a chain's name for s: prefix and a hash, as kube-proxy's.
func chainName(prefix, s string) string {
	sum := sha256.Sum256([]byte(s))
	return prefix + base32.StdEncoding.EncodeToString(sum[:])[:16]
}

func rule(chain string, args ...string) string {
	return "-A " + chain + " " + strings.Join(args, " ")
}

func join(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func quote(s string) string { return `"` + strings.ReplaceAll(s, `"`, "") + `"` }

// table is a table's iptables-restore input: declaring its chains
// flushes them, so the rules replace the node's in one step.
func table(name string, chains, rules []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "*%s\n", name)
	for _, c := range chains {
		fmt.Fprintf(&b, ":%s - [0:0]\n", c)
	}
	for _, r := range rules {
		b.WriteString(r + "\n")
	}
	b.WriteString("COMMIT\n")
	return b.String()
}
