package apiserver

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	hpaV2Path = "/apis/autoscaling/v2/namespaces/default/horizontalpodautoscalers"
	hpaV1Path = "/apis/autoscaling/v1/namespaces/default/horizontalpodautoscalers"
)

func hpaBody(name string, spec map[string]any) map[string]any {
	s := map[string]any{"scaleTargetRef": map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "web"}, "maxReplicas": 5}
	for k, v := range spec {
		s[k] = v
	}
	return map[string]any{"apiVersion": "autoscaling/v2", "kind": "HorizontalPodAutoscaler", "metadata": map[string]any{"name": name}, "spec": s}
}

var memoryMetric = map[string]any{"type": "Resource", "resource": map[string]any{"name": "memory", "target": map[string]any{"type": "AverageValue", "averageValue": "100Mi"}}}

func cpuMetric(percent int) map[string]any {
	return map[string]any{"type": "Resource", "resource": map[string]any{"name": "cpu", "target": map[string]any{"type": "Utilization", "averageUtilization": percent}}}
}

func TestHPADefaultsAndV1(t *testing.T) {
	_, h := testServer(t)
	v2 := expect(t, do(t, h, http.MethodPost, hpaV2Path, hpaBody("plain", nil)), 201, "")
	if dig(v2, "spec", "minReplicas") != 1.0 || fmt.Sprint(dig(v2, "spec", "metrics")) != "[map[resource:map[name:cpu target:map[averageUtilization:80 type:Utilization]] type:Resource]]" {
		t.Fatalf("defaults %v", v2["spec"])
	}
	v1 := expect(t, do(t, h, http.MethodGet, hpaV1Path+"/plain", nil), 200, "")
	if v1["apiVersion"] != "autoscaling/v1" || dig(v1, "spec", "targetCPUUtilizationPercentage") != 80.0 || dig(v1, "metadata", "annotations") != nil {
		t.Fatalf("v1 %v", v1)
	}
	// a v1 create is stored as v2, with v2's defaults
	v1Body := `{"apiVersion":"autoscaling/v1","kind":"HorizontalPodAutoscaler","metadata":{"name":"old"},
		"spec":{"scaleTargetRef":{"kind":"Deployment","name":"web"},"maxReplicas":3,"targetCPUUtilizationPercentage":50}}`
	expect(t, do(t, h, http.MethodPost, hpaV1Path, v1Body), 201, "")
	if m := expect(t, do(t, h, http.MethodGet, hpaV2Path+"/old", nil), 200, ""); fmt.Sprint(dig(m, "spec", "metrics")) != fmt.Sprint([]any{map[string]any{"resource": map[string]any{"name": "cpu", "target": map[string]any{"averageUtilization": 50, "type": "Utilization"}}, "type": "Resource"}}) {
		t.Fatalf("v1's as v2 %v", m["spec"])
	}
	// both versions list the same objects
	if l := expect(t, do(t, h, http.MethodGet, hpaV1Path, nil), 200, ""); len(l["items"].([]any)) != 2 || l["kind"] != "HorizontalPodAutoscalerList" {
		t.Fatalf("v1 list %v", l)
	}
	expect(t, do(t, h, http.MethodDelete, hpaV1Path+"/old", nil), 200, "")
	expect(t, do(t, h, http.MethodGet, hpaV2Path+"/old", nil), 404, metav1.StatusReasonNotFound)
}

// TestHPARoundTrip checks that what v1 can't say survives a v1 client's
// update, through the annotations.
func TestHPARoundTrip(t *testing.T) {
	_, h := testServer(t)
	behavior := map[string]any{"scaleDown": map[string]any{"stabilizationWindowSeconds": 60}}
	expect(t, do(t, h, http.MethodPost, hpaV2Path, hpaBody("web", map[string]any{"metrics": []any{memoryMetric, cpuMetric(50)}, "behavior": behavior})), 201, "")
	status := `{"status":{"currentReplicas":2,"desiredReplicas":3,"currentMetrics":[
		{"type":"Resource","resource":{"name":"memory","current":{"averageValue":"50Mi"}}},
		{"type":"Resource","resource":{"name":"cpu","current":{"averageUtilization":70,"averageValue":"70m"}}}],
		"conditions":[{"type":"AbleToScale","status":"True","reason":"SucceededRescale"}]}}`
	expect(t, do(t, h, http.MethodPatch, hpaV2Path+"/web/status", status, "Content-Type", "application/merge-patch+json"), 200, "")
	v1 := expect(t, do(t, h, http.MethodGet, hpaV1Path+"/web", nil), 200, "")
	ann, _ := dig(v1, "metadata", "annotations").(map[string]any)
	if dig(v1, "spec", "targetCPUUtilizationPercentage") != 50.0 || dig(v1, "status", "currentCPUUtilizationPercentage") != 70.0 ||
		!strings.Contains(fmt.Sprint(ann[hpaMetricsAnnotation]), `"memory"`) || !strings.Contains(fmt.Sprint(ann[hpaBehaviorAnnotation]), `"stabilizationWindowSeconds":60`) ||
		!strings.Contains(fmt.Sprint(ann[hpaConditionsAnnotation]), "SucceededRescale") || !strings.Contains(fmt.Sprint(ann[hpaCurrentMetricsAnnotation]), "50Mi") {
		t.Fatalf("v1 %v", v1)
	}
	// a v1 client changes maxReplicas: the rest is kept
	v1["spec"].(map[string]any)["maxReplicas"] = 9
	expect(t, do(t, h, http.MethodPut, hpaV1Path+"/web", v1), 200, "")
	v2 := expect(t, do(t, h, http.MethodGet, hpaV2Path+"/web", nil), 200, "")
	if dig(v2, "spec", "maxReplicas") != 9.0 || len(dig(v2, "spec", "metrics").([]any)) != 2 || dig(v2, "spec", "behavior", "scaleDown", "stabilizationWindowSeconds") != 60.0 ||
		dig(v2, "spec", "behavior", "scaleUp", "selectPolicy") != "Max" || dig(v2, "metadata", "annotations") != nil ||
		len(dig(v2, "status", "currentMetrics").([]any)) != 2 || len(dig(v2, "status", "conditions").([]any)) != 1 || dig(v2, "metadata", "generation") != 2.0 {
		t.Fatalf("v2 after a v1 update %v", v2)
	}
	// kubectl get hpa's table, from either version
	for _, p := range []string{hpaV2Path, hpaV1Path} {
		rec := do(t, h, http.MethodGet, p, nil, "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
		row := fmt.Sprint(dig(decode(t, rec), "rows").([]any)[0].(map[string]any)["cells"])
		if !strings.HasPrefix(row, "[web Deployment/web memory: 50Mi/100Mi, cpu: 70%/50% 1 9 2 ") {
			t.Errorf("%s: row %s", p, row)
		}
	}
	// discovery: one group, v2 preferred
	g := expect(t, do(t, h, http.MethodGet, "/apis/autoscaling", nil), 200, "")
	if fmt.Sprint(dig(g, "preferredVersion", "version")) != "v2" || len(g["versions"].([]any)) != 2 {
		t.Fatalf("group %v", g)
	}
	if l := do(t, h, http.MethodGet, "/apis", nil).Body.String(); strings.Count(l, `"name":"autoscaling"`) != 1 {
		t.Fatalf("groups %s", l)
	}
}

func TestHPATargets(t *testing.T) {
	_, h := testServer(t)
	three := []any{cpuMetric(50), memoryMetric, map[string]any{"type": "Pods", "pods": map[string]any{}}}
	expect(t, do(t, h, http.MethodPost, hpaV2Path, hpaBody("many", map[string]any{"metrics": three})), 201, "")
	rec := do(t, h, http.MethodGet, hpaV2Path, nil, "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
	if row := fmt.Sprint(dig(decode(t, rec), "rows").([]any)[0].(map[string]any)["cells"]); !strings.Contains(row, "cpu: <unknown>/50%, memory: <unknown>/100Mi + 1 more...") {
		t.Errorf("row %s", row)
	}
	if got := hpaTargets(nil, nil); got != "<none>" {
		t.Errorf("no metrics: %s", got)
	}
}

func TestHPAValidation(t *testing.T) {
	_, h := testServer(t)
	badRules := map[string]any{"scaleUp": map[string]any{"stabilizationWindowSeconds": 4000, "selectPolicy": "Some",
		"policies": []any{map[string]any{"type": "Lots", "value": 0, "periodSeconds": 0}}}, "scaleDown": map[string]any{"policies": []any{}}}
	for _, tc := range []struct {
		name string
		spec map[string]any
		want []string
	}{
		{"min zero", map[string]any{"minReplicas": 0}, []string{"spec.minReplicas"}},
		{"max under min", map[string]any{"minReplicas": 3, "maxReplicas": 2}, []string{"spec.maxReplicas"}},
		{"no max", map[string]any{"maxReplicas": 0}, []string{"spec.maxReplicas"}},
		{"no target", map[string]any{"scaleTargetRef": map[string]any{"name": "a/b"}}, []string{"spec.scaleTargetRef.kind", "spec.scaleTargetRef.name"}},
		{"no name", map[string]any{"scaleTargetRef": map[string]any{"kind": "Deployment"}}, []string{"spec.scaleTargetRef.name"}},
		{"metric types", map[string]any{"metrics": []any{map[string]any{}, map[string]any{"type": "Weird"}, map[string]any{"type": "Resource"},
			map[string]any{"type": "ContainerResource"}}}, []string{"spec.metrics[0].type", "spec.metrics[1].type", "spec.metrics[2].resource", "spec.metrics[3].containerResource"}},
		{"targets", map[string]any{"metrics": []any{
			map[string]any{"type": "Resource", "resource": map[string]any{"target": map[string]any{"type": "Utilization"}}},
			map[string]any{"type": "Resource", "resource": map[string]any{"name": "memory", "target": map[string]any{"type": "AverageValue"}}},
			map[string]any{"type": "ContainerResource", "containerResource": map[string]any{"name": "cpu", "target": map[string]any{"type": "Value", "value": "1"}}},
		}}, []string{"spec.metrics[0].resource.name", "spec.metrics[0].resource.target.averageUtilization", "spec.metrics[1].resource.target.averageValue",
			"spec.metrics[2].containerResource.target.type", "spec.metrics[2].containerResource.container"}},
		{"behavior", map[string]any{"behavior": badRules}, []string{"spec.behavior.scaleUp.stabilizationWindowSeconds", "spec.behavior.scaleUp.selectPolicy",
			"spec.behavior.scaleUp.policies[0].type", "spec.behavior.scaleUp.policies[0].value", "spec.behavior.scaleUp.policies[0].periodSeconds"}},
	} {
		m := expect(t, do(t, h, http.MethodPost, hpaV2Path, hpaBody("bad", tc.spec)), 422, metav1.StatusReasonInvalid)
		msg := fmt.Sprint(m["details"])
		for _, w := range tc.want {
			if !strings.Contains(msg, w) {
				t.Errorf("%s: no %s in %s", tc.name, w, msg)
			}
		}
	}
	// these pass
	ok := map[string]any{"metrics": []any{map[string]any{"type": "ContainerResource", "containerResource": map[string]any{"name": "cpu", "container": "app",
		"target": map[string]any{"type": "Utilization", "averageUtilization": 60}}}, map[string]any{"type": "External", "external": map[string]any{}}}}
	expect(t, do(t, h, http.MethodPost, hpaV2Path, hpaBody("ok", ok)), 201, "")
	// v1 is checked through v2
	expect(t, do(t, h, http.MethodPost, hpaV1Path, `{"metadata":{"name":"v1bad"},"spec":{"scaleTargetRef":{"kind":"Deployment","name":"web"},"maxReplicas":0}}`), 422, metav1.StatusReasonInvalid)
}

func TestHPAAnnotationsFromClients(t *testing.T) {
	// an annotation that isn't v2's JSON is dropped, not an error
	if got := fromAnnotation[[]int](map[string]string{"k": "{"}, "k"); got != nil {
		t.Errorf("bad JSON: %v", got)
	}
	ann := map[string]string{"k": "v"}
	setAnnotation(&ann, "k", nil, false)
	if len(ann) != 0 {
		t.Errorf("not removed: %v", ann)
	}
}
