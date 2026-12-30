package apiserver

import (
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	dsPath = "/apis/apps/v1/namespaces/default/daemonsets"
	crPath = "/apis/apps/v1/namespaces/default/controllerrevisions"
)

func TestDaemonSets(t *testing.T) {
	_, h := testServer(t)
	m := expect(t, do(t, h, http.MethodPost, dsPath, deployment("agent", "DaemonSet", map[string]string{"app": "agent"}, "busybox")), 201, "")
	if dig(m, "spec", "updateStrategy", "type") != "RollingUpdate" || dig(m, "spec", "updateStrategy", "rollingUpdate", "maxUnavailable") != 1.0 ||
		dig(m, "spec", "updateStrategy", "rollingUpdate", "maxSurge") != 0.0 || dig(m, "spec", "revisionHistoryLimit") != 10.0 {
		t.Fatalf("defaults %v", dig(m, "spec"))
	}
	expect(t, do(t, h, http.MethodPatch, dsPath+"/agent", `{"spec":{"selector":{"matchLabels":{"app":"x"}}}}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	for name, strategy := range map[string]string{
		"both zero": `{"type":"RollingUpdate","rollingUpdate":{"maxUnavailable":0,"maxSurge":0}}`,
		"both set":  `{"type":"RollingUpdate","rollingUpdate":{"maxUnavailable":1,"maxSurge":1}}`,
		"too much":  `{"type":"RollingUpdate","rollingUpdate":{"maxUnavailable":"150%"}}`,
		"negative":  `{"type":"RollingUpdate","rollingUpdate":{"maxUnavailable":-1}}`,
		"on delete": `{"type":"OnDelete","rollingUpdate":{"maxUnavailable":1}}`,
		"unknown":   `{"type":"Sometimes"}`,
	} {
		if rec := do(t, h, http.MethodPatch, dsPath+"/agent", `{"spec":{"updateStrategy":`+strategy+`}}`, "Content-Type", mergePatch); rec.Code != 422 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	expect(t, do(t, h, http.MethodPatch, dsPath+"/agent", `{"spec":{"updateStrategy":{"type":"OnDelete","rollingUpdate":null},"minReadySeconds":5}}`, "Content-Type", mergePatch), 200, "")
	expect(t, do(t, h, http.MethodPatch, dsPath+"/agent", `{"spec":{"minReadySeconds":-1}}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	b := deployment("bad", "DaemonSet", map[string]string{"app": "bad"}, "busybox")
	b["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["restartPolicy"] = "Never"
	expect(t, do(t, h, http.MethodPost, dsPath, b), 422, metav1.StatusReasonInvalid)
	rec := do(t, h, http.MethodGet, dsPath, nil, "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
	if !strings.Contains(rec.Body.String(), `"Node Selector"`) || !strings.Contains(rec.Body.String(), `"\u003cnone\u003e"`) {
		t.Fatalf("table %s", rec.Body.String())
	}
}

func TestControllerRevisions(t *testing.T) {
	_, h := testServer(t)
	ds := expect(t, do(t, h, http.MethodPost, dsPath, deployment("agent", "DaemonSet", map[string]string{"app": "agent"}, "busybox")), 201, "")
	cr := map[string]any{"metadata": map[string]any{"name": "agent-1", "ownerReferences": []map[string]any{{"apiVersion": "apps/v1", "kind": "DaemonSet",
		"name": "agent", "uid": dig(ds, "metadata", "uid"), "controller": true}}}, "revision": 1, "data": map[string]any{"spec": map[string]any{"x": 1}}}
	expect(t, do(t, h, http.MethodPost, crPath, cr), 201, "")
	expect(t, do(t, h, http.MethodPatch, crPath+"/agent-1", `{"revision":2}`, "Content-Type", mergePatch), 200, "")
	expect(t, do(t, h, http.MethodPatch, crPath+"/agent-1", `{"data":{"spec":{"x":2}}}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, h, http.MethodPatch, crPath+"/agent-1", `{"revision":-1}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	rec := do(t, h, http.MethodGet, crPath, nil, "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
	if !strings.Contains(rec.Body.String(), `"daemonset.apps/agent"`) {
		t.Fatalf("table %s", rec.Body.String())
	}
}
