package apiserver

import (
	"net/http"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const runtimeClassesPath = "/apis/node.k8s.io/v1/runtimeclasses"

func TestRuntimeClasses(t *testing.T) {
	_, h := testServer(t)
	m := expect(t, do(t, h, http.MethodGet, runtimeClassesPath, nil), 200, "")
	if got := names(m); len(got) != 2 || got[0] != "runc" || got[1] != "saxvm" {
		t.Fatalf("runtime classes %v", got)
	}
	vm := expect(t, do(t, h, http.MethodGet, runtimeClassesPath+"/saxvm", nil), 200, "")
	if dig(vm, "handler") != "saxvm" || dig(vm, "overhead", "podFixed", "k.sax.dev/micro-vm") != "1" ||
		dig(vm, "scheduling", "nodeSelector", "runtime.k.sax.dev/saxvm") != "true" {
		t.Fatalf("saxvm %v", vm)
	}
	expect(t, do(t, h, http.MethodPost, runtimeClassesPath, map[string]any{"metadata": map[string]any{"name": "bad"}, "handler": "Not_A_Label"}), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, h, http.MethodPost, runtimeClassesPath, map[string]any{"metadata": map[string]any{"name": "gvisor"}, "handler": "runsc"}), 201, "")
	expect(t, do(t, h, http.MethodPatch, runtimeClassesPath+"/gvisor", `{"handler":"other"}`, "Content-Type", "application/merge-patch+json"), 422, metav1.StatusReasonInvalid)
	tbl := expect(t, do(t, h, http.MethodGet, runtimeClassesPath+"/gvisor", nil, "Accept", tableAccept), 200, "")
	if row := tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any); row[1] != "runsc" {
		t.Fatalf("table %v", row)
	}
}

func withRuntime(name string, mutate func(spec map[string]any)) map[string]any {
	p := pod(name, map[string]any{"name": "c", "image": "i"})
	spec := p["spec"].(map[string]any)
	if mutate != nil {
		mutate(spec)
	}
	return p
}

func TestPodAdmission(t *testing.T) {
	_, h := testServer(t)
	expect(t, do(t, h, http.MethodPost, runtimeClassesPath, map[string]any{"metadata": map[string]any{"name": "plain"}, "handler": "runc"}), 201, "")
	m := expect(t, do(t, h, http.MethodPost, podsPath, withRuntime("vm", func(s map[string]any) {
		s["runtimeClassName"] = "saxvm"
		s["nodeSelector"] = map[string]any{"disk": "ssd"}
	})), 201, "")
	if dig(m, "spec", "overhead", "memory") != "64Mi" || dig(m, "spec", "nodeSelector", "runtime.k.sax.dev/saxvm") != "true" ||
		dig(m, "spec", "nodeSelector", "disk") != "ssd" {
		t.Fatalf("admitted %v", dig(m, "spec"))
	}
	for name, c := range map[string]struct {
		mutate func(map[string]any)
		code   int
		reason metav1.StatusReason
	}{
		"unknown class":            {func(s map[string]any) { s["runtimeClassName"] = "nope" }, 403, metav1.StatusReasonForbidden},
		"overhead without a class": {func(s map[string]any) { s["overhead"] = map[string]any{"cpu": "1"} }, 403, metav1.StatusReasonForbidden},
		"overhead the class has none of": {func(s map[string]any) {
			s["runtimeClassName"] = "plain"
			s["overhead"] = map[string]any{"cpu": "1"}
		}, 403, metav1.StatusReasonForbidden},
		"other overhead": {func(s map[string]any) {
			s["runtimeClassName"] = "saxvm"
			s["overhead"] = map[string]any{"cpu": "1"}
		}, 403, metav1.StatusReasonForbidden},
		"selector conflict": {func(s map[string]any) {
			s["runtimeClassName"] = "saxvm"
			s["nodeSelector"] = map[string]any{"runtime.k.sax.dev/saxvm": "false"}
		}, 403, metav1.StatusReasonForbidden},
		"privileged init container in a vm": {func(s map[string]any) {
			s["runtimeClassName"] = "saxvm"
			s["initContainers"] = []any{map[string]any{"name": "i", "image": "i", "securityContext": map[string]any{"privileged": true}}}
		}, 422, metav1.StatusReasonInvalid},
		"host network in a vm": {func(s map[string]any) {
			s["runtimeClassName"] = "saxvm"
			s["hostNetwork"] = true
		}, 422, metav1.StatusReasonInvalid},
		"privileged in a vm": {func(s map[string]any) {
			s["runtimeClassName"] = "saxvm"
			s["containers"] = []any{map[string]any{"name": "a", "image": "i", "securityContext": map[string]any{"privileged": true}}}
		}, 422, metav1.StatusReasonInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			expect(t, do(t, h, http.MethodPost, podsPath, withRuntime("p", c.mutate)), c.code, c.reason)
		})
	}
	// a VM pod holds all of its containers (k5.7)
	expect(t, do(t, h, http.MethodPost, podsPath, withRuntime("duo", func(s map[string]any) {
		s["runtimeClassName"] = "saxvm"
		s["containers"] = []any{map[string]any{"name": "a", "image": "i"}, map[string]any{"name": "b", "image": "i"}}
	})), 201, "")
	// a class without overhead or scheduling
	m = expect(t, do(t, h, http.MethodPost, podsPath, withRuntime("plain", func(s map[string]any) { s["runtimeClassName"] = "plain" })), 201, "")
	if dig(m, "spec", "overhead") != nil {
		t.Fatalf("plain %v", dig(m, "spec"))
	}
}

func TestDefaultTolerations(t *testing.T) {
	s, h := testServer(t)
	m := expect(t, do(t, h, http.MethodPost, podsPath, withRuntime("p", nil)), 201, "")
	tols := dig(m, "spec", "tolerations").([]any)
	if len(tols) != 2 || tols[0].(map[string]any)["key"] != "node.kubernetes.io/not-ready" ||
		tols[1].(map[string]any)["tolerationSeconds"] != float64(300) || tols[1].(map[string]any)["effect"] != "NoExecute" {
		t.Fatalf("tolerations %v", tols)
	}
	s.SetTolerationSeconds(30)
	m = expect(t, do(t, h, http.MethodPost, podsPath, withRuntime("own", func(spec map[string]any) {
		spec["tolerations"] = []any{map[string]any{"operator": "Exists"}}
	})), 201, "")
	if tols := dig(m, "spec", "tolerations").([]any); len(tols) != 1 {
		t.Fatalf("own tolerations %v", tols)
	}
	m = expect(t, do(t, h, http.MethodPost, podsPath, withRuntime("short", nil)), 201, "")
	if tols := dig(m, "spec", "tolerations").([]any); tols[0].(map[string]any)["tolerationSeconds"] != float64(30) {
		t.Fatalf("short %v", tols)
	}
}
