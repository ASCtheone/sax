package proxy

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func hostPortPod(name, ip string, phase corev1.PodPhase, hostNet bool, ports ...corev1.ContainerPort) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "hp"},
		Spec:   corev1.PodSpec{HostNetwork: hostNet, Containers: []corev1.Container{{Name: "c", Ports: ports}}},
		Status: corev1.PodStatus{PodIP: ip, Phase: phase}}
}

// conformance's HostPort test: one host port, three pods, by address and
// protocol.
func TestHostPorts(t *testing.T) {
	pods := []*corev1.Pod{
		hostPortPod("pod1", "10.244.0.5", corev1.PodRunning, false,
			corev1.ContainerPort{ContainerPort: 8080, HostPort: 54323, HostIP: "127.0.0.1"}),
		hostPortPod("pod2", "10.244.0.6", corev1.PodRunning, false,
			corev1.ContainerPort{ContainerPort: 8080, HostPort: 54323, HostIP: "172.31.250.13", Protocol: corev1.ProtocolTCP}),
		hostPortPod("pod3", "10.244.0.7", corev1.PodRunning, false,
			corev1.ContainerPort{ContainerPort: 8080, HostPort: 54323, HostIP: "172.31.250.13", Protocol: corev1.ProtocolUDP}),
		hostPortPod("any", "10.244.0.8", corev1.PodRunning, false, corev1.ContainerPort{ContainerPort: 80, HostPort: 8000, HostIP: "0.0.0.0"},
			corev1.ContainerPort{ContainerPort: 81}),
		hostPortPod("hostnet", "172.31.250.13", corev1.PodRunning, true, corev1.ContainerPort{ContainerPort: 9000, HostPort: 9000}),
		hostPortPod("done", "10.244.0.9", corev1.PodSucceeded, false, corev1.ContainerPort{ContainerPort: 1, HostPort: 1}),
		hostPortPod("noip", "", corev1.PodPending, false, corev1.ContainerPort{ContainerPort: 1, HostPort: 2}),
	}
	hps := PodHostPorts(pods)
	var got []string
	for _, hp := range hps {
		got = append(got, hp.Pod+" "+hp.HostIP+" "+string(hp.Protocol))
	}
	if strings.Join(got, ",") != "hp/any 0.0.0.0 TCP,hp/pod2 172.31.250.13 TCP,hp/pod1 127.0.0.1 TCP,hp/pod3 172.31.250.13 UDP" {
		t.Fatalf("host ports %v", got)
	}
	tbl := Rules(nil, nil, podCIDR, hps...)
	has(t, "nat", tbl.NAT, ":"+HostPortsChain+" - [0:0]",
		"-A "+ServicesChain+` -m comment --comment "sax k host ports" -m addrtype --dst-type LOCAL -j `+HostPortsChain,
		`-p tcp -m tcp --dport 54323 -d 127.0.0.1/32 -j DNAT --to-destination 10.244.0.5:8080`,
		`-p tcp -m tcp --dport 54323 -d 172.31.250.13/32 -j DNAT --to-destination 10.244.0.6:8080`,
		`-p udp -m udp --dport 54323 -d 172.31.250.13/32 -j DNAT --to-destination 10.244.0.7:8080`,
		`-p tcp -m tcp --dport 8000 -j DNAT --to-destination 10.244.0.8:80`,
		`-p tcp -m tcp --dport 54323 -d 127.0.0.1/32 -s 127.0.0.0/8 -j `+MarkChain,
		`-p tcp -m tcp --dport 8000 -s 10.244.0.8/32 -j `+MarkChain)
	// the host ports come before the services' rules
	if strings.Index(tbl.NAT, "-j "+HostPortsChain) > strings.Index(tbl.NAT, "sax k node ports") {
		t.Errorf("host ports after node ports:\n%s", tbl.NAT)
	}
	if strings.Contains(tbl.NAT, "9000") || strings.Contains(tbl.NAT, "10.244.0.9") {
		t.Errorf("a hostNetwork or finished pod's port:\n%s", tbl.NAT)
	}
	// without host ports: the chain, empty
	if empty := Rules(nil, nil, podCIDR); !strings.Contains(empty.NAT, ":"+HostPortsChain) || strings.Contains(empty.NAT, "DNAT") {
		t.Errorf("no host ports:\n%s", empty.NAT)
	}
	if r := hostPortRules([]HostPort{{HostPort: 1, Protocol: "ICMP"}}); len(r) != 0 {
		t.Errorf("an unknown protocol: %v", r)
	}
}
