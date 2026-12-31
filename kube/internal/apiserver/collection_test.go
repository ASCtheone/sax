package apiserver

import (
	"net/http"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestDeleteCollection(t *testing.T) {
	_, h := testServer(t)
	const cms = "/api/v1/namespaces/default/configmaps"
	for _, c := range []struct{ name, tier string }{{"a", "web"}, {"b", "web"}, {"c", "db"}} {
		expect(t, do(t, h, http.MethodPost, cms, map[string]any{"metadata": map[string]any{"name": c.name, "labels": map[string]any{"tier": c.tier}}}), 201, "")
	}
	m := expect(t, do(t, h, http.MethodDelete, cms+"?labelSelector=tier%3Dweb", nil), 200, "")
	if m["kind"] != "ConfigMapList" || len(names(m)) != 2 {
		t.Fatalf("deleted %v", m)
	}
	if got := names(expect(t, do(t, h, http.MethodGet, cms, nil), 200, "")); !slices.Equal(got, []string{"c", "kube-root-ca.crt"}) && !slices.Equal(got, []string{"c"}) {
		t.Fatalf("left %v", got)
	}
	// a dry run deletes nothing; a bad selector is refused
	expect(t, do(t, h, http.MethodDelete, cms+"?dryRun=All", nil), 200, "")
	if got := names(expect(t, do(t, h, http.MethodGet, cms+"?labelSelector=tier", nil), 200, "")); len(got) != 1 {
		t.Fatalf("after a dry run %v", got)
	}
	expect(t, do(t, h, http.MethodDelete, cms+"?fieldSelector=nope%3Dx", nil), 400, metav1.StatusReasonBadRequest)
	// namespaces go one at a time
	expect(t, do(t, h, http.MethodDelete, "/api/v1/namespaces", nil), 405, metav1.StatusReasonMethodNotAllowed)
	rl := expect(t, do(t, h, http.MethodGet, "/api/v1", nil), 200, "")
	for _, r := range rl["resources"].([]any) {
		res := r.(map[string]any)
		has := slices.Contains(res["verbs"].([]any), any("deletecollection"))
		switch res["name"] {
		case "configmaps":
			if !has {
				t.Fatalf("configmaps verbs %v", res["verbs"])
			}
		case "namespaces":
			if has {
				t.Fatalf("namespaces verbs %v", res["verbs"])
			}
		}
	}
}
