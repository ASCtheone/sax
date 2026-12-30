package proxy

import (
	"net/netip"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

var podCIDR = netip.MustParsePrefix("10.244.0.0/24")

func service(name, ip string, nodePort int32, affinity bool) *corev1.Service {
	s := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}, Spec: corev1.ServiceSpec{
		Type: corev1.ServiceTypeClusterIP, ClusterIP: ip,
		Ports: []corev1.ServicePort{{Name: "http", Port: 80, Protocol: corev1.ProtocolTCP, NodePort: nodePort}}}}
	if nodePort != 0 {
		s.Spec.Type = corev1.ServiceTypeNodePort
	}
	if affinity {
		s.Spec.SessionAffinity = corev1.ServiceAffinityClientIP
	}
	return s
}

func slice(svc string, port int32, ready map[string]bool) *discoveryv1.EndpointSlice {
	name, proto := "http", corev1.ProtocolTCP
	es := &discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{Name: svc + "-x", Namespace: "default",
		Labels: map[string]string{discoveryv1.LabelServiceName: svc}}, AddressType: discoveryv1.AddressTypeIPv4,
		Ports: []discoveryv1.EndpointPort{{Name: &name, Port: &port, Protocol: &proto}}}
	for ip, r := range ready {
		r := r
		es.Endpoints = append(es.Endpoints, discoveryv1.Endpoint{Addresses: []string{ip}, Conditions: discoveryv1.EndpointConditions{Ready: &r}})
	}
	return es
}

func has(t *testing.T, where, s string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(s, w) {
			t.Errorf("%s lacks %q:\n%s", where, w, s)
		}
	}
}

func TestRules(t *testing.T) {
	web := service("web", "10.96.0.2", 30080, false)
	sticky := service("sticky", "10.96.0.3", 0, true)
	empty := service("empty", "10.96.0.4", 30081, false)
	headless := service("db", "None", 0, false)
	ext := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "ext", Namespace: "default"}, Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeExternalName}}
	tbl := Rules([]*corev1.Service{web, sticky, empty, headless, ext}, []*discoveryv1.EndpointSlice{
		slice("web", 8080, map[string]bool{"10.244.1.5": true, "10.244.0.9": true, "10.244.0.10": false}),
		slice("sticky", 9000, map[string]bool{"10.244.0.20": true}),
		slice("empty", 80, map[string]bool{"10.244.0.30": false}),
	}, podCIDR)
	svcWeb := chainName(svcPrefix, "default/web:http")
	sep := chainName(sepPrefix, "default/web:http 10.244.0.9:8080")
	has(t, "nat", tbl.NAT,
		"*nat\n:SAXK-SERVICES - [0:0]\n",
		`-A SAXK-SERVICES -m comment --comment "default/web:http" ! -s 10.244.0.0/24 -d 10.96.0.2/32 -p tcp -m tcp --dport 80 -j SAXK-MARK-MASQ`,
		`-A SAXK-SERVICES -m comment --comment "default/web:http" -d 10.96.0.2/32 -p tcp -m tcp --dport 80 -j `+svcWeb,
		`-A SAXK-NODEPORTS -m comment --comment "default/web:http" -p tcp -m tcp --dport 30080 -j SAXK-MARK-MASQ`,
		"-A "+svcWeb+` -m comment --comment "default/web:http" -m statistic --mode random --probability 0.5000000000 -j `+sep,
		"-A "+sep+` -m comment --comment "default/web:http" -s 10.244.0.9/32 -j SAXK-MARK-MASQ`,
		"-A "+sep+` -m comment --comment "default/web:http" -p tcp -m tcp -j DNAT --to-destination 10.244.0.9:8080`,
		"--to-destination 10.244.1.5:8080",
		"-m recent --name SAXK-SEP-", "--rcheck --seconds 10800 --reap",
		"-A SAXK-SERVICES -m comment --comment \"sax k node ports\" -m addrtype --dst-type LOCAL -j SAXK-NODEPORTS\nCOMMIT\n",
		"-A SAXK-POSTROUTING -j MARK --xor-mark 0x4000")
	if strings.Contains(tbl.NAT, "10.244.0.10") || strings.Contains(tbl.NAT, "None") || strings.Contains(tbl.NAT, "10.96.0.4") {
		t.Errorf("not-ready, headless or endpoint-less services in nat:\n%s", tbl.NAT)
	}
	has(t, "filter", tbl.Filter,
		`-A SAXK-SERVICES -m comment --comment "default/empty:http" -d 10.96.0.4/32 -p tcp -m tcp --dport 80 -j REJECT`,
		`--dst-type LOCAL -p tcp -m tcp --dport 30081 -j REJECT`)
	if len(tbl.Chains) != 5 || !tbl.Chains[svcWeb] || !tbl.Chains[sep] {
		t.Errorf("chains %v", tbl.Chains)
	}
	// the endpoints' order doesn't change the rules
	again := Rules([]*corev1.Service{empty, ext, headless, sticky, web}, []*discoveryv1.EndpointSlice{
		slice("empty", 80, map[string]bool{"10.244.0.30": false}),
		slice("sticky", 9000, map[string]bool{"10.244.0.20": true}),
		slice("web", 8080, map[string]bool{"10.244.0.10": false, "10.244.0.9": true, "10.244.1.5": true}),
	}, podCIDR)
	if again.NAT != tbl.NAT || again.Filter != tbl.Filter {
		t.Error("rules depend on order")
	}
}

func TestReadyEndpoints(t *testing.T) {
	sp := corev1.ServicePort{Name: "http", Protocol: corev1.ProtocolTCP}
	a := slice("web", 8080, map[string]bool{"10.0.0.2": true})
	b := slice("web", 8080, map[string]bool{"10.0.0.2": true, "10.0.0.1": true}) // a duplicate
	v6 := slice("web", 8080, map[string]bool{"fd00::1": true})
	v6.AddressType = discoveryv1.AddressTypeIPv6
	other := slice("web", 9090, map[string]bool{"10.0.0.9": true})
	n := "metrics"
	other.Ports[0].Name = &n
	got := readyEndpoints([]*discoveryv1.EndpointSlice{a, b, v6, other}, sp)
	if len(got) != 2 || got[0].ip != "10.0.0.1" || got[1].ip != "10.0.0.2" || got[0].port != 8080 {
		t.Fatalf("endpoints %+v", got)
	}
}

func TestWithStale(t *testing.T) {
	tbl := Rules([]*corev1.Service{service("web", "10.96.0.2", 0, false)},
		[]*discoveryv1.EndpointSlice{slice("web", 80, map[string]bool{"10.244.0.2": true})}, podCIDR)
	if same := tbl.WithStale([]string{"KUBE-SERVICES", ServicesChain}); same.NAT != tbl.NAT {
		t.Error("nothing stale, yet changed")
	}
	live := chainName(svcPrefix, "default/web:http")
	got := tbl.WithStale([]string{"SAXK-SVC-OLD", live, "SAXK-SEP-OLD"}).NAT
	has(t, "nat", got, "*nat\n:SAXK-SEP-OLD - [0:0]\n:SAXK-SVC-OLD - [0:0]\n", "-X SAXK-SEP-OLD\n-X SAXK-SVC-OLD\nCOMMIT\n")
	if strings.Contains(got, "-X "+live) {
		t.Error("removed a live chain")
	}
	if len(Jumps()) != 6 || Jumps()[2].Chain != "POSTROUTING" || Jumps()[2].Args[len(Jumps()[2].Args)-1] != PostroutingChain {
		t.Errorf("jumps %v", Jumps())
	}
	timeout := int32(60)
	s := service("s", "10.96.0.9", 0, true)
	s.Spec.SessionAffinityConfig = &corev1.SessionAffinityConfig{ClientIP: &corev1.ClientIPConfig{TimeoutSeconds: &timeout}}
	if affinitySeconds(s) != 60 {
		t.Error("affinity timeout")
	}
}
