package apiserver

import (
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const stsPath = "/apis/apps/v1/namespaces/default/statefulsets"

func statefulSet(name string, edit func(spec map[string]any)) map[string]any {
	m := deployment(name, "StatefulSet", map[string]string{"app": name}, "busybox")
	m["apiVersion"] = "apps/v1"
	m["spec"].(map[string]any)["serviceName"] = name
	if edit != nil {
		edit(m["spec"].(map[string]any))
	}
	return m
}

func TestStatefulSets(t *testing.T) {
	_, h := testServer(t)
	m := expect(t, do(t, h, http.MethodPost, stsPath, statefulSet("db", nil)), 201, "")
	if dig(m, "spec", "replicas") != 1.0 || dig(m, "spec", "podManagementPolicy") != "OrderedReady" ||
		dig(m, "spec", "updateStrategy", "rollingUpdate", "partition") != 0.0 || dig(m, "spec", "revisionHistoryLimit") != 10.0 ||
		dig(m, "spec", "persistentVolumeClaimRetentionPolicy", "whenDeleted") != "Retain" {
		t.Fatalf("defaults %v", dig(m, "spec"))
	}
	// the template, replicas and strategy change; the service name doesn't
	expect(t, do(t, h, http.MethodPatch, stsPath+"/db", `{"spec":{"replicas":3,"template":{"spec":{"containers":[{"name":"c","image":"busybox:2"}]}},"updateStrategy":{"rollingUpdate":{"partition":2}}}}`,
		"Content-Type", "application/strategic-merge-patch+json"), 200, "")
	expect(t, do(t, h, http.MethodPatch, stsPath+"/db", `{"spec":{"serviceName":"other"}}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, h, http.MethodPatch, stsPath+"/db", `{"spec":{"podManagementPolicy":"Parallel"}}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	// scale through /scale
	m = expect(t, do(t, h, http.MethodPatch, stsPath+"/db/scale", `{"spec":{"replicas":5}}`, "Content-Type", mergePatch), 200, "")
	if dig(m, "spec", "replicas") != 5.0 {
		t.Fatalf("scale %v", m)
	}
	for name, edit := range map[string]func(map[string]any){
		"policy":   func(s map[string]any) { s["podManagementPolicy"] = "Sometimes" },
		"strategy": func(s map[string]any) { s["updateStrategy"] = map[string]any{"type": "Sometimes"} },
		"ondelete": func(s map[string]any) {
			s["updateStrategy"] = map[string]any{"type": "OnDelete", "rollingUpdate": map[string]any{}}
		},
		"partition": func(s map[string]any) {
			s["updateStrategy"] = map[string]any{"rollingUpdate": map[string]any{"partition": -1}}
		},
		"maxunavail": func(s map[string]any) {
			s["updateStrategy"] = map[string]any{"rollingUpdate": map[string]any{"maxUnavailable": 1}}
		},
		"service":  func(s map[string]any) { s["serviceName"] = "Not_A_Label" },
		"ordinals": func(s map[string]any) { s["ordinals"] = map[string]any{"start": -1} },
		"minready": func(s map[string]any) { s["minReadySeconds"] = -1 },
		"claims": func(s map[string]any) {
			s["volumeClaimTemplates"] = []any{map[string]any{"metadata": map[string]any{"name": "data"}}}
		},
		"retention": func(s map[string]any) {
			s["persistentVolumeClaimRetentionPolicy"] = map[string]any{"whenDeleted": "Keep", "whenScaled": "Retain"}
		},
		"restart": func(s map[string]any) {
			s["template"].(map[string]any)["spec"].(map[string]any)["restartPolicy"] = "Never"
		},
	} {
		if rec := do(t, h, http.MethodPost, stsPath, statefulSet("bad", edit)); rec.Code != 422 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	expect(t, do(t, h, http.MethodPost, stsPath, statefulSet("Upper", nil)), 422, metav1.StatusReasonInvalid)
	rec := do(t, h, http.MethodGet, stsPath, nil, "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
	if !strings.Contains(rec.Body.String(), `"0/5"`) {
		t.Fatalf("table %s", rec.Body.String())
	}
}
