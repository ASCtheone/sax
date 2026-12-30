package controller

import (
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/asc/sax/kube/internal/apiserver"
)

func TestIngressStatus(t *testing.T) {
	c := newCluster(t)
	for i, n := range []string{"n1", "n2", "n3"} {
		c.node(n, nil, "")
		node, _ := c.client.CoreV1().Nodes().Get(c.ctx, n, metav1.GetOptions{})
		node.Status.Addresses = []corev1.NodeAddress{{Type: corev1.NodeHostName, Address: n}, {Type: corev1.NodeInternalIP, Address: fmt.Sprintf("192.0.2.%d", 3-i)}}
		if _, err := c.client.CoreV1().Nodes().UpdateStatus(c.ctx, node, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	c.run("one")
	for _, ic := range []*networkingv1.IngressClass{
		{ObjectMeta: metav1.ObjectMeta{Name: "sax"}, Spec: networkingv1.IngressClassSpec{Controller: apiserver.IngressController}},
		{ObjectMeta: metav1.ObjectMeta{Name: "other"}, Spec: networkingv1.IngressClassSpec{Controller: "example.com/lb"}},
	} {
		if _, err := c.client.NetworkingV1().IngressClasses().Create(c.ctx, ic, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	mk := func(name, class string) {
		ing := &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}, Spec: networkingv1.IngressSpec{
			IngressClassName: &class, DefaultBackend: &networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{Name: "web",
				Port: networkingv1.ServiceBackendPort{Number: 80}}}}}
		if _, err := c.client.NetworkingV1().Ingresses("default").Create(c.ctx, ing, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	mk("ours", "sax")
	mk("theirs", "other")
	addrs := func(name string) string {
		ing, err := c.client.NetworkingV1().Ingresses("default").Get(c.ctx, name, metav1.GetOptions{})
		if err != nil {
			return err.Error()
		}
		var ips []string
		for _, lb := range ing.Status.LoadBalancer.Ingress {
			ips = append(ips, lb.IP)
		}
		return fmt.Sprint(ips)
	}
	want := "[192.0.2.1 192.0.2.2 192.0.2.3]"
	c.eventually("ours has every node", func() (bool, string) { got := addrs("ours"); return got == want, got })
	// a cordoned node isn't listed
	c.changeNode("n1", func(n *corev1.Node) { n.Spec.Unschedulable = true })
	want = "[192.0.2.1 192.0.2.2]"
	c.eventually("ours without n1", func() (bool, string) { got := addrs("ours"); return got == want, got })
	if got := addrs("theirs"); got != "[]" {
		t.Fatalf("theirs %s", got)
	}
}
