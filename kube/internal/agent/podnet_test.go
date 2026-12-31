package agent

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/asc/sax/kube/internal/proxy"
	"github.com/asc/sax/kube/internal/testcluster"
)

// fakeHostNet records the plans it is given.
type fakeHostNet struct {
	mu     sync.Mutex
	plans  []NetPlan
	tables []proxy.Tables
	upErr  error
}

func (f *fakeHostNet) Up(context.Context) (Tunnel, error) {
	return Tunnel{PublicKey: "a2V5", Port: 51820}, f.upErr
}

func (f *fakeHostNet) Sync(_ context.Context, p NetPlan) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.plans = append(f.plans, p)
	return nil
}

func (f *fakeHostNet) Services(_ context.Context, t proxy.Tables) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tables = append(f.tables, t)
	return nil
}

func (f *fakeHostNet) lastTables() proxy.Tables {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.tables) == 0 {
		return proxy.Tables{}
	}
	return f.tables[len(f.tables)-1]
}

func (f *fakeHostNet) last() (NetPlan, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.plans) == 0 {
		return NetPlan{}, false
	}
	return f.plans[len(f.plans)-1], true
}

func setPodCIDR(e *env, name, cidr string) {
	e.t.Helper()
	patch := fmt.Sprintf(`{"spec":{"podCIDR":%q,"podCIDRs":[%q]}}`, cidr, cidr)
	if _, err := e.client.CoreV1().Nodes().Patch(e.ctx, name, types.MergePatchType, []byte(patch), metav1.PatchOptions{}); err != nil {
		e.t.Fatal(err)
	}
}

func TestPodNetwork(t *testing.T) {
	hn := &fakeHostNet{}
	e := startWith(t, func(e *env) { e.podNet = hn })
	e.eventually("the tunnel is published", func() error {
		n, err := e.client.CoreV1().Nodes().Get(e.ctx, node, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if n.Annotations[AnnotationTunnelKey] != "a2V5" || n.Annotations[AnnotationTunnelPort] != "51820" {
			return fmt.Errorf("annotations %v", n.Annotations)
		}
		return nil
	})
	setPodCIDR(e, node, "10.244.3.0/24")
	// a peer with a tunnel, and one without
	for _, peer := range []corev1.Node{
		{ObjectMeta: metav1.ObjectMeta{Name: "peer", Annotations: map[string]string{AnnotationTunnelKey: "cGVlcg==", AnnotationTunnelPort: "51821"}},
			Spec:   corev1.NodeSpec{PodCIDR: "10.244.4.0/24"},
			Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "192.0.2.11"}}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "quiet"}, Spec: corev1.NodeSpec{PodCIDR: "10.244.5.0/24"}},
	} {
		if _, err := e.client.CoreV1().Nodes().Create(e.ctx, &peer, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	e.eventually("the peer's route", func() error {
		p, ok := hn.last()
		if !ok || len(p.Peers) != 1 || len(p.PodNets) != 3 {
			return fmt.Errorf("plan %+v", p)
		}
		return nil
	})
	p, _ := hn.last()
	want := Peer{Node: "peer", PublicKey: "cGVlcg==", Endpoint: netip.MustParseAddrPort("192.0.2.11:51821"), PodCIDR: netip.MustParsePrefix("10.244.4.0/24")}
	if p.Peers[0] != want || p.PodCIDR.String() != "10.244.3.0/24" || p.Bridge != PodBridge {
		t.Fatalf("plan %+v", p)
	}
	e.engine.mu.Lock()
	n := e.engine.networks[PodNetworkName]
	e.engine.mu.Unlock()
	if n.Subnet.String() != "10.244.3.0/24" || n.Gateway.String() != "10.244.3.1" || n.Bridge != PodBridge || n.MTU != DefaultTunnelMTU {
		t.Fatalf("network %+v", n)
	}
	e.create(simple("web", "app"))
	got := e.waitPod("web", "running", phase(corev1.PodRunning))
	if ip, err := netip.ParseAddr(got.Status.PodIP); err != nil || !netip.MustParsePrefix("10.244.3.0/24").Contains(ip) {
		t.Fatalf("pod IP %q", got.Status.PodIP)
	}
	for _, s := range e.engine.running(sandboxName) {
		if s.NetworkMode != PodNetworkName {
			t.Errorf("sandbox on %q", s.NetworkMode)
		}
	}
	// the pod's resolv.conf: the cluster DNS, then the node's search
	app := e.engine.running("c0")
	if len(app) == 0 {
		t.Fatal("no app container")
	}
	var conf string
	for _, b := range app[0].Binds {
		if strings.HasSuffix(b, ":/etc/resolv.conf:ro") {
			data, err := os.ReadFile(strings.TrimSuffix(b, ":/etc/resolv.conf:ro"))
			if err != nil {
				t.Fatal(err)
			}
			conf = string(data)
		}
	}
	if conf != "nameserver 127.0.0.1\nsearch default.svc.cluster.local svc.cluster.local cluster.local corp.example.com\noptions ndots:5\n" {
		t.Errorf("resolv.conf %q", conf)
	}
	// services: their rules, with the node's pod CIDR
	svc, err := e.client.CoreV1().Services("default").Create(e.ctx, &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "web"},
		Spec: corev1.ServiceSpec{Selector: map[string]string{"app": "web"}, Ports: []corev1.ServicePort{{Name: "http", Port: 80}}}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ready, name, port := true, "http", int32(80)
	if _, err := e.client.DiscoveryV1().EndpointSlices("default").Create(e.ctx, &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{Name: "web-1", Labels: map[string]string{discoveryv1.LabelServiceName: "web"}}, AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints: []discoveryv1.Endpoint{{Addresses: []string{got.Status.PodIP}, Conditions: discoveryv1.EndpointConditions{Ready: &ready}}},
		Ports:     []discoveryv1.EndpointPort{{Name: &name, Port: &port}}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	e.eventually("the service's rules", func() error {
		nat := hn.lastTables().NAT
		if !strings.Contains(nat, "-d "+svc.Spec.ClusterIP+"/32") || !strings.Contains(nat, "--to-destination "+got.Status.PodIP+":80") ||
			!strings.Contains(nat, "! -s 10.244.3.0/24") {
			return fmt.Errorf("nat %s", nat)
		}
		return nil
	})
	// a host port: the node's iptables publish it, not the engine
	hp := simple("hp", "app")
	hp.Spec.Containers[0].Ports = []corev1.ContainerPort{{ContainerPort: 80, HostPort: 8080, HostIP: "127.0.0.1", Protocol: corev1.ProtocolTCP}}
	e.create(hp)
	hpPod := e.waitPod("hp", "running", phase(corev1.PodRunning))
	e.eventually("the host port's rule", func() error {
		if nat := hn.lastTables().NAT; !strings.Contains(nat, "--dport 8080 -d 127.0.0.1/32 -j DNAT --to-destination "+hpPod.Status.PodIP+":80") {
			return fmt.Errorf("nat %s", nat)
		}
		return nil
	})
	for _, s := range e.engine.running(sandboxName) {
		if len(s.Ports) != 0 {
			t.Errorf("the engine publishes %v", s.Ports)
		}
	}
	// a hostNetwork pod: on the node's network, with the node's address
	hn2 := simple("hostnet", "app")
	hn2.Spec.HostNetwork = true
	e.create(hn2)
	hostPod := e.waitPod("hostnet", "running", phase(corev1.PodRunning))
	if hostPod.Status.PodIP == "" || hostPod.Status.PodIP != hostPod.Status.HostIP {
		t.Errorf("hostNetwork pod IP %q, host %q", hostPod.Status.PodIP, hostPod.Status.HostIP)
	}
	var onHost int
	for _, s := range e.engine.running(sandboxName) {
		if s.NetworkMode == "host" {
			onHost++
			if s.Hostname != "" {
				t.Errorf("a host network sandbox named %q", s.Hostname)
			}
		}
	}
	if onHost != 1 {
		t.Errorf("%d sandboxes on the host network", onHost)
	}
}

func TestPodNetworkDown(t *testing.T) {
	hn := &fakeHostNet{upErr: errors.New("no tunnel")}
	a, err := New(testcluster.Start(t), newFakeEngine(), Options{NodeName: node, Listen: "", PodNetwork: hn})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "no tunnel") {
		t.Fatalf("Run: %v", err)
	}
}

func TestNetChanged(t *testing.T) {
	n := &corev1.Node{Spec: corev1.NodeSpec{PodCIDR: "10.244.0.0/24"}}
	beat := n.DeepCopy()
	beat.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady}}
	keyed := n.DeepCopy()
	keyed.Annotations = map[string]string{AnnotationTunnelKey: "k"}
	moved := n.DeepCopy()
	moved.Status.Addresses = []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "192.0.2.9"}}
	if netChanged(n, beat) || !netChanged(n, keyed) || !netChanged(n, moved) {
		t.Error("netChanged")
	}
}

func TestNetPlan(t *testing.T) {
	addr := func(typ corev1.NodeAddressType, ip string) []corev1.NodeAddress {
		return []corev1.NodeAddress{{Type: typ, Address: ip}}
	}
	tun := map[string]string{AnnotationTunnelKey: "k", AnnotationTunnelPort: "51820"}
	nodes := []corev1.Node{
		{ObjectMeta: metav1.ObjectMeta{Name: "self", Annotations: tun}, Spec: corev1.NodeSpec{PodCIDR: "10.244.0.0/24"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "z", Annotations: tun}, Spec: corev1.NodeSpec{PodCIDR: "10.244.2.0/24"},
			Status: corev1.NodeStatus{Addresses: addr(corev1.NodeExternalIP, "198.51.100.2")}},
		{ObjectMeta: metav1.ObjectMeta{Name: "a", Annotations: tun}, Spec: corev1.NodeSpec{PodCIDR: "10.244.1.0/24"},
			Status: corev1.NodeStatus{Addresses: append(addr(corev1.NodeHostName, "a"), addr(corev1.NodeInternalIP, "192.0.2.1")...)}},
		{ObjectMeta: metav1.ObjectMeta{Name: "badport", Annotations: map[string]string{AnnotationTunnelKey: "k", AnnotationTunnelPort: "99999"}},
			Spec: corev1.NodeSpec{PodCIDR: "10.244.3.0/24"}, Status: corev1.NodeStatus{Addresses: addr(corev1.NodeInternalIP, "192.0.2.3")}},
		{ObjectMeta: metav1.ObjectMeta{Name: "noaddr", Annotations: tun}, Spec: corev1.NodeSpec{PodCIDR: "10.244.4.0/24"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "nocidr", Annotations: tun}, Status: corev1.NodeStatus{Addresses: addr(corev1.NodeInternalIP, "192.0.2.5")}},
	}
	p := netPlan("self", netip.MustParsePrefix("10.244.0.0/24"), nodes)
	if len(p.Peers) != 2 || p.Peers[0].Node != "a" || p.Peers[0].Endpoint.String() != "192.0.2.1:51820" ||
		p.Peers[1].Node != "z" || p.Peers[1].Endpoint.String() != "198.51.100.2:51820" {
		t.Fatalf("peers %+v", p.Peers)
	}
	if len(p.PodNets) != 5 || p.PodNets[0].String() != "10.244.0.0/24" || p.PodNets[4].String() != "10.244.4.0/24" {
		t.Fatalf("pod nets %v", p.PodNets)
	}
	// a node behind NAT: a peer without an endpoint, address or not
	nat := map[string]string{AnnotationTunnelKey: "k", AnnotationTunnelPort: "51820", AnnotationBehindNAT: "true"}
	p = netPlan("self", netip.MustParsePrefix("10.244.0.0/24"), []corev1.Node{
		{ObjectMeta: metav1.ObjectMeta{Name: "mac", Annotations: nat}, Spec: corev1.NodeSpec{PodCIDR: "10.244.6.0/24"},
			Status: corev1.NodeStatus{Addresses: addr(corev1.NodeInternalIP, "10.244.6.0")}},
		{ObjectMeta: metav1.ObjectMeta{Name: "mac2", Annotations: nat}, Spec: corev1.NodeSpec{PodCIDR: "10.244.7.0/24"}},
	})
	if len(p.Peers) != 2 || p.Peers[0].Endpoint.IsValid() || p.Peers[1].Endpoint.IsValid() || p.Peers[0].PodCIDR.String() != "10.244.6.0/24" {
		t.Fatalf("NAT peers %+v", p.Peers)
	}
	if !netChanged(&corev1.Node{}, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{AnnotationBehindNAT: "true"}}}) {
		t.Error("behind NAT is a change")
	}
}

func TestPodNetworkBehindNAT(t *testing.T) {
	hn := &fakeHostNet{}
	e := startWith(t, func(e *env) {
		e.podNet = hn
		e.options = func(o *Options) { o.BehindNAT = true }
	})
	setPodCIDR(e, node, "10.244.3.0/24")
	e.eventually("the node's address is its tunnel's", func() error {
		n, err := e.client.CoreV1().Nodes().Get(e.ctx, node, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if n.Annotations[AnnotationBehindNAT] != "true" {
			return fmt.Errorf("annotations %v", n.Annotations)
		}
		for _, a := range n.Status.Addresses {
			if a.Type == corev1.NodeInternalIP && a.Address == "10.244.3.0" {
				return nil
			}
		}
		return fmt.Errorf("addresses %v", n.Status.Addresses)
	})
	e.create(simple("web", "app"))
	if got := e.waitPod("web", "running", phase(corev1.PodRunning)); got.Status.HostIP != "10.244.3.0" {
		t.Fatalf("host IP %q", got.Status.HostIP)
	}
}
