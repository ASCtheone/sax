package apiserver

import (
	"net/http"
	"net/netip"
	"testing"
)

func TestAPIService(t *testing.T) {
	s, h := testServer(t)
	if err := s.EnsureAPIService(netip.MustParseAddrPort("[fd00::1]:6443")); err == nil {
		t.Error("took IPv6")
	}
	if err := s.EnsureAPIService(netip.MustParseAddrPort("192.0.2.10:6443")); err != nil {
		t.Fatal(err)
	}
	m := expect(t, do(t, h, http.MethodGet, svcPath+"/kubernetes", nil), 200, "")
	if dig(m, "spec", "clusterIP") != "10.96.0.1" || port0(m)["port"] != float64(443) || port0(m)["targetPort"] != float64(6443) {
		t.Fatalf("service %v", dig(m, "spec"))
	}
	// a new address on restart: the slice follows, the service stays
	if err := s.EnsureAPIService(netip.MustParseAddrPort("192.0.2.11:6443")); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureAPIService(netip.MustParseAddrPort("192.0.2.11:6443")); err != nil {
		t.Fatal(err)
	}
	es := expect(t, do(t, h, http.MethodGet, slicePath+"/kubernetes", nil), 200, "")
	if eps := es["endpoints"].([]any); eps[0].(map[string]any)["addresses"].([]any)[0] != "192.0.2.11" {
		t.Fatalf("slice %v", es)
	}
	// several control-plane servers: all of them, in order
	if err := s.EnsureAPIService(netip.MustParseAddrPort("192.0.2.11:6443"), netip.MustParseAddr("192.0.2.9"),
		netip.MustParseAddr("192.0.2.11")); err != nil {
		t.Fatal(err)
	}
	es = expect(t, do(t, h, http.MethodGet, slicePath+"/kubernetes", nil), 200, "")
	if eps := es["endpoints"].([]any); len(eps) != 2 || eps[0].(map[string]any)["addresses"].([]any)[0] != "192.0.2.9" {
		t.Fatalf("slice %v", es)
	}
	// and its Endpoints, the same, not to be mirrored
	ep := expect(t, do(t, h, http.MethodGet, "/api/v1/namespaces/default/endpoints/kubernetes", nil), 200, "")
	subsets := ep["subsets"].([]any)
	addrs := subsets[0].(map[string]any)["addresses"].([]any)
	if len(subsets) != 1 || len(addrs) != 2 || addrs[1].(map[string]any)["ip"] != "192.0.2.11" ||
		dig(ep, "metadata", "labels", "endpointslice.kubernetes.io/skip-mirror") != "true" ||
		subsets[0].(map[string]any)["ports"].([]any)[0].(map[string]any)["port"] != float64(6443) {
		t.Fatalf("endpoints %v", ep)
	}
	if err := s.EnsureAPIService(netip.MustParseAddrPort("192.0.2.11:6443"), netip.MustParseAddr("fd00::2")); err == nil {
		t.Error("took an IPv6 server")
	}
	// the next service gets the next address
	m = expect(t, do(t, h, http.MethodPost, svcPath, svc("web", web(80))), 201, "")
	if dig(m, "spec", "clusterIP") != "10.96.0.2" {
		t.Fatalf("web %v", dig(m, "spec", "clusterIP"))
	}
}
