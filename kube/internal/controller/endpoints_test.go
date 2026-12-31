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

// endpointsSummary is the service's Endpoints as
// "ports=ready|notready" per subset, or "none".
func (c *cluster) endpointsSummary(name string) string {
	ep, err := c.client.CoreV1().Endpoints("default").Get(c.ctx, name, metav1.GetOptions{})
	if err != nil {
		return "none"
	}
	var out []string
	for _, ss := range ep.Subsets {
		var ports, ready, notReady []string
		for _, p := range ss.Ports {
			ports = append(ports, fmt.Sprintf("%s:%d", p.Name, p.Port))
		}
		for _, a := range ss.Addresses {
			ready = append(ready, a.IP+a.Hostname)
		}
		for _, a := range ss.NotReadyAddresses {
			notReady = append(notReady, a.IP)
		}
		out = append(out, strings.Join(ports, ",")+"="+strings.Join(ready, ",")+"|"+strings.Join(notReady, ","))
	}
	return strings.Join(out, " ")
}

func TestEndpoints(t *testing.T) {
	c := newCluster(t)
	c.node("n1", nil, "")
	web := map[string]string{"app": "web"}
	httpPort := corev1.ContainerPort{Name: "http", ContainerPort: 8080, Protocol: corev1.ProtocolTCP}
	c.runningPod("a", "10.244.0.12", true, web, httpPort)
	c.runningPod("b", "10.244.0.3", false, web, httpPort)
	c.runningPod("c", "10.244.0.5", true, web) // no http port
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", Labels: map[string]string{"tier": "front"}},
		Spec: corev1.ServiceSpec{Selector: web, Ports: []corev1.ServicePort{
			{Name: "http", Port: 80, TargetPort: intstr.FromString("http"), Protocol: corev1.ProtocolTCP},
			{Name: "metrics", Port: 9090, Protocol: corev1.ProtocolTCP},
		}}}
	if _, err := c.client.CoreV1().Services("default").Create(c.ctx, svc, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.run("one")
	want := "http:8080,metrics:9090=10.244.0.12|10.244.0.3 metrics:9090=10.244.0.5|"
	c.eventually("the endpoints", func() (bool, string) { s := c.endpointsSummary("web"); return s == want, s })
	ep, err := c.client.CoreV1().Endpoints("default").Get(c.ctx, "web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if ep.Labels["tier"] != "front" || ep.Labels[discoveryv1.LabelSkipMirror] != "true" {
		t.Fatalf("labels: %v", ep.Labels)
	}
	// someone else's edit is put right
	ep.Subsets = nil
	if _, err := c.client.CoreV1().Endpoints("default").Update(c.ctx, ep, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("restored", func() (bool, string) { s := c.endpointsSummary("web"); return s == want, s })
	// a pod leaving
	zero := int64(0)
	if err := c.client.CoreV1().Pods("default").Delete(c.ctx, "c", metav1.DeleteOptions{GracePeriodSeconds: &zero}); err != nil {
		t.Fatal(err)
	}
	c.eventually("one subset", func() (bool, string) {
		s := c.endpointsSummary("web")
		return s == "http:8080,metrics:9090=10.244.0.12|10.244.0.3", s
	})
	// a service without a selector: its Endpoints are left alone
	manual := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "manual", Namespace: "default"},
		Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80}}}}
	if _, err := c.client.CoreV1().Services("default").Create(c.ctx, manual, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	mine := &corev1.Endpoints{ObjectMeta: metav1.ObjectMeta{Name: "manual", Namespace: "default"},
		Subsets: []corev1.EndpointSubset{{Addresses: []corev1.EndpointAddress{{IP: "10.1.2.3"}}, Ports: []corev1.EndpointPort{{Port: 80}}}}}
	if _, err := c.client.CoreV1().Endpoints("default").Create(c.ctx, mine, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	// Endpoints without any service are their writer's: updated, they stay
	// (conformance's Endpoint lifecycle)
	lone := &corev1.Endpoints{ObjectMeta: metav1.ObjectMeta{Name: "lone", Namespace: "default"},
		Subsets: []corev1.EndpointSubset{{Addresses: []corev1.EndpointAddress{{IP: "10.1.2.4"}}, Ports: []corev1.EndpointPort{{Port: 80}}}}}
	lone, err = c.client.CoreV1().Endpoints("default").Create(c.ctx, lone, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	lone.Labels = map[string]string{"updated": "yes"}
	if _, err := c.client.CoreV1().Endpoints("default").Update(c.ctx, lone, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	// a deleted service's Endpoints go with it
	if err := c.client.CoreV1().Services("default").Delete(c.ctx, "web", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("deleted", func() (bool, string) { s := c.endpointsSummary("web"); return s == "none", s })
	if s := c.endpointsSummary("manual"); s != ":80=10.1.2.3|" {
		t.Fatalf("a manual Endpoints was changed: %s", s)
	}
	if s := c.endpointsSummary("lone"); s != ":80=10.1.2.4|" {
		t.Fatalf("an Endpoints without a service: %s", s)
	}
}

func TestDesiredEndpoints(t *testing.T) {
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "ns"},
		Spec: corev1.ServiceSpec{ClusterIP: corev1.ClusterIPNone, Selector: map[string]string{"a": "b"}, PublishNotReadyAddresses: true}}
	ready := func(name, ip string, ok bool) *corev1.Pod {
		st := corev1.ConditionFalse
		if ok {
			st = corev1.ConditionTrue
		}
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"},
			Spec:   corev1.PodSpec{NodeName: "n1", Hostname: name, Subdomain: "db"},
			Status: corev1.PodStatus{PodIP: ip, Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: st}}}}
	}
	gone := ready("gone", "10.0.0.9", true)
	gone.DeletionTimestamp = &metav1.Time{}
	failed := ready("failed", "10.0.0.8", true)
	failed.Status.Phase = corev1.PodFailed
	ep := desiredEndpoints(svc, []*corev1.Pod{ready("x", "10.0.0.2", false), ready("y", "10.0.0.1", true), gone, failed, ready("z", "", true)})
	if ep.Labels[labelHeadless] != "" || ep.Labels[discoveryv1.LabelSkipMirror] != "true" {
		t.Fatalf("labels %v", ep.Labels)
	}
	// headless without ports: the addresses alone; not ready ones published
	if len(ep.Subsets) != 1 || len(ep.Subsets[0].Addresses) != 3 || ep.Subsets[0].Addresses[0].IP != "10.0.0.1" ||
		ep.Subsets[0].Addresses[0].Hostname != "y" || *ep.Subsets[0].Addresses[0].NodeName != "n1" {
		t.Fatalf("subsets %+v", ep.Subsets)
	}
	svc.Spec.PublishNotReadyAddresses = false
	ep = desiredEndpoints(svc, []*corev1.Pod{ready("x", "10.0.0.2", false), gone})
	if len(ep.Subsets) != 1 || len(ep.Subsets[0].Addresses) != 0 || len(ep.Subsets[0].NotReadyAddresses) != 1 {
		t.Fatalf("subsets %+v", ep.Subsets)
	}
}
