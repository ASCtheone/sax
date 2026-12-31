package controller

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// mirrorSummary is the slices mirrored for the service, sorted, as
// "type ports=endpoints".
func (c *cluster) mirrorSummary(svc string) string {
	l, err := c.client.DiscoveryV1().EndpointSlices("default").List(c.ctx, metav1.ListOptions{
		LabelSelector: discoveryv1.LabelServiceName + "=" + svc + "," + discoveryv1.LabelManagedBy + "=" + MirrorManager})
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
		out = append(out, string(es.AddressType)+" "+strings.Join(ports, ",")+"="+strings.Join(eps, ","))
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func TestSliceMirroring(t *testing.T) {
	c := newCluster(t)
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "ext", Namespace: "default"},
		Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: "example", Port: 80}}}}
	if _, err := c.client.CoreV1().Services("default").Create(c.ctx, svc, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	ep := &corev1.Endpoints{ObjectMeta: metav1.ObjectMeta{Name: "ext", Namespace: "default", Labels: map[string]string{"x": "y"}},
		Subsets: []corev1.EndpointSubset{{
			Addresses:         []corev1.EndpointAddress{{IP: "10.1.2.3"}, {IP: "fd00::1"}},
			NotReadyAddresses: []corev1.EndpointAddress{{IP: "10.1.2.4"}},
			Ports:             []corev1.EndpointPort{{Name: "example", Port: 8080}},
		}}}
	ep, err := c.client.CoreV1().Endpoints("default").Create(c.ctx, ep, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c.run("one")
	want := "IPv4 example:8080=10.1.2.3/true,10.1.2.4/false IPv6 example:8080=fd00::1/true"
	c.eventually("mirrored", func() (bool, string) { s := c.mirrorSummary("ext"); return s == want, s })
	l, _ := c.client.DiscoveryV1().EndpointSlices("default").List(c.ctx, metav1.ListOptions{LabelSelector: "x=y"})
	if len(l.Items) != 2 || l.Items[0].OwnerReferences[0].Kind != "Service" {
		t.Fatalf("the Endpoints' labels and the service as owner: %+v", l.Items)
	}
	// updated
	ep.Subsets = []corev1.EndpointSubset{{Addresses: []corev1.EndpointAddress{{IP: "10.2.3.4"}},
		Ports: []corev1.EndpointPort{{Name: "example", Port: 8080}}}}
	if _, err := c.client.CoreV1().Endpoints("default").Update(c.ctx, ep, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("updated", func() (bool, string) { s := c.mirrorSummary("ext"); return s == "IPv4 example:8080=10.2.3.4/true", s })
	// deleted
	if err := c.client.CoreV1().Endpoints("default").Delete(c.ctx, "ext", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("deleted", func() (bool, string) { s := c.mirrorSummary("ext"); return s == "", s })
}

func TestMirroredEndpoint(t *testing.T) {
	node := "n1"
	e := mirroredEndpoint(corev1.EndpointAddress{IP: "10.0.0.1", Hostname: "h", NodeName: &node,
		TargetRef: &corev1.ObjectReference{Kind: "Pod", Name: "p"}}, false)
	if *e.Hostname != "h" || *e.NodeName != "n1" || e.TargetRef.Name != "p" || *e.Conditions.Ready {
		t.Fatalf("%+v", e)
	}
	node = "changed" // a copy, not the Endpoints' own
	if *e.NodeName != "n1" {
		t.Fatal("shares the address's node name")
	}
}

func TestMirroredOnlyWithoutSelector(t *testing.T) {
	c := newCluster(t)
	c.run("one")
	for _, s := range []struct {
		name string
		sel  map[string]string
		lbls map[string]string
	}{
		{"sel", map[string]string{"a": "b"}, nil},
		{"skip", nil, map[string]string{discoveryv1.LabelSkipMirror: "true"}},
	} {
		svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: s.name, Namespace: "default"},
			Spec: corev1.ServiceSpec{Selector: s.sel, Ports: []corev1.ServicePort{{Port: 80}}}}
		if _, err := c.client.CoreV1().Services("default").Create(c.ctx, svc, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		if s.sel == nil {
			ep := &corev1.Endpoints{ObjectMeta: metav1.ObjectMeta{Name: s.name, Namespace: "default", Labels: s.lbls},
				Subsets: []corev1.EndpointSubset{{Addresses: []corev1.EndpointAddress{{IP: "10.1.2.3"}}, Ports: []corev1.EndpointPort{{Port: 80}}}}}
			if _, err := c.client.CoreV1().Endpoints("default").Create(c.ctx, ep, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	// a service with no Endpoints yet, mirrored once they come: the queue works
	ctl := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "ctl", Namespace: "default"},
		Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80}}}}
	if _, err := c.client.CoreV1().Services("default").Create(c.ctx, ctl, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	ep := &corev1.Endpoints{ObjectMeta: metav1.ObjectMeta{Name: "ctl", Namespace: "default"},
		Subsets: []corev1.EndpointSubset{{Addresses: []corev1.EndpointAddress{{IP: "10.9.9.9"}}, Ports: []corev1.EndpointPort{{Port: 80}}}}}
	if _, err := c.client.CoreV1().Endpoints("default").Create(c.ctx, ep, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("ctl mirrored", func() (bool, string) { s := c.mirrorSummary("ctl"); return s == "IPv4 :80=10.9.9.9/true", s })
	for _, name := range []string{"sel", "skip"} {
		if s := c.mirrorSummary(name); s != "" {
			t.Fatalf("%s mirrored: %s", name, s)
		}
	}
}
