package agent

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/asc/sax/kube/internal/proxy"
)

// fakePolicyNet is a pod network that enforces policies: it records
// the rules it is given.
type fakePolicyNet struct {
	fakeHostNet
	pmu      sync.Mutex
	policies []proxy.PolicyTables
}

func (f *fakePolicyNet) Policies(_ context.Context, t proxy.PolicyTables) error {
	f.pmu.Lock()
	defer f.pmu.Unlock()
	f.policies = append(f.policies, t)
	return nil
}

func (f *fakePolicyNet) lastPolicies() string {
	f.pmu.Lock()
	defer f.pmu.Unlock()
	if len(f.policies) == 0 {
		return ""
	}
	return f.policies[len(f.policies)-1].Filter
}

func TestNetworkPolicies(t *testing.T) {
	hn := &fakePolicyNet{}
	e := startWith(t, func(e *env) { e.podNet = hn })
	setPodCIDR(e, node, "10.244.3.0/24")
	web := simple("web", "app")
	web.Labels = map[string]string{"app": "web"}
	e.create(web)
	ip := e.waitPod("web", "running", phase(corev1.PodRunning)).Status.PodIP
	// the node's own addresses: its, its tunnel's, its pods' gateway
	e.eventually("the host's traffic passes", func() error {
		f := hn.lastPolicies()
		for _, own := range []string{"192.0.2.10/32", "10.244.3.0/32", "10.244.3.1/32"} {
			if !strings.Contains(f, "-s "+own+" ") {
				return fmt.Errorf("no %s in\n%s", own, f)
			}
		}
		return nil
	})
	np := &networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: "deny"},
		Spec: networkingv1.NetworkPolicySpec{PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}},
			Ingress: []networkingv1.NetworkPolicyIngressRule{{From: []networkingv1.NetworkPolicyPeer{{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"team": "a"}}}}}}}}
	if _, err := e.client.NetworkingV1().NetworkPolicies("default").Create(e.ctx, np, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	webChain := "-d " + ip + "/32 -m comment --comment \"default/web\""
	e.eventually("web is isolated", func() error {
		if f := hn.lastPolicies(); !strings.Contains(f, webChain) {
			return fmt.Errorf("no chain for web in\n%s", f)
		}
		return nil
	})
	// a namespace's labels change who the peers are
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a", Labels: map[string]string{"team": "a"}}}
	if _, err := e.client.CoreV1().Namespaces().Create(e.ctx, ns, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	peer := simple("peer", "app")
	peer.Namespace, peer.Spec.NodeName = "team-a", "elsewhere"
	if _, err := e.client.CoreV1().Pods("team-a").Create(e.ctx, peer, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	peer, _ = e.client.CoreV1().Pods("team-a").Get(e.ctx, "peer", metav1.GetOptions{})
	peer.Status.Phase, peer.Status.PodIP = corev1.PodRunning, "10.244.9.9"
	if _, err := e.client.CoreV1().Pods("team-a").UpdateStatus(e.ctx, peer, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	e.eventually("the peer's address is allowed", func() error {
		if f := hn.lastPolicies(); !strings.Contains(f, "-s 10.244.9.9/32") {
			return fmt.Errorf("no peer in\n%s", f)
		}
		return nil
	})
	if err := e.client.NetworkingV1().NetworkPolicies("default").Delete(e.ctx, "deny", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	e.eventually("web is open again", func() error {
		if f := hn.lastPolicies(); strings.Contains(f, webChain) || strings.Contains(f, "10.244.9.9") {
			return fmt.Errorf("still\n%s", f)
		}
		return nil
	})
}

func TestPolicyNode(t *testing.T) {
	a := &Agent{opts: Options{NodeName: "n"}, podCIDR: netip.MustParsePrefix("10.244.3.0/24"),
		dnsAddr: netip.MustParseAddrPort("10.244.3.0:53")}
	a.setNodeIP("192.0.2.10")
	got := a.policyNode()
	if got.Name != "n" || fmt.Sprint(got.Own) != "[192.0.2.10 10.244.3.0 10.244.3.1]" || got.DNS != a.dnsAddr {
		t.Errorf("node %+v", got)
	}
	a.setNodeIP("not an address")
	a.podCIDR = netip.Prefix{}
	if got := a.policyNode(); len(got.Own) != 0 {
		t.Errorf("no addresses: %+v", got)
	}
}
