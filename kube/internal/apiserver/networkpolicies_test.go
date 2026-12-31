package apiserver

import (
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const npPath = "/apis/networking.k8s.io/v1/namespaces/default/networkpolicies"

func netpol(name string, spec map[string]any) map[string]any {
	return map[string]any{"metadata": map[string]any{"name": name}, "spec": spec}
}

func TestNetworkPolicies(t *testing.T) {
	_, h := testServer(t)
	// policyTypes default from the rules: Ingress always, Egress with egress rules
	m := expect(t, do(t, h, http.MethodPost, npPath, netpol("deny", map[string]any{"podSelector": map[string]any{}})), 201, "")
	if got := dig(m, "spec", "policyTypes").([]any); len(got) != 1 || got[0] != "Ingress" {
		t.Fatalf("policyTypes %v", got)
	}
	m = expect(t, do(t, h, http.MethodPost, npPath, netpol("both", map[string]any{
		"podSelector": map[string]any{"matchLabels": map[string]any{"app": "web"}},
		"ingress": []any{map[string]any{
			"from": []any{
				map[string]any{"podSelector": map[string]any{"matchLabels": map[string]any{"role": "client"}}},
				map[string]any{"namespaceSelector": map[string]any{}, "podSelector": map[string]any{}},
				map[string]any{"ipBlock": map[string]any{"cidr": "10.0.0.0/8", "except": []any{"10.1.0.0/16"}}},
			},
			"ports": []any{
				map[string]any{"port": 80},
				map[string]any{"protocol": "UDP", "port": "dns"},
				map[string]any{"port": 8000, "endPort": 8080},
			},
		}},
		"egress": []any{map[string]any{"ports": []any{map[string]any{"protocol": "UDP", "port": 53}}}},
	})), 201, "")
	if got := dig(m, "spec", "policyTypes").([]any); len(got) != 2 || got[1] != "Egress" {
		t.Fatalf("policyTypes %v", got)
	}
	if p := dig(m, "spec", "ingress").([]any)[0].(map[string]any)["ports"].([]any)[0].(map[string]any); p["protocol"] != "TCP" {
		t.Fatalf("protocol default %v", p)
	}
	// given policyTypes are kept
	m = expect(t, do(t, h, http.MethodPost, npPath, netpol("egress-only", map[string]any{
		"podSelector": map[string]any{}, "policyTypes": []any{"Egress"}})), 201, "")
	if got := dig(m, "spec", "policyTypes").([]any); len(got) != 1 || got[0] != "Egress" {
		t.Fatalf("policyTypes %v", got)
	}
	rec := do(t, h, http.MethodGet, npPath, nil, "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
	for _, want := range []string{`"Pod-Selector"`, `"app=web"`, `"\u003cnone\u003e"`, `"Age"`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("table lacks %s: %s", want, rec.Body.String())
		}
	}
}

func TestNetworkPolicyValidation(t *testing.T) {
	_, h := testServer(t)
	peer := func(p map[string]any) map[string]any {
		return map[string]any{"podSelector": map[string]any{}, "ingress": []any{map[string]any{"from": []any{p}}}}
	}
	port := func(p map[string]any) map[string]any {
		return map[string]any{"podSelector": map[string]any{}, "ingress": []any{map[string]any{"ports": []any{p}}}}
	}
	bad := map[string]map[string]any{
		"policy type":     {"podSelector": map[string]any{}, "policyTypes": []any{"Sideways"}},
		"three types":     {"podSelector": map[string]any{}, "policyTypes": []any{"Ingress", "Egress", "Ingress"}},
		"selector":        {"podSelector": map[string]any{"matchLabels": map[string]any{"bad key!": "x"}}},
		"empty peer":      peer(map[string]any{}),
		"ipBlock and pod": peer(map[string]any{"podSelector": map[string]any{}, "ipBlock": map[string]any{"cidr": "10.0.0.0/8"}}),
		"no cidr":         peer(map[string]any{"ipBlock": map[string]any{"cidr": ""}}),
		"bad cidr":        peer(map[string]any{"ipBlock": map[string]any{"cidr": "10.0.0.300/8"}}),
		"except outside":  peer(map[string]any{"ipBlock": map[string]any{"cidr": "10.0.0.0/16", "except": []any{"10.2.0.0/24"}}}),
		"except equal":    peer(map[string]any{"ipBlock": map[string]any{"cidr": "10.0.0.0/16", "except": []any{"10.0.0.0/16"}}}),
		"except family":   peer(map[string]any{"ipBlock": map[string]any{"cidr": "10.0.0.0/16", "except": []any{"fd00::/64"}}}),
		"bad except":      peer(map[string]any{"ipBlock": map[string]any{"cidr": "10.0.0.0/16", "except": []any{"nope"}}}),
		"ns selector":     peer(map[string]any{"namespaceSelector": map[string]any{"matchExpressions": []any{map[string]any{"key": "a", "operator": "In"}}}}),
		"protocol":        port(map[string]any{"protocol": "ICMP", "port": 1}),
		"port zero":       port(map[string]any{"port": 0}),
		"port big":        port(map[string]any{"port": 70000}),
		"port name":       port(map[string]any{"port": "-bad-"}),
		"endPort below":   port(map[string]any{"port": 90, "endPort": 80}),
		"endPort big":     port(map[string]any{"port": 90, "endPort": 70000}),
		"endPort named":   port(map[string]any{"port": "http", "endPort": 80}),
		"endPort alone":   port(map[string]any{"endPort": 80}),
		"egress peer":     {"podSelector": map[string]any{}, "egress": []any{map[string]any{"to": []any{map[string]any{}}}}},
		"egress port":     {"podSelector": map[string]any{}, "egress": []any{map[string]any{"ports": []any{map[string]any{"port": 0}}}}},
	}
	for name, spec := range bad {
		t.Run(name, func(t *testing.T) {
			expect(t, do(t, h, http.MethodPost, npPath, netpol("bad", spec)), 422, metav1.StatusReasonInvalid)
		})
	}
	expect(t, do(t, h, http.MethodPost, npPath, netpol("Bad_Name", map[string]any{"podSelector": map[string]any{}})), 422, metav1.StatusReasonInvalid)
	// a peer with only a namespace selector, and a port with only a protocol
	expect(t, do(t, h, http.MethodPost, npPath, netpol("ok", map[string]any{"podSelector": map[string]any{},
		"ingress": []any{map[string]any{"from": []any{map[string]any{"namespaceSelector": map[string]any{"matchLabels": map[string]any{"team": "a"}}}},
			"ports": []any{map[string]any{"protocol": "SCTP"}}}}})), 201, "")
}
