package proxy

import (
	"fmt"
	"net/netip"
	"reflect"
	"strconv"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// packet is what the evaluator sends through the node's chains.
type packet struct {
	src, dst    string
	proto       string
	port        int
	established bool
}

// evaluate runs p through filter's PolicyChain as iptables would, for
// the matches and targets PolicyRules writes: whether it passes.
func evaluate(t *testing.T, filter string, p packet) bool {
	t.Helper()
	chains := map[string][][]string{}
	for _, line := range strings.Split(filter, "\n") {
		if strings.HasPrefix(line, "-A ") {
			f := fields(line)
			chains[f[1]] = append(chains[f[1]], f[2:])
		}
	}
	var mark uint64
	var run func(chain string, depth int) string
	run = func(chain string, depth int) string {
		if depth > 10 {
			t.Fatalf("loop at %s", chain)
		}
		for _, r := range chains[chain] {
			target, ok := matches(t, r, p, mark)
			if !ok {
				continue
			}
			switch target[0] {
			case "RETURN":
				return "return"
			case "DROP":
				return "drop"
			case "MARK":
				v, m := maskPair(t, target[2])
				mark = mark&^m ^ v
			default:
				if run(target[0], depth+1) == "drop" {
					return "drop"
				}
			}
		}
		return "return"
	}
	return run(PolicyChain, 0) != "drop"
}

// matches is whether rule r matches p, and its target's words.
func matches(t *testing.T, r []string, p packet, mark uint64) ([]string, bool) {
	t.Helper()
	ok := true
	for i := 0; i < len(r); i++ {
		switch r[i] {
		case "-s", "-d":
			addr := p.src
			if r[i] == "-d" {
				addr = p.dst
			}
			ok = ok && netip.MustParsePrefix(r[i+1]).Contains(netip.MustParseAddr(addr))
			i++
		case "-p":
			ok = ok && r[i+1] == p.proto
			i++
		case "--dport":
			lo, hi, _ := strings.Cut(r[i+1], ":")
			if hi == "" {
				hi = lo
			}
			l, _ := strconv.Atoi(lo)
			h, _ := strconv.Atoi(hi)
			ok = ok && p.port >= l && p.port <= h
			i++
		case "--ctstate":
			ok = ok && p.established
			i++
		case "--mark":
			v, m := maskPair(t, r[i+1])
			ok = ok && mark&m == v
			i++
		case "--comment", "-m":
			i++
		case "-j":
			return r[i+1:], ok
		default:
			t.Fatalf("unknown word %q in %v", r[i], r)
		}
	}
	t.Fatalf("no target in %v", r)
	return nil, false
}

func maskPair(t *testing.T, s string) (uint64, uint64) {
	a, b, _ := strings.Cut(s, "/")
	v, err1 := strconv.ParseUint(a, 0, 64)
	m, err2 := strconv.ParseUint(b, 0, 64)
	if err1 != nil || err2 != nil {
		t.Fatalf("mark %q", s)
	}
	return v, m
}

// fields splits an iptables-restore line, keeping quoted words whole.
func fields(line string) []string {
	var out []string
	for line != "" {
		line = strings.TrimLeft(line, " ")
		if strings.HasPrefix(line, `"`) {
			end := strings.Index(line[1:], `"`) + 1
			out = append(out, line[1:end])
			line = line[end+1:]
			continue
		}
		w, rest, _ := strings.Cut(line, " ")
		if w != "" {
			out = append(out, w)
		}
		line = rest
	}
	return out
}

type podPort struct {
	name string
	port int32
}

func npPod(ns, name, node, ip string, labels map[string]string, ports ...podPort) *corev1.Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: labels},
		Spec:   corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "c"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: ip}}
	for _, pp := range ports {
		p.Spec.Containers[0].Ports = append(p.Spec.Containers[0].Ports,
			corev1.ContainerPort{Name: pp.name, ContainerPort: pp.port, Protocol: corev1.ProtocolTCP})
	}
	return p
}

func npNamespace(name string, labels map[string]string) *corev1.Namespace {
	l := map[string]string{corev1.LabelMetadataName: name}
	for k, v := range labels {
		l[k] = v
	}
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: l}}
}

func sel(kv ...string) *metav1.LabelSelector {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return &metav1.LabelSelector{MatchLabels: m}
}

func policy(name string, pods *metav1.LabelSelector, types []networkingv1.PolicyType, edit func(*networkingv1.NetworkPolicySpec)) *networkingv1.NetworkPolicy {
	np := &networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name},
		Spec: networkingv1.NetworkPolicySpec{PodSelector: *pods, PolicyTypes: types}}
	if edit != nil {
		edit(&np.Spec)
	}
	return np
}

func npPort(proto corev1.Protocol, port intstr.IntOrString, end int32) networkingv1.NetworkPolicyPort {
	p := networkingv1.NetworkPolicyPort{Protocol: &proto, Port: &port}
	if end != 0 {
		p.EndPort = &end
	}
	return p
}

var (
	ingressOnly = []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}
	egressOnly  = []networkingv1.PolicyType{networkingv1.PolicyTypeEgress}
	thisNode    = PolicyNode{Name: "n1", Own: []netip.Addr{netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("10.244.1.1")},
		DNS: netip.MustParseAddrPort("10.244.1.0:53")}
)

// The cluster the cases run in: web and local on this node (n1), the
// rest on n2.
func world() ([]*corev1.Pod, []*corev1.Namespace) {
	pods := []*corev1.Pod{
		npPod("default", "web", "n1", "10.244.1.10", map[string]string{"app": "web"}, podPort{"http", 8080}),
		npPod("default", "local", "n1", "10.244.1.11", map[string]string{"app": "local"}),
		npPod("default", "client", "n2", "10.244.2.20", map[string]string{"role": "client"}, podPort{"metrics", 9100}),
		npPod("default", "other", "n2", "10.244.2.21", map[string]string{"role": "other"}, podPort{"metrics", 9200}),
		npPod("prod", "client", "n2", "10.244.2.30", map[string]string{"role": "client"}),
		npPod("prod", "other", "n2", "10.244.2.31", map[string]string{"role": "other"}),
		// not peers: on the node's network, finished, without an IP
		func() *corev1.Pod {
			p := npPod("default", "hostnet", "n1", "192.0.2.1", map[string]string{"app": "web"})
			p.Spec.HostNetwork = true
			return p
		}(),
		func() *corev1.Pod {
			p := npPod("default", "done", "n2", "10.244.2.99", map[string]string{"role": "client"})
			p.Status.Phase = corev1.PodSucceeded
			return p
		}(),
		npPod("default", "pending", "n1", "", map[string]string{"app": "web"}),
	}
	return pods, []*corev1.Namespace{npNamespace("default", nil), npNamespace("prod", map[string]string{"team": "prod"})}
}

type check struct {
	from, to string
	proto    string
	port     int
	want     bool
}

func tcp(from, to string, port int, want bool) check { return check{from, to, "tcp", port, want} }

func TestPolicyRules(t *testing.T) {
	const (
		web, local, client, other = "10.244.1.10", "10.244.1.11", "10.244.2.20", "10.244.2.21"
		prodClient, prodOther     = "10.244.2.30", "10.244.2.31"
	)
	from := func(peers ...networkingv1.NetworkPolicyPeer) func(*networkingv1.NetworkPolicySpec) {
		return func(s *networkingv1.NetworkPolicySpec) {
			s.Ingress = []networkingv1.NetworkPolicyIngressRule{{From: peers}}
		}
	}
	cases := map[string]struct {
		policies []*networkingv1.NetworkPolicy
		checks   []check
	}{
		"default-deny ingress": {
			policies: []*networkingv1.NetworkPolicy{policy("deny", sel("app", "web"), ingressOnly, nil)},
			checks: []check{tcp(client, web, 8080, false), tcp(local, web, 8080, false), tcp(client, local, 8080, true),
				tcp("192.0.2.1", web, 8080, true), tcp("10.244.1.1", web, 8080, true), // the node: probes
				tcp(web, client, 80, true)},
		},
		"allow from a podSelector": {
			policies: []*networkingv1.NetworkPolicy{
				policy("deny", sel(), ingressOnly, nil),
				policy("clients", sel("app", "web"), ingressOnly, from(networkingv1.NetworkPolicyPeer{PodSelector: sel("role", "client")})),
			},
			checks: []check{tcp(client, web, 8080, true), {client, web, "udp", 53, true}, tcp(other, web, 8080, false),
				tcp(prodClient, web, 8080, false), tcp(client, local, 80, false)},
		},
		"namespaceSelector": {
			policies: []*networkingv1.NetworkPolicy{policy("prod", sel("app", "web"), ingressOnly,
				from(networkingv1.NetworkPolicyPeer{NamespaceSelector: sel("team", "prod")}))},
			checks: []check{tcp(prodClient, web, 80, true), tcp(prodOther, web, 80, true), tcp(client, web, 80, false)},
		},
		"podSelector and namespaceSelector": {
			policies: []*networkingv1.NetworkPolicy{policy("prod-clients", sel("app", "web"), ingressOnly,
				from(networkingv1.NetworkPolicyPeer{NamespaceSelector: sel(corev1.LabelMetadataName, "prod"), PodSelector: sel("role", "client")}))},
			checks: []check{tcp(prodClient, web, 80, true), tcp(prodOther, web, 80, false), tcp(client, web, 80, false)},
		},
		"ipBlock with except": {
			policies: []*networkingv1.NetworkPolicy{policy("block", sel("app", "web"), ingressOnly,
				from(networkingv1.NetworkPolicyPeer{IPBlock: &networkingv1.IPBlock{CIDR: "10.244.2.0/24", Except: []string{"10.244.2.21/32", "10.244.2.28/30"}}}))},
			checks: []check{tcp(client, web, 80, true), tcp(other, web, 80, false), tcp(prodClient, web, 80, false),
				tcp("10.244.2.27", web, 80, true), tcp("10.244.2.32", web, 80, true), tcp("10.244.3.5", web, 80, false)},
		},
		"named ports and endPort": {
			policies: []*networkingv1.NetworkPolicy{policy("ports", sel("app", "web"), ingressOnly, func(s *networkingv1.NetworkPolicySpec) {
				s.Ingress = []networkingv1.NetworkPolicyIngressRule{{Ports: []networkingv1.NetworkPolicyPort{
					npPort(corev1.ProtocolTCP, intstr.FromString("http"), 0),
					npPort(corev1.ProtocolTCP, intstr.FromInt32(9000), 9010),
					npPort(corev1.ProtocolTCP, intstr.FromString("absent"), 0),
					{Protocol: func() *corev1.Protocol { p := corev1.ProtocolSCTP; return &p }()},
				}}}
			})},
			checks: []check{tcp(client, web, 8080, true), tcp(client, web, 9000, true), tcp(client, web, 9010, true),
				tcp(client, web, 9011, false), tcp(client, web, 80, false), {client, web, "udp", 8080, false}, {client, web, "sctp", 7, true}},
		},
		"egress deny with DNS allowed": {
			policies: []*networkingv1.NetworkPolicy{policy("egress", sel("app", "web"), egressOnly, func(s *networkingv1.NetworkPolicySpec) {
				s.Egress = []networkingv1.NetworkPolicyEgressRule{{Ports: []networkingv1.NetworkPolicyPort{
					npPort(corev1.ProtocolUDP, intstr.FromInt32(53), 0), npPort(corev1.ProtocolTCP, intstr.FromInt32(53), 0)}}}
			})},
			checks: []check{tcp(web, client, 80, false), tcp(web, "1.1.1.1", 443, false), {web, "8.8.8.8", "udp", 53, true},
				tcp(web, "8.8.8.8", 53, true), tcp(web, local, 80, false), tcp(client, web, 8080, true)},
		},
		"egress to named ports": {
			policies: []*networkingv1.NetworkPolicy{policy("egress", sel("app", "web"), egressOnly, func(s *networkingv1.NetworkPolicySpec) {
				s.Egress = []networkingv1.NetworkPolicyEgressRule{
					{To: []networkingv1.NetworkPolicyPeer{{PodSelector: sel("role", "client")}},
						Ports: []networkingv1.NetworkPolicyPort{npPort(corev1.ProtocolTCP, intstr.FromString("metrics"), 0)}},
					{To: []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: "203.0.113.0/24"}}},
						Ports: []networkingv1.NetworkPolicyPort{npPort(corev1.ProtocolTCP, intstr.FromString("metrics"), 0)}},
					{Ports: []networkingv1.NetworkPolicyPort{npPort(corev1.ProtocolTCP, intstr.FromString("metrics"), 0)}},
				}
			})},
			checks: []check{tcp(web, client, 9100, true), tcp(web, client, 9200, false), tcp(web, other, 9200, true),
				tcp(web, other, 9100, false), tcp(web, "203.0.113.5", 9100, false)},
		},
		"the node's DNS stays open": {
			policies: []*networkingv1.NetworkPolicy{policy("egress", sel("app", "web"), egressOnly, nil)},
			checks:   []check{{web, "10.244.1.0", "udp", 53, true}, tcp(web, "10.244.1.0", 53, true), tcp(web, "10.244.1.0", 10250, false)},
		},
		"pods not selected stay open": {
			policies: []*networkingv1.NetworkPolicy{policy("none", sel("app", "nothing"), []networkingv1.PolicyType{
				networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress}, nil)},
			checks: []check{tcp(client, web, 80, true), tcp(web, client, 80, true), tcp(local, web, 1, true)},
		},
		"an empty rule allows all": {
			policies: []*networkingv1.NetworkPolicy{
				policy("deny", sel(), ingressOnly, nil),
				policy("all", sel("app", "web"), ingressOnly, func(s *networkingv1.NetworkPolicySpec) {
					s.Ingress = []networkingv1.NetworkPolicyIngressRule{{}}
				}),
			},
			checks: []check{tcp(client, web, 80, true), tcp(client, local, 80, false)},
		},
		"both directions, on the node": {
			policies: []*networkingv1.NetworkPolicy{
				policy("web-out", sel("app", "web"), egressOnly, func(s *networkingv1.NetworkPolicySpec) {
					s.Egress = []networkingv1.NetworkPolicyEgressRule{{To: []networkingv1.NetworkPolicyPeer{{PodSelector: sel("app", "local")}}}}
				}),
				policy("local-in", sel("app", "local"), ingressOnly, from(networkingv1.NetworkPolicyPeer{PodSelector: sel("app", "nobody")})),
			},
			checks: []check{tcp(web, local, 80, false), tcp(web, client, 80, false)},
		},
		"policyTypes from the rules": {
			policies: []*networkingv1.NetworkPolicy{policy("untyped", sel("app", "web"), nil, func(s *networkingv1.NetworkPolicySpec) {
				s.Egress = []networkingv1.NetworkPolicyEgressRule{{To: []networkingv1.NetworkPolicyPeer{{PodSelector: sel("role", "client")}}}}
			})},
			checks: []check{tcp(client, web, 80, false), tcp(web, client, 80, true), tcp(web, other, 80, false)},
		},
	}
	pods, nss := world()
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			tbl := PolicyRules(c.policies, pods, nss, thisNode)
			for _, ch := range c.checks {
				p := packet{src: ch.from, dst: ch.to, proto: ch.proto, port: ch.port}
				if got := evaluate(t, tbl.Filter, p); got != ch.want {
					t.Errorf("%s %s -> %s:%d passes %v, want %v\n%s", ch.proto, ch.from, ch.to, ch.port, got, ch.want, tbl.Filter)
				}
				// replies to what passed (or anything) always do
				p.established = true
				if !evaluate(t, tbl.Filter, p) {
					t.Errorf("a reply %v is dropped", p)
				}
			}
		})
	}
}

func TestPolicyRulesShape(t *testing.T) {
	pods, nss := world()
	deny := policy("deny", sel(), []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress}, nil)
	same := policy("same", sel(), ingressOnly, nil)
	tbl := PolicyRules([]*networkingv1.NetworkPolicy{deny, same}, pods, nss, thisNode)
	if !strings.HasPrefix(tbl.Filter, "*filter\n:"+PolicyChain+" - [0:0]\n") || !strings.HasSuffix(tbl.Filter, "COMMIT\n") {
		t.Fatalf("filter:\n%s", tbl.Filter)
	}
	// only this node's pods have chains, one per direction; twice the
	// same rules don't double them
	var podChains []string
	for c := range tbl.Chains {
		if strings.HasPrefix(c, npIngressPrefix) || strings.HasPrefix(c, npEgressPrefix) {
			podChains = append(podChains, c)
		}
	}
	if len(podChains) != 4 { // web and local, each way
		t.Fatalf("pod chains %v", podChains)
	}
	if n := strings.Count(tbl.Filter, "-A "+chainName(npIngressPrefix, "default/web")+" -m comment --comment \"default/web\" -j DROP"); n != 1 {
		t.Errorf("web's drop %d times:\n%s", n, tbl.Filter)
	}
	for c := range tbl.Chains {
		if len(c) > 28 {
			t.Errorf("chain name %q is too long for iptables", c)
		}
	}
	// the same input, the same output
	if again := PolicyRules([]*networkingv1.NetworkPolicy{same, deny}, pods, nss, thisNode); again.Filter != tbl.Filter {
		t.Errorf("not deterministic:\n%s\n%s", tbl.Filter, again.Filter)
	}
	// no policies: the fixed chains only, which let everything through
	empty := PolicyRules(nil, pods, nss, PolicyNode{Name: "n1"})
	if len(empty.Chains) != 3 || !evaluate(t, empty.Filter, packet{src: "10.244.2.20", dst: "10.244.1.10", proto: "tcp", port: 1}) {
		t.Errorf("empty:\n%s", empty.Filter)
	}
}

func TestPolicyStale(t *testing.T) {
	pods, nss := world()
	tbl := PolicyRules([]*networkingv1.NetworkPolicy{policy("deny", sel("app", "web"), ingressOnly, nil)}, pods, nss, thisNode)
	webIn := chainName(npIngressPrefix, "default/web")
	gone := chainName(npIngressPrefix, "default/gone")
	got := tbl.WithStale([]string{"FORWARD", PolicyChain, webIn, gone, "SAXK-SVC-X", "SAXK-FORWARD"})
	if !strings.Contains(got.Filter, ":"+gone+" - [0:0]\n") || !strings.Contains(got.Filter, "-X "+gone+"\nCOMMIT\n") ||
		strings.Contains(got.Filter, "-X "+webIn) || strings.Contains(got.Filter, "SAXK-SVC-X") || strings.Contains(got.Filter, "-X SAXK-FORWARD") {
		t.Errorf("stale:\n%s", got.Filter)
	}
	if same := tbl.WithStale([]string{webIn}); same.Filter != tbl.Filter {
		t.Error("nothing stale changed the rules")
	}
}

func TestPolicyJumps(t *testing.T) {
	want := []Jump{{"filter", "FORWARD", []string{"-j", PolicyChain}}, {"filter", "INPUT", []string{"-j", PolicyChain}}}
	if got := PolicyJumps(); !reflect.DeepEqual(got, want) {
		t.Errorf("jumps %v", got)
	}
}

func TestSubtract(t *testing.T) {
	p := netip.MustParsePrefix
	cases := []struct {
		cidr   string
		except []string
		want   string
	}{
		{"10.0.0.0/24", nil, "[10.0.0.0/24]"},
		{"10.0.0.0/24", []string{"10.0.0.0/25"}, "[10.0.0.128/25]"},
		{"10.0.0.0/30", []string{"10.0.0.1/32"}, "[10.0.0.0/32 10.0.0.2/31]"},
		{"10.0.0.0/24", []string{"10.0.0.0/16"}, "[]"},
		{"10.0.0.0/24", []string{"10.9.0.0/24"}, "[10.0.0.0/24]"},
		{"10.0.0.7/24", nil, "[10.0.0.0/24]"},
	}
	for _, c := range cases {
		var ex []netip.Prefix
		for _, e := range c.except {
			ex = append(ex, p(e))
		}
		if got := fmt.Sprint(subtract(p(c.cidr).Masked(), ex)); got != c.want {
			t.Errorf("%s - %v = %s, want %s", c.cidr, c.except, got, c.want)
		}
	}
}
