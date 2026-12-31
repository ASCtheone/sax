package proxy

import (
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
)

// NetworkPolicies are enforced in the filter table, on the node that
// hosts the pod: ingress where the destination pod runs, egress where the
// source pod does. The filter table's FORWARD and INPUT hooks come after
// nat's PREROUTING, so traffic to a service is matched by the pod its
// DNAT chose. Traffic between nodes comes over the WireGuard tunnel with
// its pod source addresses, so peers are matched by pod IP.
//
// SAXK-NETPOL (first in FORWARD and INPUT) lets replies through, and the
// node's own traffic (probes; Kubernetes allows the host's), and pods'
// queries to the node's cluster DNS, which is no pod a policy could
// select. Then each isolated pod's chain clears a mark, lets each rule
// that allows the packet set it, and drops the packet unless one did.
const (
	PolicyChain        = "SAXK-NETPOL"
	policyIngressChain = "SAXK-NP-INGRESS"
	policyEgressChain  = "SAXK-NP-EGRESS"
	npPrefix           = "SAXK-NP" // every chain but PolicyChain
	npIngressPrefix    = "SAXK-NPI-"
	npEgressPrefix     = "SAXK-NPE-"
	npSetPrefix        = "SAXK-NPS-"
	// allowMark is set by a rule that allows the packet; masqMark's bit
	// is left alone.
	allowMark = "0x10000"
)

// PolicyNode is what a node's policy rules need besides the objects.
type PolicyNode struct {
	// Name is the node's: its pods are the ones it isolates.
	Name string
	// Own are the node's addresses: what comes from them reaches its pods.
	Own []netip.Addr
	// DNS is the cluster DNS the node serves its pods, if valid.
	DNS netip.AddrPort
}

// PolicyTables are the node's policy rules, as iptables-restore input
// for the filter table, and the chains they have.
type PolicyTables struct {
	Filter string
	Chains map[string]bool
}

// PolicyJumps are the rules from the built-in chains into PolicyChain;
// each must come first, before any rule that accepts.
func PolicyJumps() []Jump {
	return []Jump{
		{"filter", "FORWARD", []string{"-j", PolicyChain}},
		{"filter", "INPUT", []string{"-j", PolicyChain}},
	}
}

// direction is a policy type, with what tells its pods and peers apart.
type direction struct {
	typ          networkingv1.PolicyType
	prefix, main string
	pod, peer    string // the pod's address match, the peer's
}

var (
	ingress = direction{networkingv1.PolicyTypeIngress, npIngressPrefix, policyIngressChain, "-d", "-s"}
	egress  = direction{networkingv1.PolicyTypeEgress, npEgressPrefix, policyEgressChain, "-s", "-d"}
)

// PolicyRules are node's rules for policies, given every pod (for the
// peers' addresses) and namespace (for their labels).
func PolicyRules(policies []*networkingv1.NetworkPolicy, pods []*corev1.Pod, namespaces []*corev1.Namespace, node PolicyNode) PolicyTables {
	b := newPolicyBuilder(pods, namespaces)
	sorted := slices.Clone(policies)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Namespace+"/"+sorted[i].Name < sorted[j].Namespace+"/"+sorted[j].Name
	})
	b.top(node)
	for _, p := range b.local(node.Name) {
		for _, d := range []direction{egress, ingress} {
			if sel := selecting(sorted, p, d.typ, b); len(sel) > 0 {
				b.podChain(p, d, sel)
			}
		}
	}
	return b.tables()
}

// top is PolicyChain: what always passes, then each direction's pods.
func (b *policyBuilder) top(node PolicyNode) {
	b.add(PolicyChain, "-m", "conntrack", "--ctstate", "RELATED,ESTABLISHED", "-j", "RETURN")
	for _, a := range node.Own {
		if a.Is4() {
			b.add(PolicyChain, "-s", a.String()+"/32", "-m", "comment", "--comment", `"sax k host traffic"`, "-j", "RETURN")
		}
	}
	if node.DNS.IsValid() && node.DNS.Addr().Is4() && !node.DNS.Addr().IsUnspecified() {
		for _, proto := range []string{"udp", "tcp"} {
			b.add(PolicyChain, "-d", node.DNS.Addr().String()+"/32", "-p", proto, "-m", proto,
				"--dport", fmt.Sprint(node.DNS.Port()), "-m", "comment", "--comment", `"sax k cluster DNS"`, "-j", "RETURN")
		}
	}
	b.add(PolicyChain, "-j", policyEgressChain)
	b.add(PolicyChain, "-j", policyIngressChain)
	b.declare(policyEgressChain)
	b.declare(policyIngressChain)
}

// selecting are the policies of type typ that select p.
func selecting(policies []*networkingv1.NetworkPolicy, p podAddr, typ networkingv1.PolicyType, b *policyBuilder) []*networkingv1.NetworkPolicy {
	var out []*networkingv1.NetworkPolicy
	for _, np := range policies {
		if np.Namespace == p.pod.Namespace && slices.Contains(policyTypes(&np.Spec), typ) && b.podMatches(&np.Spec.PodSelector, p.pod) {
			out = append(out, np)
		}
	}
	return out
}

// policyTypes are the spec's, or Kubernetes' default: Ingress, and
// Egress if it has egress rules.
func policyTypes(spec *networkingv1.NetworkPolicySpec) []networkingv1.PolicyType {
	if len(spec.PolicyTypes) > 0 {
		return spec.PolicyTypes
	}
	if len(spec.Egress) > 0 {
		return []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress}
	}
	return []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}
}

// podChain isolates p in direction d: what the union of policies' rules
// allows passes, the rest is dropped.
func (b *policyBuilder) podChain(p podAddr, d direction, policies []*networkingv1.NetworkPolicy) {
	key := p.pod.Namespace + "/" + p.pod.Name
	chain := chainName(d.prefix, key)
	b.declare(chain)
	b.add(d.main, d.pod, p.ip.String()+"/32", "-m", "comment", "--comment", quote(key), "-j", chain)
	b.add(chain, "-j", "MARK", "--set-xmark", "0x0/"+allowMark)
	seen := map[string]bool{}
	for _, np := range policies {
		for _, r := range rulesOf(np, d) {
			for _, t := range b.targets(p, d, np.Namespace, r) {
				if line := b.allow(d, t); line != nil && !seen[strings.Join(line, " ")] {
					seen[strings.Join(line, " ")] = true
					b.add(chain, line...)
				}
			}
		}
	}
	b.add(chain, "-m", "mark", "--mark", allowMark+"/"+allowMark, "-j", "RETURN")
	b.add(chain, "-m", "comment", "--comment", quote(key), "-j", "DROP")
}

// policyRule is an ingress or egress rule: its peers and ports.
type policyRule struct {
	peers []networkingv1.NetworkPolicyPeer
	ports []networkingv1.NetworkPolicyPort
}

func rulesOf(np *networkingv1.NetworkPolicy, d direction) []policyRule {
	var out []policyRule
	if d.typ == networkingv1.PolicyTypeIngress {
		for _, r := range np.Spec.Ingress {
			out = append(out, policyRule{r.From, r.Ports})
		}
		return out
	}
	for _, r := range np.Spec.Egress {
		out = append(out, policyRule{r.To, r.Ports})
	}
	return out
}

// target is traffic a rule allows: a protocol and ports ("" any), to or
// from any address, or those in nets.
type target struct {
	proto, ports string
	any          bool
	nets         []netip.Prefix
}

// allow is the pod chain's rule that marks t's traffic, nil if none can
// match it.
func (b *policyBuilder) allow(d direction, t target) []string {
	var line []string
	if t.proto != "" {
		line = append(line, "-p", t.proto)
		if t.ports != "" {
			line = append(line, "-m", t.proto, "--dport", t.ports)
		}
	}
	if t.any {
		return append(line, "-j", "MARK", "--set-xmark", allowMark+"/"+allowMark)
	}
	if len(t.nets) == 0 {
		return nil
	}
	return append(line, "-j", b.set(d, t.nets))
}

// set is a chain that marks traffic from (ingress) or to (egress) nets:
// the same nets, the same chain.
func (b *policyBuilder) set(d direction, nets []netip.Prefix) string {
	nets = sortedNets(nets)
	var key strings.Builder
	key.WriteString(string(d.typ))
	for _, n := range nets {
		key.WriteString(" " + n.String())
	}
	chain := chainName(npSetPrefix, key.String())
	if b.chains[chain] {
		return chain
	}
	b.declare(chain)
	for _, n := range nets {
		b.add(chain, d.peer, n.String(), "-j", "MARK", "--set-xmark", allowMark+"/"+allowMark)
	}
	return chain
}

func sortedNets(nets []netip.Prefix) []netip.Prefix {
	out := slices.Clone(nets)
	slices.SortFunc(out, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	return slices.Compact(out)
}

// WithStale adds the removal of the policy chains the node has
// (existing) that t no longer does: a deleted policy leaves none.
func (t PolicyTables) WithStale(existing []string) PolicyTables {
	var stale []string
	for _, c := range existing {
		if strings.HasPrefix(c, npPrefix) && !t.Chains[c] {
			stale = append(stale, c)
		}
	}
	if len(stale) == 0 {
		return t
	}
	sort.Strings(stale)
	var decl, del strings.Builder
	for _, c := range stale {
		fmt.Fprintf(&decl, ":%s - [0:0]\n", c) // declared: flushed, so nothing jumps to it
		fmt.Fprintf(&del, "-X %s\n", c)
	}
	f := strings.Replace(t.Filter, "*filter\n", "*filter\n"+decl.String(), 1)
	t.Filter = strings.Replace(f, "COMMIT\n", del.String()+"COMMIT\n", 1)
	return t
}

// policyBuilder collects the chains and rules.
type policyBuilder struct {
	peers
	order  []string
	chains map[string]bool
	rules  []string
}

func newPolicyBuilder(pods []*corev1.Pod, namespaces []*corev1.Namespace) *policyBuilder {
	b := &policyBuilder{peers: newPeers(pods, namespaces), chains: map[string]bool{}}
	b.declare(PolicyChain)
	return b
}

func (b *policyBuilder) declare(chain string) {
	if !b.chains[chain] {
		b.chains[chain] = true
		b.order = append(b.order, chain)
	}
}

func (b *policyBuilder) add(chain string, args ...string) {
	b.rules = append(b.rules, rule(chain, args...))
}

func (b *policyBuilder) tables() PolicyTables {
	return PolicyTables{Filter: table("filter", b.order, b.rules), Chains: b.chains}
}
