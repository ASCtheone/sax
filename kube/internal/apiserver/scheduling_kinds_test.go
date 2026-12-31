package apiserver

import (
	"net/http"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const priorityClassesPath = "/apis/scheduling.k8s.io/v1/priorityclasses"

// surfaceServer is a test server with the built-in objects.
func surfaceServer(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	s, h := testServer(t)
	for range 2 { // the second time: nothing to do
		if err := s.EnsureBuiltinObjects(); err != nil {
			t.Fatal(err)
		}
	}
	return s, h
}

func TestPriorityClasses(t *testing.T) {
	_, h := surfaceServer(t)
	runKind(t, h, kindCase{
		path: priorityClassesPath, obj: map[string]any{"value": 1000, "description": "high"},
		cells: []string{"1000", "false", "PreemptLowerPriority"},
		invalid: map[string]map[string]any{
			"too high": {"value": 2000000000},
			"policy":   {"value": 1, "preemptionPolicy": "Sometimes"},
		},
		update:  `{"description":"higher"}`,
		refused: `{"value":2000}`,
	})
	m := expect(t, do(t, h, http.MethodGet, priorityClassesPath+"/system-node-critical", nil), 200, "")
	if m["value"] != float64(2000001000) {
		t.Fatalf("system-node-critical %v", m)
	}
	expect(t, do(t, h, http.MethodDelete, priorityClassesPath+"/system-cluster-critical", nil), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, h, http.MethodPost, priorityClassesPath, map[string]any{"metadata": map[string]any{"name": "system-mine"}, "value": 1}), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, h, http.MethodPost, priorityClassesPath, map[string]any{"metadata": map[string]any{"name": "def"}, "value": 5, "globalDefault": true}), 201, "")
	expect(t, do(t, h, http.MethodPost, priorityClassesPath, map[string]any{"metadata": map[string]any{"name": "def2"}, "value": 6, "globalDefault": true}), 403, metav1.StatusReasonForbidden)
	if d := discovered(t, h, "/apis/scheduling.k8s.io/v1", "priorityclasses"); d["shortNames"].([]any)[0] != "pc" {
		t.Fatalf("discovery %v", d)
	}
}

func TestPodPriorityAdmission(t *testing.T) {
	_, h := surfaceServer(t)
	m := expect(t, do(t, h, http.MethodPost, podsPath, pod("plain", map[string]any{"name": "c", "image": "i"})), 201, "")
	if dig(m, "spec", "priority") != float64(0) || dig(m, "spec", "preemptionPolicy") != "PreemptLowerPriority" {
		t.Fatalf("no class: %v", m["spec"])
	}
	expect(t, do(t, h, http.MethodPost, priorityClassesPath, map[string]any{"metadata": map[string]any{"name": "low"}, "value": -5,
		"globalDefault": true, "preemptionPolicy": "Never"}), 201, "")
	m = expect(t, do(t, h, http.MethodPost, podsPath, pod("dflt", map[string]any{"name": "c", "image": "i"})), 201, "")
	if dig(m, "spec", "priorityClassName") != "low" || dig(m, "spec", "priority") != float64(-5) || dig(m, "spec", "preemptionPolicy") != "Never" {
		t.Fatalf("default class: %v", m["spec"])
	}
	withClass := func(name, class string, extra map[string]any) map[string]any {
		p := pod(name, map[string]any{"name": "c", "image": "i"})
		spec := p["spec"].(map[string]any)
		spec["priorityClassName"] = class
		for k, v := range extra {
			spec[k] = v
		}
		return p
	}
	m = expect(t, do(t, h, http.MethodPost, podsPath, withClass("crit", "system-node-critical", nil)), 201, "")
	if dig(m, "spec", "priority") != float64(2000001000) {
		t.Fatalf("system class: %v", m["spec"])
	}
	expect(t, do(t, h, http.MethodPost, podsPath, withClass("none", "missing", nil)), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, h, http.MethodPost, podsPath, withClass("other", "low", map[string]any{"priority": 7})), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, h, http.MethodPost, podsPath, withClass("policy", "low", map[string]any{"preemptionPolicy": "PreemptLowerPriority"})), 403, metav1.StatusReasonForbidden)
}
