package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"net/netip"
)

func TestResolvConf(t *testing.T) {
	host := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(host, []byte("nameserver 192.0.2.53\nsearch corp.example.com. .\noptions edns0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &Agent{opts: Options{ClusterDomain: "cluster.local", ResolvConf: host}, dnsAddr: netip.MustParseAddrPort("10.244.0.0:53")}
	two := "2"
	for name, c := range map[string]struct {
		spec corev1.PodSpec
		want string
	}{
		"cluster first": {corev1.PodSpec{}, "nameserver 10.244.0.0\nsearch ns.svc.cluster.local svc.cluster.local cluster.local corp.example.com\noptions ndots:5\n"},
		"host network":  {corev1.PodSpec{HostNetwork: true}, ""},
		"default":       {corev1.PodSpec{DNSPolicy: corev1.DNSDefault}, ""},
		"host network, cluster first": {corev1.PodSpec{HostNetwork: true, DNSPolicy: corev1.DNSClusterFirstWithHostNet},
			"nameserver 10.244.0.0\nsearch ns.svc.cluster.local svc.cluster.local cluster.local corp.example.com\noptions ndots:5\n"},
		"default with config": {corev1.PodSpec{DNSPolicy: corev1.DNSDefault, DNSConfig: &corev1.PodDNSConfig{Searches: []string{"x.example"}}},
			"nameserver 192.0.2.53\nsearch corp.example.com x.example\n"},
		"none": {corev1.PodSpec{DNSPolicy: corev1.DNSNone, DNSConfig: &corev1.PodDNSConfig{
			Nameservers: []string{"198.51.100.1", "198.51.100.2", "198.51.100.3", "198.51.100.4"}, Searches: []string{"resolv.conf.local"},
			Options: []corev1.PodDNSConfigOption{{Name: "ndots", Value: &two}, {Name: "rotate"}}}},
			"nameserver 198.51.100.1\nnameserver 198.51.100.2\nnameserver 198.51.100.3\nsearch resolv.conf.local\noptions ndots:2 rotate\n"}, // only its own: not the host's search
		"cluster first, options": {corev1.PodSpec{DNSConfig: &corev1.PodDNSConfig{Options: []corev1.PodDNSConfigOption{{Name: "ndots", Value: &two}}}},
			"nameserver 10.244.0.0\nsearch ns.svc.cluster.local svc.cluster.local cluster.local corp.example.com\noptions ndots:2\n"},
	} {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "ns"}, Spec: c.spec}
		if got := a.resolvConf(p); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	// no DNS server: the engine's
	if got := (&Agent{opts: Options{ClusterDomain: "cluster.local", ResolvConf: host}}).resolvConf(&corev1.Pod{}); got != "" {
		t.Errorf("without DNS: %q", got)
	}
	if !mountsResolvConf(&corev1.Container{VolumeMounts: []corev1.VolumeMount{{MountPath: "/etc//resolv.conf"}}}) {
		t.Error("mountsResolvConf")
	}
}

// A pod with a hostname and subdomain has its FQDN in /etc/hosts, as
// kubelet writes it: the sandbox's domain.
func TestPodDomain(t *testing.T) {
	for _, c := range []struct {
		spec corev1.PodSpec
		want string
	}{
		{corev1.PodSpec{Hostname: "q", Subdomain: "svc-a"}, "svc-a.ns.svc.cluster.local"},
		{corev1.PodSpec{Subdomain: "svc-a"}, "svc-a.ns.svc.cluster.local"}, // the pod's name is its hostname
		{corev1.PodSpec{Hostname: "q"}, ""},
		{corev1.PodSpec{Hostname: "q", Subdomain: "svc-a", HostNetwork: true}, ""}, // the node's names
	} {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "ns"}, Spec: c.spec}
		if got := podDomain(p, "cluster.local"); got != c.want {
			t.Errorf("%+v: %q, want %q", c.spec, got, c.want)
		}
	}
	if got := podDomain(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "ns"}, Spec: corev1.PodSpec{Subdomain: "s"}}, ""); got != "s.ns.svc.cluster.local" {
		t.Errorf("default domain: %q", got)
	}
}

// The cluster DNS forwards to the node's resolvers; to its loopback ones
// only when it has no other (Docker's embedded one, in a node container).
func TestUpstreams(t *testing.T) {
	dir := t.TempDir()
	for name, c := range map[string]struct{ conf, want string }{
		"real ones first": {"nameserver 127.0.0.11\nnameserver 192.0.2.53\n", "192.0.2.53:53"},
		"loopback only":   {"nameserver 127.0.0.11\noptions ndots:0\n", "127.0.0.11:53"},
		"none":            {"search example.com\n", ""},
	} {
		f := filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
		if err := os.WriteFile(f, []byte(c.conf), 0o644); err != nil {
			t.Fatal(err)
		}
		a := &Agent{opts: Options{ResolvConf: f}}
		if got := strings.Join(a.upstreams(), ","); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	if got := (&Agent{opts: Options{ResolvConf: filepath.Join(dir, "missing")}}).upstreams(); got != nil {
		t.Errorf("no file: %v", got)
	}
}

func TestServiceEnv(t *testing.T) {
	svc := func(ns, name, ip string, ports ...corev1.ServicePort) corev1.Service {
		return corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Spec: corev1.ServiceSpec{ClusterIP: ip, Ports: ports}}
	}
	svcs := []corev1.Service{
		svc("default", "kubernetes", "10.96.0.1", corev1.ServicePort{Name: "https", Port: 443, Protocol: corev1.ProtocolTCP}),
		svc("app", "my-web", "10.96.0.5", corev1.ServicePort{Name: "http", Port: 80, Protocol: corev1.ProtocolTCP},
			corev1.ServicePort{Name: "dns-udp", Port: 53, Protocol: corev1.ProtocolUDP}),
		svc("app", "headless", "None", corev1.ServicePort{Port: 80}),
		svc("default", "other", "10.96.0.6", corev1.ServicePort{Port: 80}),
	}
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "app"}}
	got := strings.Join(serviceEnv(p, svcs), " ")
	for _, want := range []string{"KUBERNETES_SERVICE_HOST=10.96.0.1", "KUBERNETES_SERVICE_PORT=443", "KUBERNETES_SERVICE_PORT_HTTPS=443",
		"KUBERNETES_PORT=tcp://10.96.0.1:443", "MY_WEB_SERVICE_HOST=10.96.0.5", "MY_WEB_SERVICE_PORT_DNS_UDP=53",
		"MY_WEB_PORT_53_UDP=udp://10.96.0.5:53", "MY_WEB_PORT_80_TCP_PROTO=tcp", "MY_WEB_PORT_80_TCP_PORT=80", "MY_WEB_PORT_80_TCP_ADDR=10.96.0.5"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %s: %s", want, got)
		}
	}
	if strings.Contains(got, "HEADLESS") || strings.Contains(got, "OTHER") {
		t.Errorf("headless or another namespace's: %s", got)
	}
	off := false
	p.Spec.EnableServiceLinks = &off
	if got := strings.Join(serviceEnv(p, svcs), " "); strings.Contains(got, "MY_WEB") || !strings.Contains(got, "KUBERNETES_SERVICE_HOST") {
		t.Errorf("links off: %s", got)
	}
}
