package apiserver

import (
	"net/http"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer/protobuf"
)

const cms = "/api/v1/namespaces/default/configmaps"

func cm(name string, data map[string]string) map[string]any {
	return map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": name}, "data": data}
}

func TestCreateGet(t *testing.T) {
	_, h := testServer(t)
	m := expect(t, do(t, h, http.MethodPost, cms, cm("app", map[string]string{"a": "1"})), 201, "")
	if dig(m, "metadata", "namespace") != "default" || dig(m, "metadata", "uid") == "" || dig(m, "metadata", "resourceVersion") != "7" ||
		dig(m, "metadata", "creationTimestamp") != "2026-12-29T12:00:00Z" || m["kind"] != "ConfigMap" {
		t.Fatalf("created %v", m)
	}
	got := expect(t, do(t, h, http.MethodGet, cms+"/app", nil), 200, "")
	if dig(got, "data", "a") != "1" || dig(got, "metadata", "resourceVersion") != "7" {
		t.Fatalf("get %v", got)
	}
	// generateName
	g := expect(t, do(t, h, http.MethodPost, cms, map[string]any{"metadata": map[string]any{"generateName": "gen-"}}), 201, "")
	if name := dig(g, "metadata", "name").(string); !strings.HasPrefix(name, "gen-") || len(name) != 9 {
		t.Fatalf("generated name %q", name)
	}
	cases := []struct {
		name   string
		method string
		path   string
		body   any
		hdr    []string
		code   int
		reason metav1.StatusReason
	}{
		{"exists", http.MethodPost, cms, cm("app", nil), nil, 409, metav1.StatusReasonAlreadyExists},
		{"bad name", http.MethodPost, cms, cm("Bad_Name", nil), nil, 422, metav1.StatusReasonInvalid},
		{"no name", http.MethodPost, cms, cm("", nil), nil, 422, metav1.StatusReasonInvalid},
		{"bad key", http.MethodPost, cms, cm("k", map[string]string{"a b": "1"}), nil, 422, metav1.StatusReasonInvalid},
		{"other namespace", http.MethodPost, cms, map[string]any{"metadata": map[string]any{"name": "x", "namespace": "kube-system"}}, nil, 400, metav1.StatusReasonBadRequest},
		{"no namespace", http.MethodPost, "/api/v1/namespaces/missing/configmaps", cm("x", nil), nil, 404, metav1.StatusReasonNotFound},
		{"wrong kind", http.MethodPost, cms, map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "x"}}, nil, 400, metav1.StatusReasonBadRequest},
		{"not json", http.MethodPost, cms, "{", nil, 400, metav1.StatusReasonBadRequest},
		{"bad types", http.MethodPost, cms, `{"metadata":{"name":"x"},"data":{"a":1}}`, nil, 400, metav1.StatusReasonBadRequest},
		{"strict", http.MethodPost, cms + "?fieldValidation=Strict", `{"metadata":{"name":"x"},"bogus":1}`, nil, 400, metav1.StatusReasonBadRequest},
		{"bad fieldValidation", http.MethodPost, cms + "?fieldValidation=Loud", cm("x", nil), nil, 400, metav1.StatusReasonBadRequest},
		{"bad dryRun", http.MethodPost, cms + "?dryRun=Some", cm("x", nil), nil, 400, metav1.StatusReasonBadRequest},
		{"bad media", http.MethodPost, cms, "x", []string{"Content-Type", "text/plain"}, 415, ""},
		{"bad media syntax", http.MethodPost, cms, "x", []string{"Content-Type", "a/b; ="}, 415, ""},
		{"bad yaml", http.MethodPost, cms, "a: [", []string{"Content-Type", "application/yaml"}, 400, metav1.StatusReasonBadRequest},
		{"bad protobuf", http.MethodPost, cms, "nope", []string{"Content-Type", "application/vnd.kubernetes.protobuf"}, 400, metav1.StatusReasonBadRequest},
		{"too big", http.MethodPost, cms, strings.Repeat(" ", maxBody+1), nil, 413, metav1.StatusReasonRequestEntityTooLarge},
		{"get missing", http.MethodGet, cms + "/nope", nil, nil, 404, metav1.StatusReasonNotFound},
		{"post all namespaces", http.MethodPost, "/api/v1/configmaps", cm("x", nil), nil, 405, metav1.StatusReasonMethodNotAllowed},
		{"unknown resource", http.MethodGet, "/api/v1/replicationcontrollers", nil, nil, 404, metav1.StatusReasonNotFound},
		{"namespaced without namespace", http.MethodGet, "/api/v1/configmaps/app", nil, nil, 404, metav1.StatusReasonNotFound},
		{"cluster resource in namespace", http.MethodGet, "/api/v1/namespaces/default/namespaces", nil, nil, 404, metav1.StatusReasonNotFound},
		{"deep path", http.MethodGet, cms + "/app/status", nil, nil, 404, metav1.StatusReasonNotFound},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			expect(t, do(t, h, c.method, c.path, c.body, c.hdr...), c.code, c.reason)
		})
	}
	// Warn (the default) keeps the object and warns about unknown fields
	rec := do(t, h, http.MethodPost, cms, `{"metadata":{"name":"warned"},"bogus":1}`)
	expect(t, rec, 201, "")
	if w := rec.Header().Get("Warning"); !strings.Contains(w, `unknown field \"bogus\"`) {
		t.Fatalf("warning %q", w)
	}
	expect(t, do(t, h, http.MethodPost, cms+"?fieldValidation=Ignore", `{"metadata":{"name":"ignored"},"bogus":1}`), 201, "")
	// a dry run stores nothing
	expect(t, do(t, h, http.MethodPost, cms+"?dryRun=All", cm("dry", nil)), 201, "")
	expect(t, do(t, h, http.MethodGet, cms+"/dry", nil), 404, metav1.StatusReasonNotFound)
}

func TestCreateBodies(t *testing.T) {
	_, h := testServer(t)
	expect(t, do(t, h, http.MethodPost, cms, "metadata:\n  name: from-yaml\ndata:\n  a: \"1\"\n", "Content-Type", "application/yaml"), 201, "")
	var buf strings.Builder
	obj := &corev1.ConfigMap{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{Name: "from-protobuf"}, Data: map[string]string{"p": "b"}}
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := protobuf.NewSerializer(scheme, scheme).Encode(obj, &buf); err != nil {
		t.Fatal(err)
	}
	m := expect(t, do(t, h, http.MethodPost, cms, buf.String(), "Content-Type", "application/vnd.kubernetes.protobuf"), 201, "")
	if dig(m, "data", "p") != "b" {
		t.Fatalf("protobuf create %v", m)
	}
}

func TestUpdate(t *testing.T) {
	_, h := testServer(t)
	created := expect(t, do(t, h, http.MethodPost, cms, cm("app", map[string]string{"a": "1"})), 201, "")
	uid := dig(created, "metadata", "uid")
	body := cm("app", map[string]string{"a": "2"})
	body["metadata"].(map[string]any)["resourceVersion"] = "7"
	body["metadata"].(map[string]any)["uid"] = "forged"
	m := expect(t, do(t, h, http.MethodPut, cms+"/app", body), 200, "")
	if dig(m, "data", "a") != "2" || dig(m, "metadata", "resourceVersion") != "8" || dig(m, "metadata", "uid") != uid {
		t.Fatalf("update %v", m)
	}
	// stale, then unconditional
	expect(t, do(t, h, http.MethodPut, cms+"/app", body), 409, metav1.StatusReasonConflict)
	delete(body["metadata"].(map[string]any), "resourceVersion")
	m = expect(t, do(t, h, http.MethodPut, cms+"/app", body), 200, "")
	if dig(m, "metadata", "resourceVersion") != "8" {
		t.Fatalf("an update that changes nothing wrote a revision: %v", m)
	}
	body["data"] = map[string]string{"a": "3"}
	expect(t, do(t, h, http.MethodPut, cms+"/app?dryRun=All", body), 200, "")
	if m := expect(t, do(t, h, http.MethodGet, cms+"/app", nil), 200, ""); dig(m, "data", "a") != "2" {
		t.Fatalf("dry run updated: %v", m)
	}
	bad := cm("app", nil)
	bad["metadata"].(map[string]any)["resourceVersion"] = "x"
	for name, c := range map[string]struct {
		path   string
		body   any
		code   int
		reason metav1.StatusReason
	}{
		"bad rv":     {cms + "/app", bad, 400, metav1.StatusReasonBadRequest},
		"other name": {cms + "/app", cm("other", nil), 400, metav1.StatusReasonBadRequest},
		"missing":    {cms + "/nope", cm("nope", nil), 404, metav1.StatusReasonNotFound},
		"bad body":   {cms + "/app", "{", 400, metav1.StatusReasonBadRequest},
		"bad option": {cms + "/app?dryRun=x", cm("app", nil), 400, metav1.StatusReasonBadRequest},
		"invalid":    {cms + "/app", cm("app", map[string]string{"a b": "1"}), 422, metav1.StatusReasonInvalid},
	} {
		t.Run(name, func(t *testing.T) { expect(t, do(t, h, http.MethodPut, c.path, c.body), c.code, c.reason) })
	}
	// an immutable ConfigMap keeps its data
	imm := cm("frozen", map[string]string{"a": "1"})
	imm["immutable"] = true
	expect(t, do(t, h, http.MethodPost, cms, imm), 201, "")
	imm["data"] = map[string]string{"a": "2"}
	expect(t, do(t, h, http.MethodPut, cms+"/frozen", imm), 422, metav1.StatusReasonInvalid)
	imm["immutable"] = false
	imm["data"] = map[string]string{"a": "1"}
	expect(t, do(t, h, http.MethodPut, cms+"/frozen", imm), 422, metav1.StatusReasonInvalid)
	// too big
	big := cm("big", map[string]string{"a": strings.Repeat("x", maxConfigMapSize)})
	expect(t, do(t, h, http.MethodPost, cms, big), 422, metav1.StatusReasonInvalid)
	both := cm("both", map[string]string{"a": "1"})
	both["binaryData"] = map[string]string{"a": "MQ==", "b c": "MQ=="}
	expect(t, do(t, h, http.MethodPost, cms, both), 422, metav1.StatusReasonInvalid)
}

func TestPatch(t *testing.T) {
	_, h := testServer(t)
	expect(t, do(t, h, http.MethodPost, cms, cm("app", map[string]string{"a": "1", "b": "2"})), 201, "")
	for _, c := range []struct {
		ct, patch string
		want      map[string]any
	}{
		{"application/strategic-merge-patch+json", `{"data":{"c":"3"}}`, map[string]any{"a": "1", "b": "2", "c": "3"}},
		{"application/merge-patch+json", `{"data":{"a":null}}`, map[string]any{"b": "2", "c": "3"}},
		{"application/json-patch+json", `[{"op":"replace","path":"/data/b","value":"9"}]`, map[string]any{"b": "9", "c": "3"}},
	} {
		m := expect(t, do(t, h, http.MethodPatch, cms+"/app", c.patch, "Content-Type", c.ct), 200, "")
		if got := m["data"].(map[string]any); len(got) != len(c.want) || got["b"] != c.want["b"] || got["c"] != c.want["c"] {
			t.Fatalf("%s: %v", c.ct, got)
		}
	}
	for name, c := range map[string]struct {
		ct, patch string
		path      string
		code      int
		reason    metav1.StatusReason
	}{
		"stale rv":      {"application/merge-patch+json", `{"metadata":{"resourceVersion":"7"}}`, cms + "/app", 409, metav1.StatusReasonConflict},
		"bad json":      {"application/merge-patch+json", `{`, cms + "/app", 400, metav1.StatusReasonBadRequest},
		"bad json op":   {"application/json-patch+json", `[{"op":"remove","path":"/nope"}]`, cms + "/app", 400, metav1.StatusReasonBadRequest},
		"bad result":    {"application/merge-patch+json", `{"data":{"a":1}}`, cms + "/app", 400, metav1.StatusReasonBadRequest},
		"invalid":       {"application/merge-patch+json", `{"data":{"a b":"1"}}`, cms + "/app", 422, metav1.StatusReasonInvalid},
		"rename":        {"application/merge-patch+json", `{"metadata":{"name":"other"}}`, cms + "/app", 400, metav1.StatusReasonBadRequest},
		"apply, no mgr": {"application/apply-patch+yaml", `{}`, cms + "/app", 422, metav1.StatusReasonInvalid},
		"other type":    {"text/plain", `{}`, cms + "/app", 415, ""},
		"no type":       {"", `{}`, cms + "/app", 415, ""},
		"missing":       {"application/merge-patch+json", `{}`, cms + "/nope", 404, metav1.StatusReasonNotFound},
		"bad option":    {"application/merge-patch+json", `{}`, cms + "/app?fieldValidation=x", 400, metav1.StatusReasonBadRequest},
		"strict":        {"application/merge-patch+json", `{"bogus":1}`, cms + "/app?fieldValidation=Strict", 400, metav1.StatusReasonBadRequest},
		"too big patch": {"application/merge-patch+json", strings.Repeat(" ", maxBody+1), cms + "/app", 413, metav1.StatusReasonRequestEntityTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			expect(t, do(t, h, http.MethodPatch, c.path, c.patch, "Content-Type", c.ct), c.code, c.reason)
		})
	}
}

func TestDelete(t *testing.T) {
	_, h := testServer(t)
	created := expect(t, do(t, h, http.MethodPost, cms, cm("app", nil)), 201, "")
	uid := dig(created, "metadata", "uid").(string)
	expect(t, do(t, h, http.MethodDelete, cms+"/app", map[string]any{"preconditions": map[string]any{"uid": "other"}}), 409, metav1.StatusReasonConflict)
	expect(t, do(t, h, http.MethodDelete, cms+"/app", map[string]any{"preconditions": map[string]any{"resourceVersion": "1"}}), 409, metav1.StatusReasonConflict)
	expect(t, do(t, h, http.MethodDelete, cms+"/app", "{"), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodDelete, cms+"/app?dryRun=x", nil), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodDelete, cms+"/app?dryRun=All", nil), 200, "")
	m := expect(t, do(t, h, http.MethodDelete, cms+"/app", map[string]any{"preconditions": map[string]any{"uid": uid, "resourceVersion": "7"}}), 200, "")
	if m["status"] != "Success" || dig(m, "details", "uid") != uid {
		t.Fatalf("delete %v", m)
	}
	expect(t, do(t, h, http.MethodDelete, cms+"/app", nil), 404, metav1.StatusReasonNotFound)
	expect(t, do(t, h, http.MethodPost, cms+"/app", nil), 405, metav1.StatusReasonMethodNotAllowed)
}

func TestNamespaces(t *testing.T) {
	_, h := testServer(t)
	const nss = "/api/v1/namespaces"
	m := expect(t, do(t, h, http.MethodPost, nss, map[string]any{"metadata": map[string]any{"name": "team", "namespace": "ignored"}}), 201, "")
	if dig(m, "status", "phase") != "Active" || dig(m, "metadata", "labels", corev1.LabelMetadataName) != "team" || dig(m, "metadata", "namespace") != nil {
		t.Fatalf("namespace %v", m)
	}
	expect(t, do(t, h, http.MethodPost, nss, map[string]any{"metadata": map[string]any{"name": "Bad.Name"}}), 422, metav1.StatusReasonInvalid)
	// status and spec are the server's
	m = expect(t, do(t, h, http.MethodPatch, nss+"/team", `{"status":{"phase":"Terminating"},"metadata":{"labels":{"x":"y"}}}`, "Content-Type", "application/merge-patch+json"), 200, "")
	if dig(m, "status", "phase") != "Active" || dig(m, "metadata", "labels", "x") != "y" {
		t.Fatalf("patched namespace %v", m)
	}
	const teamCMs = nss + "/team/configmaps"
	for _, n := range []string{"a", "b"} {
		expect(t, do(t, h, http.MethodPost, teamCMs, cm(n, nil)), 201, "")
	}
	expect(t, do(t, h, http.MethodPost, cms, cm("keep", nil)), 201, "")
	for _, protected := range []string{"default", "kube-system", "kube-public"} {
		expect(t, do(t, h, http.MethodDelete, nss+"/"+protected, nil), 403, metav1.StatusReasonForbidden)
	}
	expect(t, do(t, h, http.MethodDelete, nss+"/team", map[string]any{"preconditions": map[string]any{"uid": "x"}}), 409, metav1.StatusReasonConflict)
	expect(t, do(t, h, http.MethodDelete, nss+"/team?dryRun=All", nil), 200, "")
	m = expect(t, do(t, h, http.MethodDelete, nss+"/team", nil), 200, "")
	if dig(m, "status", "phase") != "Terminating" || dig(m, "metadata", "deletionTimestamp") == nil {
		t.Fatalf("deleted namespace %v", m)
	}
	expect(t, do(t, h, http.MethodGet, nss+"/team", nil), 404, metav1.StatusReasonNotFound)
	expect(t, do(t, h, http.MethodGet, teamCMs+"/a", nil), 404, metav1.StatusReasonNotFound)
	expect(t, do(t, h, http.MethodGet, cms+"/keep", nil), 200, "")
	expect(t, do(t, h, http.MethodDelete, nss+"/team", nil), 404, metav1.StatusReasonNotFound)
	// kube-node-lease can go, and comes back on Init
	expect(t, do(t, h, http.MethodDelete, nss+"/kube-node-lease", nil), 200, "")
}

func TestTerminatingNamespace(t *testing.T) {
	s, h := testServer(t)
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces", map[string]any{"metadata": map[string]any{"name": "going"}}), 201, "")
	// mark it terminating, as a deletion in progress does
	res := s.namespaces
	kv, err := s.st.Get(res.key("", "going"))
	if err != nil {
		t.Fatal(err)
	}
	obj, _ := res.decodeStored(kv)
	ns := obj.(*corev1.Namespace)
	now := metav1.Now()
	ns.DeletionTimestamp = &now
	data, _ := encodeStored(ns)
	if _, err := s.st.Update(kv.Key, data, 0); err != nil {
		t.Fatal(err)
	}
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/going/configmaps", cm("late", nil)), 403, metav1.StatusReasonForbidden)
	// deleting it again finishes the job
	expect(t, do(t, h, http.MethodDelete, "/api/v1/namespaces/going", nil), 200, "")
}
