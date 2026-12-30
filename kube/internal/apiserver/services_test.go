package apiserver

import (
	"net/http"
	"testing"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	svcPath   = "/api/v1/namespaces/default/services"
	slicePath = "/apis/discovery.k8s.io/v1/namespaces/default/endpointslices"
)

func svc(name string, spec map[string]any) map[string]any {
	return map[string]any{"metadata": map[string]any{"name": name}, "spec": spec}
}

func web(port int) map[string]any {
	return map[string]any{"selector": map[string]any{"app": "web"}, "ports": []any{map[string]any{"port": port}}}
}

func port0(m map[string]any) map[string]any {
	return dig(m, "spec", "ports").([]any)[0].(map[string]any)
}

func TestServices(t *testing.T) {
	_, h := testServer(t)
	m := expect(t, do(t, h, http.MethodPost, svcPath, svc("web", web(80))), 201, "")
	p := port0(m)
	if dig(m, "spec", "clusterIP") != "10.96.0.2" || dig(m, "spec", "type") != "ClusterIP" || dig(m, "spec", "sessionAffinity") != "None" ||
		p["protocol"] != "TCP" || p["targetPort"] != float64(80) || p["nodePort"] != nil {
		t.Fatalf("defaults %v", dig(m, "spec"))
	}
	m = expect(t, do(t, h, http.MethodPost, svcPath, svc("api", web(81))), 201, "")
	if dig(m, "spec", "clusterIP") != "10.96.0.3" {
		t.Fatalf("second IP %v", dig(m, "spec", "clusterIP"))
	}
	fixed := web(80)
	fixed["clusterIP"] = "10.96.0.50"
	expect(t, do(t, h, http.MethodPost, svcPath, svc("fixed", fixed)), 201, "")
	for name, spec := range map[string]map[string]any{
		"taken":             {"clusterIP": "10.96.0.50", "ports": []any{map[string]any{"port": 1}}},
		"outside":           {"clusterIP": "10.1.0.1", "ports": []any{map[string]any{"port": 1}}},
		"two unnamed ports": {"ports": []any{map[string]any{"port": 1}, map[string]any{"port": 2}}},
		"no ports":          {"selector": map[string]any{"a": "b"}},
		"bad type":          {"type": "Magic", "ports": []any{map[string]any{"port": 1}}},
		"bad node port":     {"type": "NodePort", "ports": []any{map[string]any{"port": 1, "nodePort": 80}}},
		"bad affinity":      {"sessionAffinity": "Sticky", "ports": []any{map[string]any{"port": 1}}},
	} {
		t.Run(name, func(t *testing.T) {
			expect(t, do(t, h, http.MethodPost, svcPath, svc("bad", spec)), 422, metav1.StatusReasonInvalid)
		})
	}
	// headless and external name services have no cluster IP
	m = expect(t, do(t, h, http.MethodPost, svcPath, svc("db", map[string]any{"clusterIP": "None", "selector": map[string]any{"app": "db"}})), 201, "")
	if dig(m, "spec", "clusterIP") != "None" {
		t.Fatalf("headless %v", dig(m, "spec"))
	}
	m = expect(t, do(t, h, http.MethodPost, svcPath, svc("ext", map[string]any{"type": "ExternalName", "externalName": "db.example.com"})), 201, "")
	if dig(m, "spec", "clusterIP") != nil {
		t.Fatalf("external name %v", dig(m, "spec"))
	}
	// a dry run claims nothing for good
	dry := web(80)
	dry["clusterIP"] = "10.96.0.60"
	expect(t, do(t, h, http.MethodPost, svcPath+"?dryRun=All", svc("dry", dry)), 201, "")
	expect(t, do(t, h, http.MethodPost, svcPath, svc("wet", dry)), 201, "")
	// a deleted service's IP is free again
	expect(t, do(t, h, http.MethodDelete, svcPath+"/fixed", nil), 200, "")
	expect(t, do(t, h, http.MethodPost, svcPath, svc("refixed", fixed)), 201, "")
}

func TestNodePorts(t *testing.T) {
	_, h := testServer(t)
	np := web(80)
	np["type"] = "NodePort"
	m := expect(t, do(t, h, http.MethodPost, svcPath, svc("web", np)), 201, "")
	if port0(m)["nodePort"] != float64(30000) || dig(m, "spec", "externalTrafficPolicy") != "Cluster" {
		t.Fatalf("node port %v", dig(m, "spec"))
	}
	fixed := web(80)
	fixed["type"] = "NodePort"
	fixed["ports"] = []any{map[string]any{"port": 80, "nodePort": 30080}}
	expect(t, do(t, h, http.MethodPost, svcPath, svc("fixed", fixed)), 201, "")
	expect(t, do(t, h, http.MethodPost, svcPath, svc("again", fixed)), 422, metav1.StatusReasonInvalid)
	tbl := expect(t, do(t, h, http.MethodGet, svcPath+"/fixed", nil, "Accept", tableAccept), 200, "")
	if cells := tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any); cells[1] != "NodePort" || cells[4] != "80:30080/TCP" || cells[5] != "app=web" {
		t.Fatalf("table %v", cells)
	}
	// a full update without the IPs (kubectl apply, replace) keeps them
	cur := expect(t, do(t, h, http.MethodGet, svcPath+"/fixed", nil), 200, "")
	upd := svc("fixed", web(80))
	upd["spec"].(map[string]any)["type"] = "NodePort"
	upd["metadata"].(map[string]any)["resourceVersion"] = dig(cur, "metadata", "resourceVersion")
	m = expect(t, do(t, h, http.MethodPut, svcPath+"/fixed", upd), 200, "")
	if dig(m, "spec", "clusterIP") != dig(cur, "spec", "clusterIP") || port0(m)["nodePort"] != float64(30080) {
		t.Fatalf("update %v", dig(m, "spec"))
	}
	expect(t, do(t, h, http.MethodPatch, svcPath+"/fixed", `{"spec":{"clusterIP":"10.96.0.99","clusterIPs":["10.96.0.99"]}}`,
		"Content-Type", "application/merge-patch+json"), 422, metav1.StatusReasonInvalid)
	// back to ClusterIP: its node port is freed
	m = expect(t, do(t, h, http.MethodPatch, svcPath+"/fixed", `{"spec":{"type":"ClusterIP"}}`, "Content-Type", "application/merge-patch+json"), 200, "")
	if port0(m)["nodePort"] != nil {
		t.Fatalf("node port kept %v", dig(m, "spec"))
	}
	expect(t, do(t, h, http.MethodPost, svcPath, svc("again", fixed)), 201, "")
	// session affinity defaults
	aff := web(80)
	aff["sessionAffinity"] = "ClientIP"
	m = expect(t, do(t, h, http.MethodPost, svcPath, svc("sticky", aff)), 201, "")
	if dig(m, "spec", "sessionAffinityConfig", "clientIP", "timeoutSeconds") != float64(10800) {
		t.Fatalf("affinity %v", dig(m, "spec"))
	}
}

func TestServiceCIDR(t *testing.T) {
	s, h := testServer(t)
	for _, bad := range []string{"bogus", "fd00::/108", "10.96.0.1/24", "10.96.0.0/30", "10.0.0.0/4"} {
		if err := s.SetServiceCIDR(bad); err == nil {
			t.Errorf("took %s", bad)
		}
	}
	if err := s.SetServiceCIDR("10.43.0.0/28"); err != nil || s.ServiceCIDR().String() != "10.43.0.0/28" {
		t.Fatal(err)
	}
	for i := 0; i < 13; i++ { // .2 to .14
		expect(t, do(t, h, http.MethodPost, svcPath, svc("s"+string(rune('a'+i)), web(80))), 201, "")
	}
	expect(t, do(t, h, http.MethodPost, svcPath, svc("full", web(80))), 500, metav1.StatusReasonInternalError)
}

func TestEndpointSlices(t *testing.T) {
	_, h := testServer(t)
	slice := func(addrType string, addrs ...string) map[string]any {
		return map[string]any{"metadata": map[string]any{"name": "web-abc"}, "addressType": addrType,
			"endpoints": []any{map[string]any{"addresses": addrs}}, "ports": []any{map[string]any{"name": "", "port": 8080}}}
	}
	m := expect(t, do(t, h, http.MethodPost, slicePath, slice("IPv4", "10.244.0.5")), 201, "")
	if dig(m, "ports").([]any)[0].(map[string]any)["protocol"] != "TCP" {
		t.Fatalf("slice %v", m)
	}
	tbl := expect(t, do(t, h, http.MethodGet, slicePath+"/web-abc", nil, "Accept", tableAccept), 200, "")
	if cells := tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any); cells[1] != "IPv4" || cells[2] != "8080" || cells[3] != "10.244.0.5" {
		t.Fatalf("table %v", cells)
	}
	for name, body := range map[string]map[string]any{
		"bad address": slice("IPv4", "10.244.0.500"),
		"bad type":    slice("Carrier-Pigeon", "x"),
		"no address":  slice("IPv4"),
	} {
		t.Run(name, func(t *testing.T) {
			body["metadata"] = map[string]any{"name": "bad"}
			expect(t, do(t, h, http.MethodPost, slicePath, body), 422, metav1.StatusReasonInvalid)
		})
	}
	expect(t, do(t, h, http.MethodPatch, slicePath+"/web-abc", `{"addressType":"FQDN"}`, "Content-Type", "application/merge-patch+json"), 422, metav1.StatusReasonInvalid)
}

func TestServiceCells(t *testing.T) {
	es := &discoveryv1.EndpointSlice{Endpoints: []discoveryv1.Endpoint{{Addresses: []string{"a", "b"}}, {Addresses: []string{"c", "d", "e"}}}}
	if got := sliceEndpoints(es); got != "a,b,c + 2 more..." {
		t.Errorf("endpoints %q", got)
	}
	if got := sliceEndpoints(&discoveryv1.EndpointSlice{}); got != "<unset>" || slicePorts(&discoveryv1.EndpointSlice{}) != "<unset>" {
		t.Errorf("empty %q", got)
	}
	lb := &corev1.Service{Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer}}
	if externalIPCell(lb) != "<pending>" || portsCell(lb) != "<none>" || selectorCell(nil) != "<none>" {
		t.Error("load balancer cells")
	}
	lb.Spec.ExternalIPs = []string{"198.51.100.1", "198.51.100.2"}
	if externalIPCell(lb) != "198.51.100.1,198.51.100.2" {
		t.Error("external IPs")
	}
}
