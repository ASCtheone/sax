package apiserver

import (
	"net/http"
	"testing"
)

const resourceGV = "/apis/resource.k8s.io/v1"

func celSelector(expr string) []any {
	return []any{map[string]any{"cel": map[string]any{"expression": expr}}}
}

func TestDeviceClasses(t *testing.T) {
	_, h := testServer(t)
	runKind(t, h, kindCase{
		path: resourceGV + "/deviceclasses", obj: map[string]any{"spec": map[string]any{"selectors": celSelector(`device.driver == "gpu.example.com"`)}},
		cells: []string{},
		invalid: map[string]map[string]any{
			"empty expression": {"spec": map[string]any{"selectors": celSelector(" ")}},
			"no cel":           {"spec": map[string]any{"selectors": []any{map[string]any{}}}},
			"opaque":           {"spec": map[string]any{"config": []any{map[string]any{"opaque": map[string]any{"driver": "d.example.com"}}}}},
		},
		update: `{"spec":{"selectors":[{"cel":{"expression":"true"}}]}}`,
	})
}

func claimSpec(requests ...any) map[string]any {
	return map[string]any{"devices": map[string]any{"requests": requests}}
}

func exactly(name, class string, extra map[string]any) map[string]any {
	e := map[string]any{"deviceClassName": class}
	for k, v := range extra {
		e[k] = v
	}
	return map[string]any{"name": name, "exactly": e}
}

func TestResourceClaims(t *testing.T) {
	_, h := testServer(t)
	path := resourceGV + "/namespaces/default/resourceclaims"
	runKind(t, h, kindCase{
		path: path, namespaced: true, obj: map[string]any{"spec": claimSpec(exactly("gpu", "gpus", nil))},
		cells: []string{"pending"},
		invalid: map[string]map[string]any{
			"no class":   {"spec": claimSpec(exactly("gpu", "", nil))},
			"bad name":   {"spec": claimSpec(exactly("GPU", "gpus", nil))},
			"duplicate":  {"spec": claimSpec(exactly("a", "gpus", nil), exactly("a", "gpus", nil))},
			"neither":    {"spec": claimSpec(map[string]any{"name": "a"})},
			"mode":       {"spec": claimSpec(exactly("a", "gpus", map[string]any{"allocationMode": "Some"}))},
			"count":      {"spec": claimSpec(exactly("a", "gpus", map[string]any{"count": -1}))},
			"all counts": {"spec": claimSpec(exactly("a", "gpus", map[string]any{"allocationMode": "All", "count": 2}))},
			"sub class": {"spec": claimSpec(map[string]any{"name": "a", "firstAvailable": []any{
				map[string]any{"name": "s", "deviceClassName": ""}}})},
		},
		update:   `{"metadata":{"labels":{"a":"b"}}}`,
		refused:  `{"spec":{"devices":{"requests":[{"name":"gpu","exactly":{"deviceClassName":"other"}}]}}}`,
		status:   `{"status":{"allocation":{"devices":{"results":[{"request":"gpu","driver":"gpu.example.com","pool":"p","device":"d0"}]}}}}`,
		statusAt: []string{"status", "allocation", "devices", "results"}, want: []any{map[string]any{"request": "gpu", "driver": "gpu.example.com", "pool": "p", "device": "d0"}},
	})
	m := expect(t, do(t, h, http.MethodPost, path, map[string]any{"metadata": map[string]any{"name": "two"},
		"spec": claimSpec(map[string]any{"name": "a", "firstAvailable": []any{map[string]any{"name": "s", "deviceClassName": "gpus"}}})}), 201, "")
	if r := dig(m, "spec", "devices", "requests").([]any)[0].(map[string]any)["firstAvailable"].([]any)[0].(map[string]any); r["count"] != float64(1) || r["allocationMode"] != "ExactCount" {
		t.Fatalf("defaults %v", r)
	}
	expect(t, do(t, h, http.MethodPatch, path+"/two/status", `{"status":{"reservedFor":[{"resource":"pods","name":"p","uid":"u"}]}}`, "Content-Type", mergePatch), 422, "")
	if c := claimStateOf(t, h, path+"/two"); c != "pending" {
		t.Fatalf("state %s", c)
	}
}

func claimStateOf(t *testing.T, h http.Handler, path string) string {
	t.Helper()
	tbl := expect(t, do(t, h, http.MethodGet, path, nil, "Accept", tableAccept), 200, "")
	return tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any)[1].(string)
}

func TestResourceClaimTemplates(t *testing.T) {
	_, h := testServer(t)
	runKind(t, h, kindCase{
		path: resourceGV + "/namespaces/default/resourceclaimtemplates", namespaced: true,
		obj:     map[string]any{"spec": map[string]any{"spec": claimSpec(exactly("gpu", "gpus", nil))}},
		cells:   []string{},
		invalid: map[string]map[string]any{"no class": {"spec": map[string]any{"spec": claimSpec(exactly("gpu", "", nil))}}},
		update:  `{"metadata":{"labels":{"a":"b"}}}`,
		refused: `{"spec":{"spec":{"devices":{"requests":[{"name":"x","exactly":{"deviceClassName":"gpus"}}]}}}}`,
	})
}

func slice(node string, extra map[string]any) map[string]any {
	sp := map[string]any{"driver": "gpu.example.com", "pool": map[string]any{"name": "pool-a", "generation": 1, "resourceSliceCount": 1},
		"devices": []any{map[string]any{"name": "d0"}}}
	if node != "" {
		sp["nodeName"] = node
	}
	for k, v := range extra {
		sp[k] = v
	}
	return map[string]any{"spec": sp}
}

func TestResourceSlices(t *testing.T) {
	_, h := testServer(t)
	runKind(t, h, kindCase{
		path: resourceGV + "/resourceslices", obj: slice("node-1", nil),
		cells:         []string{"node-1", "gpu.example.com", "pool-a"},
		fieldSelector: "spec.nodeName%3Dnode-1",
		invalid: map[string]map[string]any{
			"no node":     slice("", nil),
			"two nodes":   slice("node-1", map[string]any{"allNodes": true}),
			"no driver":   slice("node-1", map[string]any{"driver": ""}),
			"no pool":     slice("node-1", map[string]any{"pool": map[string]any{"resourceSliceCount": 1}}),
			"count":       slice("node-1", map[string]any{"pool": map[string]any{"name": "p", "resourceSliceCount": 0}}),
			"generation":  slice("node-1", map[string]any{"pool": map[string]any{"name": "p", "resourceSliceCount": 1, "generation": -1}}),
			"device name": slice("node-1", map[string]any{"devices": []any{map[string]any{"name": "D"}}}),
			"duplicate":   slice("node-1", map[string]any{"devices": []any{map[string]any{"name": "d"}, map[string]any{"name": "d"}}}),
		},
		update:  `{"spec":{"pool":{"generation":2}}}`,
		refused: `{"spec":{"driver":"other.example.com"}}`,
	})
	expect(t, do(t, h, http.MethodPost, resourceGV+"/resourceslices", named("all", slice("", map[string]any{"allNodes": true}))), 201, "")
	if got := names(expect(t, do(t, h, http.MethodGet, resourceGV+"/resourceslices?fieldSelector=spec.driver%3Dgpu.example.com,spec.pool.name%3Dpool-a", nil), 200, "")); len(got) != 1 {
		t.Fatalf("by driver %v", got)
	}
}

func TestDeviceTaintRules(t *testing.T) {
	_, h := testServer(t)
	rule := func(key, effect string) map[string]any {
		return map[string]any{"spec": map[string]any{"deviceSelector": map[string]any{"driver": "gpu.example.com"},
			"taint": map[string]any{"key": key, "value": "v", "effect": effect}}}
	}
	runKind(t, h, kindCase{
		path: resourceGV + "/devicetaintrules", obj: rule("example.com/broken", "NoSchedule"),
		cells:    []string{},
		invalid:  map[string]map[string]any{"key": rule("-", "NoSchedule"), "effect": rule("k", "Sometimes")},
		update:   `{"spec":{"taint":{"effect":"NoExecute"}}}`,
		status:   `{"status":{"conditions":[{"type":"EvictionInProgress","status":"False","reason":"Done","message":"","lastTransitionTime":"2026-12-29T12:00:00Z"}]}}`,
		statusAt: []string{"status", "conditions"}, want: []any{map[string]any{"type": "EvictionInProgress", "status": "False", "reason": "Done", "message": "", "lastTransitionTime": "2026-12-29T12:00:00Z"}},
	})
}
