package controller

import (
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// runningPod creates a pod with ip, ready or not, on node n1.
func (c *cluster) runningPod(name, ip string, ready bool, lbls map[string]string, ports ...corev1.ContainerPort) {
	c.t.Helper()
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Labels: lbls},
		Spec: corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "c", Image: "i", Ports: ports}}}}
	p, err := c.client.CoreV1().Pods("default").Create(c.ctx, p, metav1.CreateOptions{})
	if err != nil {
		c.t.Fatal(err)
	}
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	p.Status = corev1.PodStatus{Phase: corev1.PodRunning, PodIP: ip, PodIPs: []corev1.PodIP{{IP: ip}},
		Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: status}}}
	if _, err := c.client.CoreV1().Pods("default").UpdateStatus(c.ctx, p, metav1.UpdateOptions{}); err != nil {
		c.t.Fatal(err)
	}
}

// sliceSummary is the service's slices: name-free, as "ports=endpoints".
func (c *cluster) sliceSummary(svc string) string {
	l, err := c.client.DiscoveryV1().EndpointSlices("default").List(c.ctx, metav1.ListOptions{LabelSelector: discoveryv1.LabelServiceName + "=" + svc})
	if err != nil {
		c.t.Fatal(err)
	}
	var out []string
	for _, es := range l.Items {
		var ports, eps []string
		for _, p := range es.Ports {
			ports = append(ports, fmt.Sprintf("%s:%d", *p.Name, *p.Port))
		}
		for _, ep := range es.Endpoints {
			eps = append(eps, fmt.Sprintf("%s/%v", ep.Addresses[0], *ep.Conditions.Ready))
		}
		out = append(out, strings.Join(ports, ",")+"="+strings.Join(eps, ","))
	}
	return strings.Join(out, " ")
}

func TestEndpointSlices(t *testing.T) {
	c := newCluster(t)
	c.node("n1", nil, "")
	web := map[string]string{"app": "web"}
	httpPort := corev1.ContainerPort{Name: "http", ContainerPort: 8080, Protocol: corev1.ProtocolTCP}
	c.runningPod("a", "10.244.0.12", true, web, httpPort)
	c.runningPod("b", "10.244.0.3", false, web, httpPort)
	c.runningPod("other", "10.244.0.4", true, map[string]string{"app": "db"})
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default"}, Spec: corev1.ServiceSpec{
		Selector: web, Ports: []corev1.ServicePort{
			{Name: "http", Port: 80, TargetPort: intstr.FromString("http")},
			{Name: "metrics", Port: 9090},
		}}}
	if _, err := c.client.CoreV1().Services("default").Create(c.ctx, svc, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	// a slice an earlier sax k made, under its own manager label: replaced
	legacy := &discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{Name: "web-old", Namespace: "default",
		Labels: map[string]string{discoveryv1.LabelServiceName: "web", discoveryv1.LabelManagedBy: legacySliceManager}},
		AddressType: discoveryv1.AddressTypeIPv4, Endpoints: []discoveryv1.Endpoint{{Addresses: []string{"10.9.9.9"}, Conditions: discoveryv1.EndpointConditions{Ready: new(bool)}}}}
	if _, err := c.client.DiscoveryV1().EndpointSlices("default").Create(c.ctx, legacy, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.run("one")
	want := "http:8080,metrics:9090=10.244.0.3/false,10.244.0.12/true"
	c.eventually("the slice", func() (bool, string) { s := c.sliceSummary("web"); return s == want, s })
	// upstream's manager label: conformance looks for it
	if l, _ := c.client.DiscoveryV1().EndpointSlices("default").List(c.ctx, metav1.ListOptions{
		LabelSelector: discoveryv1.LabelManagedBy + "=endpointslice-controller.k8s.io"}); len(l.Items) != 1 {
		t.Fatalf("slices managed by endpointslice-controller.k8s.io: %d", len(l.Items))
	}
	// a pod without the named port is in a slice of its own
	c.runningPod("c", "10.244.0.5", true, web)
	want2 := "http:8080,metrics:9090=10.244.0.3/false,10.244.0.12/true metrics:9090=10.244.0.5/true"
	c.eventually("two slices", func() (bool, string) {
		s := c.sliceSummary("web")
		return s == want2 || s == "metrics:9090=10.244.0.5/true http:8080,metrics:9090=10.244.0.3/false,10.244.0.12/true", s
	})
	// pods leaving take their endpoints along
	for _, name := range []string{"a", "c"} {
		zero := int64(0)
		if err := c.client.CoreV1().Pods("default").Delete(c.ctx, name, metav1.DeleteOptions{GracePeriodSeconds: &zero}); err != nil {
			t.Fatal(err)
		}
	}
	c.eventually("one left", func() (bool, string) {
		s := c.sliceSummary("web")
		return s == "http:8080,metrics:9090=10.244.0.3/false" || strings.HasSuffix(s, "=10.244.0.3/false") && !strings.Contains(s, " "), s
	})
	// someone else's edit is put right
	l, _ := c.client.DiscoveryV1().EndpointSlices("default").List(c.ctx, metav1.ListOptions{LabelSelector: discoveryv1.LabelServiceName + "=web"})
	es := l.Items[0]
	es.Endpoints = nil
	if _, err := c.client.DiscoveryV1().EndpointSlices("default").Update(c.ctx, &es, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("restored", func() (bool, string) { s := c.sliceSummary("web"); return strings.HasSuffix(s, "=10.244.0.3/false"), s })
	// a service without pods has an empty slice, with its numbered ports
	empty := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "empty", Namespace: "default"}, Spec: corev1.ServiceSpec{
		Selector: map[string]string{"app": "none"}, Ports: []corev1.ServicePort{{Name: "x", Port: 80, TargetPort: intstr.FromString("x")}, {Name: "y", Port: 81}}}}
	if _, err := c.client.CoreV1().Services("default").Create(c.ctx, empty, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("empty slice", func() (bool, string) { s := c.sliceSummary("empty"); return s == "y:81=", s })
	// a deleted service's slices go with it
	if err := c.client.CoreV1().Services("default").Delete(c.ctx, "web", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("slices deleted", func() (bool, string) { s := c.sliceSummary("web"); return s == "", s })
	// a selector removed: the slices too
	empty, err := c.client.CoreV1().Services("default").Get(c.ctx, "empty", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	empty.Spec.Selector = nil
	if _, err := c.client.CoreV1().Services("default").Update(c.ctx, empty, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("no selector, no slice", func() (bool, string) { s := c.sliceSummary("empty"); return s == "", s })
}

func TestSliceHostnames(t *testing.T) {
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "db"}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: "pg", Port: 5432}}}}
	pod := func(name, sub string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: corev1.PodSpec{Hostname: name, Subdomain: sub},
			Status: corev1.PodStatus{PodIP: "10.244.0." + name[len(name)-1:]}}
	}
	es := desiredSlices(svc, []*corev1.Pod{pod("db-1", "db"), pod("x-2", "other")})
	if len(es) != 1 || len(es[0].Endpoints) != 2 || es[0].Endpoints[0].Hostname == nil || *es[0].Endpoints[0].Hostname != "db-1" ||
		es[0].Endpoints[1].Hostname != nil {
		t.Fatalf("hostnames %+v", es[0].Endpoints)
	}
}

func TestEndpointFor(t *testing.T) {
	now := metav1.Now()
	for name, c := range map[string]struct {
		pod  corev1.Pod
		ok   bool
		term bool
	}{
		"no IP":       {corev1.Pod{}, false, false},
		"finished":    {corev1.Pod{Status: corev1.PodStatus{PodIP: "10.0.0.1", Phase: corev1.PodSucceeded}}, false, false},
		"IPv6":        {corev1.Pod{Status: corev1.PodStatus{PodIP: "fd00::1"}}, false, false},
		"terminating": {corev1.Pod{ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &now}, Status: corev1.PodStatus{PodIP: "10.0.0.1"}}, true, true},
	} {
		ep, ok := endpointFor(&c.pod)
		if ok != c.ok || ok && *ep.Conditions.Terminating != c.term {
			t.Errorf("%s: %v %+v", name, ok, ep)
		}
	}
}
