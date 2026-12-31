package agent

import (
	"fmt"
	"os"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestEtcHosts(t *testing.T) {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "ns"}}
	got := etcHosts(p, "10.0.0.5", "cluster.local")
	if !strings.HasPrefix(got, etcHostsHeader) || !strings.Contains(got, "127.0.0.1\tlocalhost\n") ||
		!strings.Contains(got, "10.0.0.5\tweb\n") || strings.Contains(got, "HostAliases") {
		t.Fatalf("plain pod:\n%s", got)
	}
	p.Spec.Hostname, p.Spec.Subdomain = "h", "sub"
	p.Spec.HostAliases = []corev1.HostAlias{{IP: "1.2.3.4", Hostnames: []string{"foo.local", "bar.local"}}}
	got = etcHosts(p, "10.0.0.5", "example.org")
	for _, want := range []string{"10.0.0.5\th.sub.ns.svc.example.org\th\n", "# Entries added by HostAliases.\n1.2.3.4\tfoo.local\tbar.local\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in:\n%s", want, got)
		}
	}
	if got := etcHosts(p, "", "d"); strings.Contains(got, "\th\n") {
		t.Errorf("no IP yet, yet the pod's name:\n%s", got)
	}
}

func TestHostNetworkPod(t *testing.T) {
	e := start(t)
	e.engine.images["app"] = true
	p := simple("hostnet", "app")
	p.Spec.HostNetwork = true
	p.Spec.Containers[0].Ports = []corev1.ContainerPort{{ContainerPort: 8080, HostPort: 8080}}
	e.create(p)
	got := e.waitPod("hostnet", "running with the node's IP", func(p *corev1.Pod) error {
		if p.Status.PodIP != "192.0.2.10" || p.Status.Phase != corev1.PodRunning {
			return fmt.Errorf("%s %s", p.Status.Phase, p.Status.PodIP)
		}
		return nil
	})
	if len(got.Status.PodIPs) != 1 {
		t.Errorf("podIPs %v", got.Status.PodIPs)
	}
	if got.Status.ObservedGeneration != got.Generation || got.Status.Conditions[len(got.Status.Conditions)-1].ObservedGeneration != got.Generation {
		t.Errorf("observed generation %d of %d", got.Status.ObservedGeneration, got.Generation)
	}
	for _, b := range e.engine.running("c0")[0].Binds {
		if strings.HasSuffix(b, ":/etc/hosts") {
			t.Errorf("a managed /etc/hosts on the node's network: %s", b)
		}
	}
	sb := e.engine.running(sandboxName)[0]
	if sb.NetworkMode != "host" || sb.Hostname != "" || len(sb.Ports) != 0 {
		t.Errorf("sandbox %+v", sb)
	}
}

func TestManagesEtcHosts(t *testing.T) {
	c := &corev1.Container{}
	p := &corev1.Pod{}
	if !managesEtcHosts(p, c) {
		t.Error("a pod's container gets the managed file")
	}
	if managesEtcHosts(p, &corev1.Container{VolumeMounts: []corev1.VolumeMount{{MountPath: "/etc/hosts/"}}}) {
		t.Error("a container mounting its own /etc/hosts")
	}
	p.Spec.HostNetwork = true
	if managesEtcHosts(p, c) {
		t.Error("a pod on the node's network")
	}
}

func TestWriteEtcHosts(t *testing.T) {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "ns", UID: "u1"}}
	a := &Agent{}
	if f, err := a.writeEtcHosts(p, "10.0.0.1"); f != "" || err != nil {
		t.Fatalf("no data dir: %q %v", f, err)
	}
	a.opts.DataDir, a.opts.ClusterDomain = t.TempDir(), "cluster.local"
	f, err := a.writeEtcHosts(p, "10.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(f)
	if err != nil || !strings.Contains(string(b), "10.0.0.1\tweb\n") {
		t.Fatalf("%s: %q %v", f, b, err)
	}
}

// withoutAgentFiles are binds but the files the agent mounts: /etc/hosts
// and the termination message.
func withoutAgentFiles(binds []string) []string {
	var out []string
	for _, b := range binds {
		if !strings.HasSuffix(b, ":/etc/hosts") && !strings.Contains(b, "/termination/") && !strings.Contains(b, "/memory/") {
			out = append(out, b)
		}
	}
	return out
}
