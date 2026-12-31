package apiserver

import (
	"net/http"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestGracefulPodDelete(t *testing.T) {
	_, h := testServer(t)
	// on no node: gone at once
	expect(t, do(t, h, http.MethodPost, podsPath, pod("free")), 201, "")
	if m := expect(t, do(t, h, http.MethodDelete, podsPath+"/free", nil), 200, ""); m["kind"] != "Status" {
		t.Fatalf("unbound delete %v", m)
	}
	expect(t, do(t, h, http.MethodGet, podsPath+"/free", nil), 404, metav1.StatusReasonNotFound)
	// on a node: terminating, for its grace period, until the node deletes it
	p := pod("bound")
	p["spec"].(map[string]any)["terminationGracePeriodSeconds"] = 20
	expect(t, do(t, h, http.MethodPost, podsPath, p), 201, "")
	expect(t, do(t, h, http.MethodPost, podsPath+"/bound/binding", `{"target":{"name":"n1"}}`), 201, "")
	expect(t, do(t, h, http.MethodDelete, podsPath+"/bound?dryRun=All", nil), 200, "")
	if m := expect(t, do(t, h, http.MethodGet, podsPath+"/bound", nil), 200, ""); dig(m, "metadata", "deletionTimestamp") != nil {
		t.Fatalf("a dry run marked it: %v", m)
	}
	m := expect(t, do(t, h, http.MethodDelete, podsPath+"/bound", nil), 200, "")
	if m["kind"] != "Pod" || dig(m, "metadata", "deletionGracePeriodSeconds") != 20.0 || dig(m, "metadata", "deletionTimestamp") != "2026-12-29T12:00:20Z" ||
		dig(m, "metadata", "generation") != 2.0 {
		t.Fatalf("terminating %v", m)
	}
	tbl := expect(t, do(t, h, http.MethodGet, podsPath+"/bound", nil, "Accept", tableAccept), 200, "")
	if cells := tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any); cells[2] != "Terminating" {
		t.Fatalf("status %v", cells)
	}
	// asking again, later: no change; sooner: shortened
	m = expect(t, do(t, h, http.MethodDelete, podsPath+"/bound", `{"gracePeriodSeconds":30}`), 200, "")
	if dig(m, "metadata", "deletionGracePeriodSeconds") != 20.0 {
		t.Fatalf("lengthened %v", m)
	}
	m = expect(t, do(t, h, http.MethodDelete, podsPath+"/bound?gracePeriodSeconds=5", nil), 200, "")
	if dig(m, "metadata", "deletionGracePeriodSeconds") != 5.0 {
		t.Fatalf("not shortened %v", m)
	}
	// the node's status writes keep the deletion
	m = expect(t, do(t, h, http.MethodPatch, podsPath+"/bound/status", `{"status":{"phase":"Running"}}`, "Content-Type", mergePatch), 200, "")
	if dig(m, "metadata", "deletionGracePeriodSeconds") != 5.0 || dig(m, "metadata", "deletionTimestamp") == nil {
		t.Fatalf("status write dropped the deletion %v", m)
	}
	expect(t, do(t, h, http.MethodDelete, podsPath+"/bound?gracePeriodSeconds=x", nil), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodDelete, podsPath+"/bound", `{"preconditions":{"uid":"other"}}`), 409, metav1.StatusReasonConflict)
	expect(t, do(t, h, http.MethodDelete, podsPath+"/bound", `{"gracePeriodSeconds":0}`), 200, "")
	expect(t, do(t, h, http.MethodGet, podsPath+"/bound", nil), 404, metav1.StatusReasonNotFound)
	expect(t, do(t, h, http.MethodDelete, podsPath+"/bound", nil), 404, metav1.StatusReasonNotFound)
	// finished: at once
	expect(t, do(t, h, http.MethodPost, podsPath, pod("done")), 201, "")
	expect(t, do(t, h, http.MethodPost, podsPath+"/done/binding", `{"target":{"name":"n1"}}`), 201, "")
	expect(t, do(t, h, http.MethodPatch, podsPath+"/done/status", `{"status":{"phase":"Succeeded"}}`, "Content-Type", mergePatch), 200, "")
	expect(t, do(t, h, http.MethodDelete, podsPath+"/done", nil), 200, "")
	expect(t, do(t, h, http.MethodGet, podsPath+"/done", nil), 404, metav1.StatusReasonNotFound)
	// the default grace period
	expect(t, do(t, h, http.MethodPost, podsPath, pod("dflt")), 201, "")
	expect(t, do(t, h, http.MethodPost, podsPath+"/dflt/binding", `{"target":{"name":"n1"}}`), 201, "")
	if m := expect(t, do(t, h, http.MethodDelete, podsPath+"/dflt", `{"gracePeriodSeconds":-3}`), 200, ""); m["kind"] != "Status" {
		t.Fatalf("a negative grace period is now: %v", m)
	}
}

func TestSecrets(t *testing.T) {
	_, h := testServer(t)
	const secretsPath = "/api/v1/namespaces/default/secrets"
	m := expect(t, do(t, h, http.MethodPost, secretsPath, `{"metadata":{"name":"s"},"data":{"a":"eA=="},"stringData":{"b":"y"}}`), 201, "")
	if m["type"] != "Opaque" || dig(m, "data", "a") != "eA==" || dig(m, "data", "b") != "eQ==" || m["stringData"] != nil {
		t.Fatalf("secret %v", m)
	}
	tbl := expect(t, do(t, h, http.MethodGet, secretsPath, nil, "Accept", tableAccept), 200, "")
	if cells := strs(tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any)); cells[1] != "Opaque" || cells[2] != "2" {
		t.Fatalf("row %v", cells)
	}
	expect(t, do(t, h, http.MethodPatch, secretsPath+"/s", `{"type":"kubernetes.io/tls"}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, h, http.MethodPost, secretsPath, `{"metadata":{"name":"bad"},"data":{"a b":"eA=="}}`), 422, metav1.StatusReasonInvalid)
	big := `{"metadata":{"name":"big"},"stringData":{"a":"` + string(make([]byte, 0)) + stringsRepeat("x", maxConfigMapSize+1) + `"}}`
	expect(t, do(t, h, http.MethodPost, secretsPath, big), 422, metav1.StatusReasonInvalid)
	if l := expect(t, do(t, h, http.MethodGet, secretsPath+"?fieldSelector=type%3DOpaque", nil), 200, ""); len(names(l)) != 1 {
		t.Fatalf("by type %v", names(l))
	}
}

func stringsRepeat(s string, n int) string {
	b := make([]byte, 0, n)
	for len(b) < n {
		b = append(b, s...)
	}
	return string(b)
}
