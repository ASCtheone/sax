package controller

import (
	"context"
	"net/netip"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
)

func podCIDRs(c *cluster) map[string]string {
	c.t.Helper()
	nodes, err := c.client.CoreV1().Nodes().List(c.ctx, metav1.ListOptions{})
	if err != nil {
		c.t.Fatal(err)
	}
	out := map[string]string{}
	for _, n := range nodes.Items {
		out[n.Name] = n.Spec.PodCIDR
	}
	return out
}

func TestNodeIPAM(t *testing.T) {
	c := newCluster(t)
	// a node that has one keeps it, and the others skip it
	if _, err := c.client.CoreV1().Nodes().Create(c.ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "kept"},
		Spec: corev1.NodeSpec{PodCIDR: "10.244.0.0/24", PodCIDRs: []string{"10.244.0.0/24"}}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.node("a", nil, "")
	c.node("b", nil, "")
	c.run("one")
	c.eventually("pod CIDRs", func() (bool, string) {
		got := podCIDRs(c)
		return got["a"] != "" && got["b"] != "", strings.Join([]string{got["a"], got["b"]}, " ")
	})
	got := podCIDRs(c)
	if got["kept"] != "10.244.0.0/24" || got["a"] == got["b"] || got["a"] == got["kept"] || got["b"] == got["kept"] {
		t.Fatalf("CIDRs %v", got)
	}
	for _, name := range []string{"a", "b"} {
		n, err := c.client.CoreV1().Nodes().Get(c.ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(n.Spec.PodCIDRs) != 1 || n.Spec.PodCIDRs[0] != n.Spec.PodCIDR {
			t.Errorf("%s: %v", name, n.Spec.PodCIDRs)
		}
	}
	// a deleted node's CIDR is free again
	freed := got["a"]
	if err := c.client.CoreV1().Nodes().Delete(c.ctx, "a", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.node("c", nil, "")
	c.eventually("the freed CIDR", func() (bool, string) {
		cidr := podCIDRs(c)["c"]
		return cidr == freed, cidr
	})
	// a pod CIDR doesn't change once set
	n, err := c.client.CoreV1().Nodes().Get(c.ctx, "c", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	n.Spec.PodCIDR, n.Spec.PodCIDRs = "10.244.99.0/24", []string{"10.244.99.0/24"}
	if _, err := c.client.CoreV1().Nodes().Update(c.ctx, n, metav1.UpdateOptions{}); err == nil || !strings.Contains(err.Error(), "may not change podCIDR") {
		t.Fatalf("changed the pod CIDR: %v", err)
	}
}

func TestNodeIPAMExhausted(t *testing.T) {
	c := newCluster(t)
	cluster, err := parseClusterCIDR("10.9.0.0/23", 24)
	if err != nil {
		t.Fatal(err)
	}
	c.node("a", nil, "")
	c.node("b", nil, "")
	c.node("x", nil, "")
	ipam, _ := ipamFor(t, c, cluster)
	for _, n := range []string{"a", "b"} {
		if err := ipam.sync(c.ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	if err := ipam.sync(c.ctx, "x"); err == nil || !strings.Contains(err.Error(), "no pod CIDR left in 10.9.0.0/23") {
		t.Fatalf("exhausted: %v", err)
	}
	if err := ipam.sync(c.ctx, "gone"); err != nil {
		t.Fatalf("a deleted node: %v", err)
	}
}

func TestParseClusterCIDR(t *testing.T) {
	for _, c := range []struct {
		cidr string
		size int
		err  string
	}{
		{"10.244.0.0/16", 24, ""},
		{"10.0.0.0/8", 30, ""},
		{"bogus", 24, "cluster CIDR"},
		{"fd00::/48", 64, "only IPv4"},
		{"10.244.1.0/16", 24, "isn't a network address (10.244.0.0/16)"},
		{"10.244.0.0/16", 8, "doesn't fit"},
		{"10.244.0.0/16", 31, "doesn't fit"},
	} {
		_, err := parseClusterCIDR(c.cidr, c.size)
		if (c.err == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s /%d: %v", c.cidr, c.size, err)
		}
	}
	if err := Run(context.Background(), nil, Options{ClusterCIDR: "bogus"}); err == nil {
		t.Error("Run took a bad cluster CIDR")
	}
}

// ipamFor is a node IPAM controller on c with synced caches.
func ipamFor(t *testing.T, c *cluster, cidr netip.Prefix) (*nodeIPAM, informers.SharedInformerFactory) {
	t.Helper()
	f := informers.NewSharedInformerFactory(c.client, 0)
	ipam, err := newNodeIPAM(c.client, f, cidr, 24, c.logs.logf)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(c.ctx)
	t.Cleanup(func() { cancel(); f.Shutdown() })
	f.Start(ctx.Done())
	f.WaitForCacheSync(ctx.Done())
	return ipam, f
}
