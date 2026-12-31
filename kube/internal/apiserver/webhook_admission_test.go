package apiserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

var jsonPatch = admissionv1.PatchTypeJSONPatch

// addLabel answers with a JSON patch adding label key=value.
func addLabel(key, value string) func(*admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
	return func(r *admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
		var u unstructured.Unstructured
		_ = json.Unmarshal(r.Object.Raw, &u.Object)
		patch := fmt.Sprintf(`[{"op":"add","path":"/metadata/labels","value":{%q:%q}}]`, key, value)
		if u.GetLabels() != nil {
			patch = fmt.Sprintf(`[{"op":"add","path":"/metadata/labels/%s","value":%q}]`, key, value)
		}
		return &admissionv1.AdmissionResponse{Allowed: true, PatchType: &jsonPatch, Patch: []byte(patch)}
	}
}

// refuseLabelled refuses objects labelled deny=true.
func refuseLabelled(r *admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
	var u unstructured.Unstructured
	_ = json.Unmarshal(r.Object.Raw, &u.Object)
	if u.GetLabels()["deny"] == "true" {
		return &admissionv1.AdmissionResponse{Result: &metav1.Status{Message: "deny=true is not allowed", Code: 403}}
	}
	return &admissionv1.AdmissionResponse{Allowed: true}
}

func TestWebhookMutatesValidatesRefuses(t *testing.T) {
	_, h, a := webhookTestServer(t)
	mut := newFakeWebhook(t, addLabel("mutated", "yes"))
	val := newFakeWebhook(t, refuseLabelled)
	expect(t, do(t, h, http.MethodPost, mutatingPath, webhookConfig("Mutating", "label", configMapHook("label.example.com", mut.url("/mutate"), mut.ca))), 201, "")
	expect(t, do(t, h, http.MethodPost, validatingPath, webhookConfig("Validating", "deny", configMapHook("deny.example.com", val.url("/validate"), val.ca))), 201, "")
	waitHooks(t, a, 1, 1)

	got := expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps", configMap("ok", nil)), 201, "")
	if dig(got, "metadata", "labels", "mutated") != "yes" {
		t.Fatalf("not mutated: %v", dig(got, "metadata"))
	}
	m := expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps", configMap("no", map[string]any{"deny": "true"})), 403, "")
	if msg := fmt.Sprint(m["message"]); !strings.Contains(msg, `admission webhook "deny.example.com" denied the request: deny=true is not allowed`) {
		t.Fatalf("refusal: %s", msg)
	}
	// the validating webhook saw the mutated object
	reqs := val.requests()
	var seen unstructured.Unstructured
	if err := json.Unmarshal(reqs[0].Object.Raw, &seen.Object); err != nil || seen.GetLabels()["mutated"] != "yes" {
		t.Fatalf("validating webhook saw %s", reqs[0].Object.Raw)
	}
	r := reqs[0]
	if r.UID == "" || r.Kind.Kind != "ConfigMap" || r.Resource.Resource != "configmaps" || r.RequestKind == nil || r.RequestKind.Kind != "ConfigMap" ||
		r.Name != "ok" || r.Namespace != "default" || r.Operation != admissionv1.Create || r.DryRun == nil || *r.DryRun ||
		!strings.Contains(string(r.Options.Raw), `"kind":"CreateOptions"`) || r.OldObject.Raw != nil {
		t.Fatalf("request: %+v", r)
	}
	// an update sends the old object too
	expect(t, do(t, h, http.MethodPatch, "/api/v1/namespaces/default/configmaps/ok", `{"data":{"b":"2"}}`, "Content-Type", "application/merge-patch+json"), 200, "")
	last := val.requests()[len(val.requests())-1]
	if last.Operation != admissionv1.Update || last.OldObject.Raw == nil || !strings.Contains(string(last.Options.Raw), "UpdateOptions") {
		t.Fatalf("update request: %+v", last)
	}
}

func TestWebhookFailurePolicy(t *testing.T) {
	_, h, a := webhookTestServer(t)
	release := make(chan struct{})
	slow := newFakeWebhook(t, func(*admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
		select {
		case <-release:
		case <-time.After(3 * time.Second):
		}
		return &admissionv1.AdmissionResponse{Allowed: false}
	})
	t.Cleanup(func() { close(release) }) // before the server closes
	hook := configMapHook("slow.example.com", slow.url("/"), slow.ca)
	hook["timeoutSeconds"] = 1
	expect(t, do(t, h, http.MethodPost, validatingPath, webhookConfig("Validating", "slow", hook)), 201, "")
	waitHooks(t, a, 0, 1)
	m := expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps", configMap("a", nil)), 500, metav1.StatusReasonInternalError)
	if !strings.Contains(fmt.Sprint(m["message"]), `failed calling webhook "slow.example.com"`) {
		t.Fatalf("timeout: %v", m["message"])
	}
	expect(t, do(t, h, http.MethodPatch, validatingPath+"/slow", `{"webhooks":[{"name":"slow.example.com","failurePolicy":"Ignore"}]}`,
		"Content-Type", "application/strategic-merge-patch+json"), 200, "")
	eventually(t, func() bool { _, v := a.cache.hooks(); return len(v) == 1 && v[0].failOpen() })
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps", configMap("a", nil)), 201, "")
}

func TestWebhookSelectors(t *testing.T) {
	_, h, a := webhookTestServer(t)
	val := newFakeWebhook(t, func(*admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
		return &admissionv1.AdmissionResponse{Allowed: false}
	})
	hook := configMapHook("select.example.com", val.url("/"), val.ca)
	hook["namespaceSelector"] = map[string]any{"matchLabels": map[string]any{"env": "prod"}}
	hook["objectSelector"] = map[string]any{"matchExpressions": []any{map[string]any{"key": "skip", "operator": "DoesNotExist"}}}
	expect(t, do(t, h, http.MethodPost, validatingPath, webhookConfig("Validating", "select", hook)), 201, "")
	waitHooks(t, a, 0, 1)
	for _, ns := range []map[string]any{{"name": "prod", "labels": map[string]any{"env": "prod"}}, {"name": "dev"}} {
		expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces", map[string]any{"metadata": ns}), 201, "")
	}
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/dev/configmaps", configMap("a", nil)), 201, "")
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/prod/configmaps", configMap("a", nil)), 400, "")
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/prod/configmaps", configMap("b", map[string]any{"skip": "1"})), 201, "")
	if n := len(val.requests()); n != 1 {
		t.Fatalf("webhook called %d times, want 1", n)
	}
	// a namespace's own labels are what its selector sees
	nsHook := configMapHook("ns.example.com", val.url("/"), val.ca)
	nsHook["rules"].([]any)[0].(map[string]any)["resources"] = []any{"namespaces"}
	nsHook["namespaceSelector"] = map[string]any{"matchLabels": map[string]any{"env": "prod"}}
	expect(t, do(t, h, http.MethodPost, validatingPath, webhookConfig("Validating", "ns", nsHook)), 201, "")
	waitHooks(t, a, 0, 2)
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces", map[string]any{"metadata": map[string]any{"name": "test"}}), 201, "")
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces", map[string]any{"metadata": map[string]any{"name": "prod2", "labels": map[string]any{"env": "prod"}}}), 400, "")
	if r := val.requests()[1]; r.Namespace != "prod2" || r.Name != "prod2" {
		t.Fatalf("a namespace's request: %s/%s", r.Namespace, r.Name)
	}
	// a configmap in a namespace that doesn't exist, with a selector to check
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/nowhere/configmaps", configMap("a", nil)), 404, "")
}

func TestWebhookReinvocation(t *testing.T) {
	_, h, a := webhookTestServer(t)
	var first atomic.Int32
	var sawSecond atomic.Bool
	hookA := newFakeWebhook(t, func(r *admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
		n := first.Add(1)
		if strings.Contains(string(r.Object.Raw), `"second":"yes"`) {
			sawSecond.Store(true)
		}
		return addLabel("first", fmt.Sprint(n))(r)
	})
	hookB := newFakeWebhook(t, addLabel("second", "yes"))
	ha := configMapHook("a.example.com", hookA.url("/"), hookA.ca)
	ha["reinvocationPolicy"] = "IfNeeded"
	expect(t, do(t, h, http.MethodPost, mutatingPath, webhookConfig("Mutating", "a", ha)), 201, "")
	expect(t, do(t, h, http.MethodPost, mutatingPath, webhookConfig("Mutating", "b", configMapHook("b.example.com", hookB.url("/"), hookB.ca))), 201, "")
	waitHooks(t, a, 2, 0)
	got := expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps", configMap("a", nil)), 201, "")
	if first.Load() != 2 || !sawSecond.Load() || dig(got, "metadata", "labels", "first") != "2" || dig(got, "metadata", "labels", "second") != "yes" {
		t.Fatalf("calls %d, saw b's label %v, labels %v", first.Load(), sawSecond.Load(), dig(got, "metadata", "labels"))
	}
	if n := len(hookB.requests()); n != 1 {
		t.Fatalf("b (Never) called %d times", n)
	}
}

func TestWebhookMatchConditions(t *testing.T) {
	_, h, a := webhookTestServer(t)
	val := newFakeWebhook(t, func(*admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
		return &admissionv1.AdmissionResponse{Allowed: false}
	})
	hook := configMapHook("cel.example.com", val.url("/"), val.ca)
	hook["matchConditions"] = []any{map[string]any{"name": "not-skipped", "expression": "object.metadata.name != 'skip'"}}
	expect(t, do(t, h, http.MethodPost, validatingPath, webhookConfig("Validating", "cel", hook)), 201, "")
	waitHooks(t, a, 0, 1)
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps", configMap("skip", nil)), 201, "")
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps", configMap("other", nil)), 400, "")
	// a condition that fails to evaluate, with failurePolicy Fail
	bad := configMapHook("bad.example.com", val.url("/"), val.ca)
	bad["matchConditions"] = []any{map[string]any{"name": "missing", "expression": "object.data.nope == 'x'"}}
	expect(t, do(t, h, http.MethodPut, validatingPath+"/cel", webhookConfig("Validating", "cel", bad)), 200, "")
	eventually(t, func() bool { _, v := a.cache.hooks(); return len(v) == 1 && v[0].spec.Name == "bad.example.com" })
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps", configMap("third", nil)), 403, metav1.StatusReasonForbidden)
}

func TestWebhookDryRun(t *testing.T) {
	s, h, a := webhookTestServer(t)
	val := newFakeWebhook(t, allow)
	hook := configMapHook("dry.example.com", val.url("/"), val.ca)
	hook["sideEffects"] = "NoneOnDryRun"
	expect(t, do(t, h, http.MethodPost, validatingPath, webhookConfig("Validating", "dry", hook)), 201, "")
	waitHooks(t, a, 0, 1)
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps?dryRun=All", configMap("a", nil)), 201, "")
	if r := val.requests()[0]; r.DryRun == nil || !*r.DryRun || !strings.Contains(string(r.Options.Raw), `"dryRun":["All"]`) {
		t.Fatalf("dry run request: %+v", r)
	}
	// v1 refuses sideEffects Some, but one stored before may have it
	hook["sideEffects"] = "Some"
	expect(t, do(t, h, http.MethodPut, validatingPath+"/dry", webhookConfig("Validating", "dry", hook)), 422, metav1.StatusReasonInvalid)
	res := s.byGV[admissionregistrationv1.SchemeGroupVersion]["validatingwebhookconfigurations"]
	if _, err := s.st.Delete(res.key("", "dry"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.st.Create(res.key("", "dry"), mustJSON(webhookConfig("Validating", "dry", hook))); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { _, v := a.cache.hooks(); return len(v) == 1 && !sideEffectFree(v[0]) })
	m := expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps?dryRun=All", configMap("a", nil)), 400, metav1.StatusReasonBadRequest)
	if !strings.Contains(fmt.Sprint(m["message"]), "does not support dry run") {
		t.Fatalf("dry run: %v", m["message"])
	}
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps", configMap("a", nil)), 201, "")
}

func TestWebhookDelete(t *testing.T) {
	_, h, a := webhookTestServer(t)
	var deletes atomic.Int32
	mut := newFakeWebhook(t, func(r *admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
		if r.Operation == admissionv1.Delete && r.OldObject.Raw != nil {
			deletes.Add(1)
		}
		return &admissionv1.AdmissionResponse{Allowed: true}
	})
	val := newFakeWebhook(t, func(r *admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
		return &admissionv1.AdmissionResponse{Allowed: !strings.Contains(string(r.OldObject.Raw), `"keep":"true"`)}
	})
	for _, c := range []struct {
		kind string
		f    *fakeWebhook
	}{{"Mutating", mut}, {"Validating", val}} {
		hook := configMapHook(strings.ToLower(c.kind)+".example.com", c.f.url("/"), c.f.ca)
		hook["rules"].([]any)[0].(map[string]any)["operations"] = []any{"DELETE"}
		path := mutatingPath
		if c.kind == "Validating" {
			path = validatingPath
		}
		expect(t, do(t, h, http.MethodPost, path, webhookConfig(c.kind, "del", hook)), 201, "")
	}
	waitHooks(t, a, 1, 1)
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps", configMap("kept", map[string]any{"keep": "true"})), 201, "")
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps", configMap("gone", nil)), 201, "")
	expect(t, do(t, h, http.MethodDelete, "/api/v1/namespaces/default/configmaps/kept", nil), 400, "")
	expect(t, do(t, h, http.MethodDelete, "/api/v1/namespaces/default/configmaps/gone", nil), 200, "")
	if deletes.Load() != 2 || len(val.requests()) != 2 {
		t.Fatalf("mutating saw %d deletes, validating %d", deletes.Load(), len(val.requests()))
	}
}

func TestWebhookExemptAndCABundle(t *testing.T) {
	_, h, a := webhookTestServer(t)
	val := newFakeWebhook(t, allow)
	other, _ := testCert(t)
	hook := configMapHook("ca.example.com", val.url("/"), other) // not the CA that signed it
	rule := hook["rules"].([]any)[0].(map[string]any)
	rule["apiGroups"], rule["resources"], rule["operations"] = []any{"*"}, []any{"*"}, []any{"*"}
	rule["apiVersions"] = []any{"*"}
	expect(t, do(t, h, http.MethodPost, validatingPath, webhookConfig("Validating", "ca", hook)), 201, "")
	waitHooks(t, a, 0, 1)
	m := expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps", configMap("a", nil)), 500, "")
	if !strings.Contains(fmt.Sprint(m["message"]), "certificate") {
		t.Fatalf("caBundle: %v", m["message"])
	}
	// the broken webhook doesn't keep anyone from fixing it
	expect(t, do(t, h, http.MethodDelete, validatingPath+"/ca", nil), 200, "")
	waitHooks(t, a, 0, 0)
	if len(val.requests()) != 0 {
		t.Fatal("the webhook was reached despite its wrong caBundle")
	}
}

// TestWebhookReviewVersions: a webhook that takes only v1beta1 reviews,
// which sax k doesn't send, fails as its failurePolicy says.
func TestWebhookReviewVersions(t *testing.T) {
	_, h, a := webhookTestServer(t)
	val := newFakeWebhook(t, allow)
	hook := configMapHook("old.example.com", val.url("/"), val.ca)
	hook["admissionReviewVersions"] = []any{"v1beta1"}
	expect(t, do(t, h, http.MethodPost, validatingPath, webhookConfig("Validating", "old", hook)), 201, "")
	waitHooks(t, a, 0, 1)
	m := expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps", configMap("a", nil)), 500, "")
	if !strings.Contains(fmt.Sprint(m["message"]), "does not accept admission.k8s.io/v1") {
		t.Fatalf("review versions: %v", m["message"])
	}
}

// TestWebhookBadAnswers: answers Kubernetes refuses fail the call.
func TestWebhookBadAnswers(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mutating bool
		answer   func(*admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse
		want     string
	}{
		{"validating patch", false, addLabel("x", "y"), "may not return response.patch"},
		{"patch type", true, func(*admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
			return &admissionv1.AdmissionResponse{Allowed: true, Patch: []byte(`[]`)}
		}, "patchType"},
		{"bad patch", true, func(*admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
			return &admissionv1.AdmissionResponse{Allowed: true, PatchType: &jsonPatch, Patch: []byte(`[{"op":"remove","path":"/nope"}]`)}
		}, "apply the patch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, h, a := webhookTestServer(t)
			f := newFakeWebhook(t, tc.answer)
			kind, path, m, v := "Validating", validatingPath, 0, 1
			if tc.mutating {
				kind, path, m, v = "Mutating", mutatingPath, 1, 0
			}
			expect(t, do(t, h, http.MethodPost, path, webhookConfig(kind, "x", configMapHook("x.example.com", f.url("/"), f.ca))), 201, "")
			waitHooks(t, a, m, v)
			got := expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps", configMap("a", nil)), 500, "")
			if !strings.Contains(fmt.Sprint(got["message"]), tc.want) {
				t.Fatalf("got %v, want %q", got["message"], tc.want)
			}
		})
	}
}
