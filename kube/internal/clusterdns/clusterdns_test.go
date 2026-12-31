package clusterdns

import (
	"context"
	"net"
	"testing"

	"github.com/miekg/dns"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	discoverylisters "k8s.io/client-go/listers/discovery/v1"
	"k8s.io/client-go/tools/cache"
)

func listers(t *testing.T, objs ...any) (corelisters.ServiceLister, discoverylisters.EndpointSliceLister) {
	t.Helper()
	svcs := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	slices := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	for _, o := range objs {
		switch o.(type) {
		case *corev1.Service:
			_ = svcs.Add(o)
		default:
			_ = slices.Add(o)
		}
	}
	return corelisters.NewServiceLister(svcs), discoverylisters.NewEndpointSliceLister(slices)
}

func service(name, ip string, ports ...corev1.ServicePort) *corev1.Service {
	return &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeClusterIP, ClusterIP: ip, Ports: ports}}
}

func slice(svc string, eps ...discoveryv1.Endpoint) *discoveryv1.EndpointSlice {
	return &discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{Name: svc + "-x", Namespace: "default",
		Labels: map[string]string{discoveryv1.LabelServiceName: svc}}, AddressType: discoveryv1.AddressTypeIPv4, Endpoints: eps}
}

func ep(ip string, ready bool, hostname string) discoveryv1.Endpoint {
	e := discoveryv1.Endpoint{Addresses: []string{ip}, Conditions: discoveryv1.EndpointConditions{Ready: &ready}}
	if hostname != "" {
		e.Hostname = &hostname
	}
	return e
}

// serve runs s on loopback; upstream answers what s forwards.
func serve(t *testing.T, s *Server) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", pc.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, pc, l) }()
	t.Cleanup(func() { cancel(); <-done })
	return pc.LocalAddr().String()
}

func ask(t *testing.T, addr, name string, qtype uint16, network string) *dns.Msg {
	t.Helper()
	m := new(dns.Msg)
	m.SetQuestion(name, qtype)
	c := &dns.Client{Net: network}
	var resp *dns.Msg
	var err error
	for range 20 { // the server may still be starting
		if resp, _, err = c.Exchange(m, addr); err == nil {
			return resp
		}
	}
	t.Fatalf("%s %s: %v", name, dns.TypeToString[qtype], err)
	return nil
}

func answers(m *dns.Msg) []string {
	var out []string
	for _, rr := range m.Answer {
		switch r := rr.(type) {
		case *dns.A:
			out = append(out, r.A.String())
		case *dns.CNAME:
			out = append(out, "CNAME "+r.Target)
		case *dns.SRV:
			out = append(out, "SRV "+r.Target+" "+string(rune('0'+r.Port%10)))
		case *dns.PTR:
			out = append(out, "PTR "+r.Ptr)
		}
	}
	return out
}

func TestClusterNames(t *testing.T) {
	// an upstream that answers every name with 192.0.2.1
	up := dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(r)
		m.Answer = []dns.RR{&dns.A{Hdr: hdr(r.Question[0].Name, dns.TypeA), A: net.ParseIP("192.0.2.1")}}
		_ = w.WriteMsg(m)
	})
	upSrv := &dns.Server{Addr: "127.0.0.1:0", Net: "udp", Handler: up}
	started := make(chan struct{})
	upSrv.NotifyStartedFunc = func() { close(started) }
	go func() { _ = upSrv.ListenAndServe() }()
	<-started
	t.Cleanup(func() { _ = upSrv.Shutdown() })

	headless := service("db", corev1.ClusterIPNone)
	ext := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "ext", Namespace: "default"},
		Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeExternalName, ExternalName: "db.example.com"}}
	svcs, slices := listers(t,
		service("web", "10.96.0.2", corev1.ServicePort{Name: "http", Port: 80, Protocol: corev1.ProtocolTCP}),
		headless, ext,
		slice("db", ep("10.244.1.3", true, "db-0"), ep("10.244.0.9", true, ""), ep("10.244.0.8", false, "")),
	)
	addr := serve(t, New("", svcs, slices, []string{upSrv.PacketConn.LocalAddr().String()}))
	for _, c := range []struct {
		name  string
		qtype uint16
		want  []string
		rcode int
	}{
		{"web.default.svc.cluster.local.", dns.TypeA, []string{"10.96.0.2"}, dns.RcodeSuccess},
		{"WEB.Default.SVC.cluster.local.", dns.TypeA, []string{"10.96.0.2"}, dns.RcodeSuccess},
		{"web.default.svc.cluster.local.", dns.TypeAAAA, nil, dns.RcodeSuccess},
		{"web.default.svc.cluster.local.", dns.TypeSRV, []string{"SRV web.default.svc.cluster.local. 0"}, dns.RcodeSuccess},
		{"_http._tcp.web.default.svc.cluster.local.", dns.TypeSRV, []string{"SRV web.default.svc.cluster.local. 0"}, dns.RcodeSuccess},
		{"_http._udp.web.default.svc.cluster.local.", dns.TypeSRV, nil, dns.RcodeNameError},
		{"db.default.svc.cluster.local.", dns.TypeA, []string{"10.244.0.9", "10.244.1.3"}, dns.RcodeSuccess},
		{"db-0.db.default.svc.cluster.local.", dns.TypeA, []string{"10.244.1.3"}, dns.RcodeSuccess},
		{"db-1.db.default.svc.cluster.local.", dns.TypeA, nil, dns.RcodeNameError},
		{"ext.default.svc.cluster.local.", dns.TypeA, []string{"CNAME db.example.com."}, dns.RcodeSuccess},
		{"10-244-0-5.default.pod.cluster.local.", dns.TypeA, []string{"10.244.0.5"}, dns.RcodeSuccess},
		{"nonsense.default.pod.cluster.local.", dns.TypeA, nil, dns.RcodeNameError},
		{"nope.default.svc.cluster.local.", dns.TypeA, nil, dns.RcodeNameError},
		{"svc.cluster.local.", dns.TypeA, nil, dns.RcodeSuccess},
		{"cluster.local.", dns.TypeSOA, nil, dns.RcodeSuccess},
		{"2.0.96.10.in-addr.arpa.", dns.TypePTR, []string{"PTR web.default.svc.cluster.local."}, dns.RcodeSuccess},
		{"example.com.", dns.TypeA, []string{"192.0.2.1"}, dns.RcodeSuccess},
		{"9.9.9.9.in-addr.arpa.", dns.TypePTR, []string{"192.0.2.1"}, dns.RcodeSuccess}, // forwarded
	} {
		m := ask(t, addr, c.name, c.qtype, "udp")
		if got := answers(m); m.Rcode != c.rcode || len(got) != len(c.want) || len(got) > 0 && got[0] != c.want[0] ||
			len(got) > 1 && got[1] != c.want[1] {
			t.Errorf("%s %s: rcode %d %v, want %d %v", c.name, dns.TypeToString[c.qtype], m.Rcode, got, c.rcode, c.want)
		}
	}
	if m := ask(t, addr, "web.default.svc.cluster.local.", dns.TypeA, "tcp"); len(m.Answer) != 1 {
		t.Errorf("over TCP: %v", m)
	}
}

func TestNoUpstream(t *testing.T) {
	svcs, slices := listers(t)
	addr := serve(t, New("example.internal", svcs, slices, []string{"127.0.0.1:1"}))
	if m := ask(t, addr, "example.com.", dns.TypeA, "udp"); m.Rcode != dns.RcodeServerFailure {
		t.Errorf("rcode %d", m.Rcode)
	}
	if m := ask(t, addr, "nope.default.svc.example.internal.", dns.TypeA, "udp"); m.Rcode != dns.RcodeNameError {
		t.Errorf("own domain: rcode %d", m.Rcode)
	}
}

func TestUpstreams(t *testing.T) {
	conf := "# x\nnameserver 127.0.0.53\nnameserver 192.0.2.53\nsearch example.com\nnameserver bogus\nnameserver 198.51.100.53\n"
	got := Upstreams(conf)
	if len(got) != 2 || got[0] != "192.0.2.53:53" || got[1] != "198.51.100.53:53" {
		t.Errorf("upstreams %v", got)
	}
	if got := LoopbackUpstreams(conf + "nameserver ::1\n"); len(got) != 2 || got[0] != "127.0.0.53:53" || got[1] != "[::1]:53" {
		t.Errorf("loopback upstreams %v", got)
	}
}
