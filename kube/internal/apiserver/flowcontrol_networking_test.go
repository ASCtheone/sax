package apiserver

import (
	"net/http"
	"testing"
)

const flowcontrolGV = "/apis/flowcontrol.apiserver.k8s.io/v1"

func TestFlowSchemas(t *testing.T) {
	_, h := surfaceServer(t)
	rules := []any{map[string]any{"subjects": []any{map[string]any{"kind": "User", "user": map[string]any{"name": "alice"}}},
		"resourceRules": []any{map[string]any{"verbs": []any{"get"}, "apiGroups": []any{""}, "resources": []any{"pods"}, "namespaces": []any{"*"}}}}}
	fs := func(precedence int, pl string, rules []any) map[string]any {
		return map[string]any{"spec": map[string]any{"matchingPrecedence": precedence, "priorityLevelConfiguration": map[string]any{"name": pl},
			"distinguisherMethod": map[string]any{"type": "ByNamespace"}, "rules": rules}}
	}
	subjectRules := func(s map[string]any) []any {
		return []any{map[string]any{"subjects": []any{s}, "nonResourceRules": []any{map[string]any{"verbs": []any{"*"}, "nonResourceURLs": []any{"*"}}}}}
	}
	runKind(t, h, kindCase{
		path: flowcontrolGV + "/flowschemas", obj: fs(500, "catch-all", rules),
		cells: []string{"catch-all", "500", "ByNamespace", "?"},
		invalid: map[string]map[string]any{
			"precedence":  fs(0, "catch-all", rules),
			"no level":    fs(5, "", rules),
			"no subjects": fs(5, "x", []any{map[string]any{"nonResourceRules": []any{map[string]any{"verbs": []any{"*"}, "nonResourceURLs": []any{"*"}}}}}),
			"no rules":    fs(5, "x", []any{map[string]any{"subjects": []any{map[string]any{"kind": "Group", "group": map[string]any{"name": "g"}}}}}),
			"kind":        fs(5, "x", subjectRules(map[string]any{"kind": "Robot"})),
			"user":        fs(5, "x", subjectRules(map[string]any{"kind": "User"})),
			"group":       fs(5, "x", subjectRules(map[string]any{"kind": "Group", "group": map[string]any{}})),
			"sa":          fs(5, "x", subjectRules(map[string]any{"kind": "ServiceAccount", "serviceAccount": map[string]any{"name": "a"}})),
			"namespaces": fs(5, "x", []any{map[string]any{"subjects": []any{map[string]any{"kind": "Group", "group": map[string]any{"name": "g"}}},
				"resourceRules": []any{map[string]any{"verbs": []any{"get"}, "apiGroups": []any{""}, "resources": []any{"pods"}}}}}),
		},
		update:   `{"spec":{"matchingPrecedence":600}}`,
		status:   `{"status":{"conditions":[{"type":"Dangling","status":"False"}]}}`,
		statusAt: []string{"status", "conditions"}, want: []any{map[string]any{"type": "Dangling", "status": "False", "lastTransitionTime": nil}},
	})
	m := expect(t, do(t, h, http.MethodGet, flowcontrolGV+"/flowschemas/catch-all", nil), 200, "")
	if dig(m, "spec", "matchingPrecedence") != float64(10000) || dig(m, "metadata", "annotations", "apf.kubernetes.io/autoupdate-spec") != "true" {
		t.Fatalf("catch-all %v", m)
	}
	expect(t, do(t, h, http.MethodGet, flowcontrolGV+"/flowschemas/exempt", nil), 200, "")
}

func TestPriorityLevelConfigurations(t *testing.T) {
	_, h := surfaceServer(t)
	limited := func(resp map[string]any) map[string]any {
		return map[string]any{"spec": map[string]any{"type": "Limited", "limited": map[string]any{"limitResponse": resp}}}
	}
	queue := func(q map[string]any) map[string]any { return limited(map[string]any{"type": "Queue", "queuing": q}) }
	runKind(t, h, kindCase{
		path: flowcontrolGV + "/prioritylevelconfigurations", obj: queue(map[string]any{}),
		cells: []string{"Limited", "30", "64", "8", "50"},
		invalid: map[string]map[string]any{
			"type":       {"spec": map[string]any{"type": "Sometimes"}},
			"no limited": {"spec": map[string]any{"type": "Limited"}},
			"both":       {"spec": map[string]any{"type": "Exempt", "limited": map[string]any{"limitResponse": map[string]any{"type": "Reject"}}}},
			"no queuing": limited(map[string]any{"type": "Queue"}),
			"queuing":    limited(map[string]any{"type": "Reject", "queuing": map[string]any{"queues": 1}}),
			"response":   limited(map[string]any{"type": "Drop"}),
			"hand":       queue(map[string]any{"queues": 2, "handSize": 3}),
			"queues":     queue(map[string]any{"queues": 1000}),
			"length":     queue(map[string]any{"queueLengthLimit": -1}),
			"percent":    {"spec": map[string]any{"type": "Exempt", "exempt": map[string]any{"lendablePercent": 101}}},
			"shares": {"spec": map[string]any{"type": "Limited", "limited": map[string]any{"nominalConcurrencyShares": -1,
				"limitResponse": map[string]any{"type": "Reject"}}}},
		},
		update:   `{"spec":{"limited":{"lendablePercent":10}}}`,
		status:   `{"status":{"conditions":[{"type":"ConcurrencyShared","status":"True"}]}}`,
		statusAt: []string{"status", "conditions"}, want: []any{map[string]any{"type": "ConcurrencyShared", "status": "True", "lastTransitionTime": nil}},
	})
	tbl := expect(t, do(t, h, http.MethodGet, flowcontrolGV+"/prioritylevelconfigurations/exempt", nil, "Accept", tableAccept), 200, "")
	if row := tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any); row[1] != "Exempt" || row[2] != "<none>" {
		t.Fatalf("exempt %v", row)
	}
}

const networkingGV = "/apis/networking.k8s.io/v1"

func TestIPAddresses(t *testing.T) {
	_, h := testServer(t)
	ref := func(ns string) map[string]any {
		return map[string]any{"spec": map[string]any{"parentRef": map[string]any{"resource": "services", "namespace": ns, "name": "web"}}}
	}
	path := networkingGV + "/ipaddresses"
	expect(t, do(t, h, http.MethodPost, path, named("10.96.0.10", ref("default"))), 201, "")
	tbl := expect(t, do(t, h, http.MethodGet, path+"/10.96.0.10", nil, "Accept", tableAccept), 200, "")
	if c := tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any)[1]; c != "services/default/web" {
		t.Fatalf("cell %v", c)
	}
	for name, obj := range map[string]map[string]any{"not-an-ip": ref("default"), "2001:DB8::1": ref("default"),
		"10.0.0.1": {"spec": map[string]any{}}, "10.0.0.2": ref("Bad_NS")} {
		if rec := do(t, h, http.MethodPost, path, named(name, obj)); rec.Code != 422 {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	// any canonical address, as upstream's (conformance names one link-local)
	expect(t, do(t, h, http.MethodPost, path, named("fe80::42:1dff:fe84:f9e2", ref("default"))), 201, "")
	expect(t, do(t, h, http.MethodGet, path+"/fe80::42:1dff:fe84:f9e2", nil), 200, "")
	expect(t, do(t, h, http.MethodPatch, path+"/10.96.0.10", `{"spec":{"parentRef":{"name":"other"}}}`, "Content-Type", mergePatch), 422, "")
	expect(t, do(t, h, http.MethodPost, path, named("2001:db8::1", map[string]any{"spec": map[string]any{"parentRef": map[string]any{
		"group": "example.com", "resource": "gateways", "name": "gw"}}})), 201, "")
	tbl = expect(t, do(t, h, http.MethodGet, path+"/2001:db8::1", nil, "Accept", tableAccept), 200, "")
	if c := tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any)[1]; c != "gateways.example.com/gw" {
		t.Fatalf("cell %v", c)
	}
	expect(t, do(t, h, http.MethodDelete, path+"/10.96.0.10", nil), 200, "")
}

func TestServiceCIDRs(t *testing.T) {
	_, h := surfaceServer(t)
	cidrs := func(c ...any) map[string]any { return map[string]any{"spec": map[string]any{"cidrs": c}} }
	runKind(t, h, kindCase{
		path: networkingGV + "/servicecidrs", obj: cidrs("10.200.0.0/24"),
		cells: []string{"10.200.0.0/24"},
		invalid: map[string]map[string]any{
			"none":      cidrs(),
			"three":     cidrs("10.1.0.0/24", "fd00::/64", "10.2.0.0/24"),
			"same":      cidrs("10.1.0.0/24", "10.2.0.0/24"),
			"host bits": cidrs("10.1.0.1/24"),
		},
		update:   `{"spec":{"cidrs":["10.200.0.0/24","fd00:1::/112"]}}`,
		refused:  `{"spec":{"cidrs":["10.201.0.0/24"]}}`,
		status:   `{"status":{"conditions":[{"type":"Ready","status":"True","reason":"R","message":"","lastTransitionTime":"2026-12-29T12:00:00Z"}]}}`,
		statusAt: []string{"status", "conditions"},
		want:     []any{map[string]any{"type": "Ready", "status": "True", "reason": "R", "message": "", "lastTransitionTime": "2026-12-29T12:00:00Z"}},
	})
	m := expect(t, do(t, h, http.MethodGet, networkingGV+"/servicecidrs/kubernetes", nil), 200, "")
	if dig(m, "spec", "cidrs").([]any)[0] != DefaultServiceCIDR || dig(m, "status", "conditions").([]any)[0].(map[string]any)["type"] != "Ready" {
		t.Fatalf("kubernetes %v", m)
	}
}
