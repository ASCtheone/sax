package apiserver

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const pdbPath = "/apis/policy/v1/namespaces/default/poddisruptionbudgets"

func pdb(name string, spec map[string]any) map[string]any {
	return map[string]any{"apiVersion": "policy/v1", "kind": "PodDisruptionBudget", "metadata": map[string]any{"name": name}, "spec": spec}
}

// runningPod is a pod on node n1, Running, ready or not.
func runningPod(t *testing.T, h http.Handler, name, app string, ready bool) {
	t.Helper()
	p := pod(name)
	p["metadata"].(map[string]any)["labels"] = map[string]string{"app": app}
	p["spec"].(map[string]any)["nodeName"] = "n1"
	expect(t, do(t, h, http.MethodPost, podsPath, p), 201, "")
	expect(t, do(t, h, http.MethodPatch, podsPath+"/"+name+"/status",
		fmt.Sprintf(`{"status":{"phase":"Running","conditions":[{"type":"Ready","status":"%s"}]}}`, map[bool]string{true: "True", false: "False"}[ready]),
		"Content-Type", mergePatch), 200, "")
}

func budget(t *testing.T, h http.Handler, name string, allowed, current, desired int) {
	t.Helper()
	expect(t, do(t, h, http.MethodPatch, pdbPath+"/"+name+"/status",
		fmt.Sprintf(`{"status":{"observedGeneration":1,"disruptionsAllowed":%d,"currentHealthy":%d,"desiredHealthy":%d,"expectedPods":%d}}`, allowed, current, desired, current),
		"Content-Type", mergePatch), 200, "")
}

func evict(t *testing.T, h http.Handler, name string) *http.Response {
	t.Helper()
	rec := do(t, h, http.MethodPost, podsPath+"/"+name+"/eviction",
		map[string]any{"apiVersion": "policy/v1", "kind": "Eviction", "metadata": map[string]any{"name": name, "namespace": "default"}})
	return rec.Result()
}

func TestPodDisruptionBudgets(t *testing.T) {
	_, h := testServer(t)
	expect(t, do(t, h, http.MethodPost, pdbPath, pdb("web", map[string]any{"minAvailable": 1, "selector": map[string]any{"matchLabels": map[string]string{"app": "web"}}})), 201, "")
	for name, spec := range map[string]map[string]any{
		"both":     {"minAvailable": 1, "maxUnavailable": 1},
		"negative": {"minAvailable": -1},
		"percent":  {"maxUnavailable": "150%"},
		"garbage":  {"maxUnavailable": "lots"},
		"policy":   {"minAvailable": 1, "unhealthyPodEvictionPolicy": "Never"},
		"selector": {"minAvailable": 1, "selector": map[string]any{"matchExpressions": []any{map[string]any{"key": "a", "operator": "Within"}}}},
	} {
		if rec := do(t, h, http.MethodPost, pdbPath, pdb("bad", spec)); rec.Code != 422 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	rec := do(t, h, http.MethodGet, pdbPath, nil, "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
	if !strings.Contains(rec.Body.String(), `"Allowed Disruptions"`) || !strings.Contains(rec.Body.String(), `"N/A"`) {
		t.Fatalf("table %s", rec.Body.String())
	}
}

func TestEviction(t *testing.T) {
	_, h := testServer(t)
	expect(t, do(t, h, http.MethodPost, pdbPath, pdb("web", map[string]any{"minAvailable": 1, "selector": map[string]any{"matchLabels": map[string]string{"app": "web"}}})), 201, "")
	runningPod(t, h, "web-1", "web", true)
	runningPod(t, h, "web-2", "web", true)
	// the budget isn't processed yet
	if res := evict(t, h, "web-1"); res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("unprocessed budget: %d", res.StatusCode)
	}
	budget(t, h, "web", 0, 2, 2)
	rec := do(t, h, http.MethodPost, podsPath+"/web-1/eviction", map[string]any{"metadata": map[string]any{"name": "web-1"}})
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "needs 2 healthy pods and has 2 currently") {
		t.Fatalf("no disruptions allowed: %d %s", rec.Code, rec.Body.String())
	}
	budget(t, h, "web", 1, 2, 1)
	if res := evict(t, h, "web-1"); res.StatusCode != http.StatusCreated {
		t.Fatalf("allowed: %d", res.StatusCode)
	}
	m := expect(t, do(t, h, http.MethodGet, podsPath+"/web-1", nil), 200, "")
	if dig(m, "metadata", "deletionTimestamp") == nil {
		t.Fatal("evicted pod isn't going")
	}
	m = expect(t, do(t, h, http.MethodGet, pdbPath+"/web", nil), 200, "")
	if dig(m, "status", "disruptionsAllowed") != 0.0 || dig(m, "status", "disruptedPods", "web-1") == nil {
		t.Fatalf("budget %v", dig(m, "status"))
	}
	// the budget is spent
	if res := evict(t, h, "web-2"); res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("spent budget: %d", res.StatusCode)
	}
	// a pod that isn't ready may go while the budget is met
	runningPod(t, h, "web-3", "web", false)
	budget(t, h, "web", 0, 1, 1)
	if res := evict(t, h, "web-3"); res.StatusCode != http.StatusCreated {
		t.Fatalf("unhealthy pod: %d", res.StatusCode)
	}
	// pods without a budget go; two budgets are refused
	runningPod(t, h, "other", "other", true)
	if res := evict(t, h, "other"); res.StatusCode != http.StatusCreated {
		t.Fatalf("no budget: %d", res.StatusCode)
	}
	expect(t, do(t, h, http.MethodPost, pdbPath, pdb("all", map[string]any{"maxUnavailable": 0, "selector": map[string]any{}})), 201, "")
	if res := evict(t, h, "web-2"); res.StatusCode != http.StatusInternalServerError {
		t.Fatalf("two budgets: %d", res.StatusCode)
	}
	expect(t, do(t, h, http.MethodPost, podsPath+"/web-2/eviction", map[string]any{"metadata": map[string]any{"name": "web-9"}}), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodGet, podsPath+"/web-2/eviction", nil), 405, metav1.StatusReasonMethodNotAllowed)
	expect(t, do(t, h, http.MethodPost, podsPath+"/ghost/eviction", map[string]any{}), 404, metav1.StatusReasonNotFound)
}
