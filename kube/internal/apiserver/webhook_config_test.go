package apiserver

import (
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestWebhookConfigValidation(t *testing.T) {
	_, h := testServer(t)
	base := func() map[string]any { return configMapHook("ok.example.com", "https://hook.example.com/x", nil) }
	edit := func(f func(h map[string]any)) map[string]any { hk := base(); f(hk); return hk }
	rule := func(h map[string]any) map[string]any { return h["rules"].([]any)[0].(map[string]any) }
	for _, tc := range []struct {
		name  string
		hooks []any
		field string
	}{
		{"short name", []any{edit(func(h map[string]any) { h["name"] = "hook.example" })}, "webhooks[0].name"},
		{"no name", []any{edit(func(h map[string]any) { delete(h, "name") })}, "webhooks[0].name"},
		{"duplicate", []any{base(), base()}, "webhooks[1].name"},
		{"http", []any{edit(func(h map[string]any) { h["clientConfig"] = map[string]any{"url": "http://hook.example.com"} })}, "webhooks[0].clientConfig.url"},
		{"query", []any{edit(func(h map[string]any) { h["clientConfig"] = map[string]any{"url": "https://hook.example.com/?a=b"} })}, "webhooks[0].clientConfig.url"},
		{"user", []any{edit(func(h map[string]any) { h["clientConfig"] = map[string]any{"url": "https://me@hook.example.com/"} })}, "webhooks[0].clientConfig.url"},
		{"no client", []any{edit(func(h map[string]any) { h["clientConfig"] = map[string]any{} })}, "webhooks[0].clientConfig"},
		{"both", []any{edit(func(h map[string]any) {
			h["clientConfig"] = map[string]any{"url": "https://a.example.com", "service": map[string]any{"name": "a", "namespace": "b"}}
		})}, "webhooks[0].clientConfig"},
		{"service", []any{edit(func(h map[string]any) {
			h["clientConfig"] = map[string]any{"service": map[string]any{"port": 70000, "path": "nope"}}
		})}, "webhooks[0].clientConfig.service.name"},
		{"path dots", []any{edit(func(h map[string]any) {
			h["clientConfig"] = map[string]any{"service": map[string]any{"name": "a", "namespace": "b", "path": "/a/../b"}}
		})}, "webhooks[0].clientConfig.service.path"},
		{"path slashes", []any{edit(func(h map[string]any) {
			h["clientConfig"] = map[string]any{"service": map[string]any{"name": "a", "namespace": "b", "path": "/a//b"}}
		})}, "webhooks[0].clientConfig.service.path"},
		{"side effects", []any{edit(func(h map[string]any) { delete(h, "sideEffects") })}, "webhooks[0].sideEffects"},
		{"side effects some", []any{edit(func(h map[string]any) { h["sideEffects"] = "Unknown" })}, "webhooks[0].sideEffects"},
		{"failure policy", []any{edit(func(h map[string]any) { h["failurePolicy"] = "Maybe" })}, "webhooks[0].failurePolicy"},
		{"match policy", []any{edit(func(h map[string]any) { h["matchPolicy"] = "Close" })}, "webhooks[0].matchPolicy"},
		{"timeout", []any{edit(func(h map[string]any) { h["timeoutSeconds"] = 31 })}, "webhooks[0].timeoutSeconds"},
		{"review versions", []any{edit(func(h map[string]any) { h["admissionReviewVersions"] = []any{"v2"} })}, "webhooks[0].admissionReviewVersions"},
		{"no review versions", []any{edit(func(h map[string]any) { delete(h, "admissionReviewVersions") })}, "webhooks[0].admissionReviewVersions"},
		{"dup review versions", []any{edit(func(h map[string]any) { h["admissionReviewVersions"] = []any{"v1", "v1"} })}, "webhooks[0].admissionReviewVersions[1]"},
		{"operations", []any{edit(func(h map[string]any) { rule(h)["operations"] = []any{"*", "CREATE"} })}, "webhooks[0].rules[0].operations"},
		{"operation", []any{edit(func(h map[string]any) { rule(h)["operations"] = []any{"READ"} })}, "webhooks[0].rules[0].operations[0]"},
		{"no operations", []any{edit(func(h map[string]any) { rule(h)["operations"] = []any{} })}, "webhooks[0].rules[0].operations"},
		{"groups", []any{edit(func(h map[string]any) { rule(h)["apiGroups"] = []any{"*", "apps"} })}, "webhooks[0].rules[0].apiGroups"},
		{"versions", []any{edit(func(h map[string]any) { rule(h)["apiVersions"] = []any{""} })}, "webhooks[0].rules[0].apiVersions[0]"},
		{"no resources", []any{edit(func(h map[string]any) { rule(h)["resources"] = []any{} })}, "webhooks[0].rules[0].resources"},
		{"empty resource", []any{edit(func(h map[string]any) { rule(h)["resources"] = []any{""} })}, "webhooks[0].rules[0].resources[0]"},
		{"double wildcard", []any{edit(func(h map[string]any) { rule(h)["resources"] = []any{"*/*", "pods"} })}, "webhooks[0].rules[0].resources"},
		{"single wildcard", []any{edit(func(h map[string]any) { rule(h)["resources"] = []any{"*", "pods"} })}, "webhooks[0].rules[0].resources"},
		{"sub wildcard", []any{edit(func(h map[string]any) { rule(h)["resources"] = []any{"pods/*", "pods/status"} })}, "webhooks[0].rules[0].resources[1]"},
		{"res wildcard", []any{edit(func(h map[string]any) { rule(h)["resources"] = []any{"*/status", "pods/status"} })}, "webhooks[0].rules[0].resources[1]"},
		{"scope", []any{edit(func(h map[string]any) { rule(h)["scope"] = "Galaxy" })}, "webhooks[0].rules[0].scope"},
		{"selector", []any{edit(func(h map[string]any) {
			h["objectSelector"] = map[string]any{"matchExpressions": []any{map[string]any{"key": "a", "operator": "In"}}}
		})}, "webhooks[0].objectSelector.matchExpressions[0].values"},
		{"ns selector", []any{edit(func(h map[string]any) {
			h["namespaceSelector"] = map[string]any{"matchLabels": map[string]any{"a b": "c"}}
		})}, "webhooks[0].namespaceSelector.matchLabels"},
		{"cel", []any{edit(func(h map[string]any) {
			h["matchConditions"] = []any{map[string]any{"name": "x", "expression": "object.metadata.name +"}}
		})}, "webhooks[0].matchConditions[0].expression"},
		{"cel names", []any{edit(func(h map[string]any) {
			h["matchConditions"] = []any{map[string]any{"name": "x", "expression": "true"}, map[string]any{"name": "x", "expression": "true"}}
		})}, "webhooks[0].matchConditions[1].name"},
		{"cel empty", []any{edit(func(h map[string]any) { h["matchConditions"] = []any{map[string]any{"name": "", "expression": ""}} })}, "webhooks[0].matchConditions[0].name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := webhookConfig("Validating", "v", nil)
			cfg["webhooks"] = tc.hooks
			m := expect(t, do(t, h, http.MethodPost, validatingPath, cfg), 422, metav1.StatusReasonInvalid)
			if !strings.Contains(fmt.Sprint(dig(m, "details", "causes")), tc.field) {
				t.Fatalf("want %s in %v", tc.field, dig(m, "details", "causes"))
			}
		})
	}
	reinvoke := base()
	reinvoke["reinvocationPolicy"] = "Always"
	expect(t, do(t, h, http.MethodPost, mutatingPath, webhookConfig("Mutating", "m", reinvoke)), 422, metav1.StatusReasonInvalid)
}

func TestWebhookConfigDefaults(t *testing.T) {
	_, h := testServer(t)
	hook := configMapHook("svc.example.com", "", nil)
	// an empty path is "/", as in Kubernetes (the e2e tests use it)
	hook["clientConfig"] = map[string]any{"service": map[string]any{"name": "hook", "namespace": "default", "path": ""}}
	got := expect(t, do(t, h, http.MethodPost, mutatingPath, webhookConfig("Mutating", "m", hook)), 201, "")
	w := got["webhooks"].([]any)[0].(map[string]any)
	want := map[string]any{"failurePolicy": "Fail", "matchPolicy": "Equivalent", "timeoutSeconds": float64(10), "reinvocationPolicy": "Never"}
	for k, v := range want {
		if w[k] != v {
			t.Errorf("%s: %v, want %v", k, w[k], v)
		}
	}
	if dig(w, "clientConfig", "service", "port") != float64(443) || w["rules"].([]any)[0].(map[string]any)["scope"] != "*" ||
		w["namespaceSelector"] == nil || w["objectSelector"] == nil {
		t.Fatalf("defaults: %v", w)
	}
	tbl := do(t, h, http.MethodGet, mutatingPath, nil, "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
	if !strings.Contains(tbl.Body.String(), `"Webhooks"`) {
		t.Fatalf("table: %s", tbl.Body.String())
	}
}

// TestWebhookService: a webhook behind a Service is dialed at a ready
// endpoint of its slices, its certificate checked for NAME.NS.svc.
func TestWebhookService(t *testing.T) {
	s, h, a := webhookTestServer(t)
	f := newFakeWebhook(t, refuseLabelled, "hook.default.svc")
	svc := map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"name": "hook"},
		"spec": map[string]any{"selector": map[string]any{"app": "hook"},
			"ports": []any{map[string]any{"name": "https", "port": 443, "targetPort": f.port()}}}}
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/services", svc), 201, "")
	slice := func(name string, ready bool, addr string) map[string]any {
		return map[string]any{"apiVersion": "discovery.k8s.io/v1", "kind": "EndpointSlice",
			"metadata":    map[string]any{"name": name, "labels": map[string]any{"kubernetes.io/service-name": "hook"}},
			"addressType": "IPv4", "ports": []any{map[string]any{"name": "https", "port": f.port()}},
			"endpoints": []any{map[string]any{"addresses": []any{addr}, "conditions": map[string]any{"ready": ready}}}}
	}
	cc := admissionregistrationv1.WebhookClientConfig{Service: &admissionregistrationv1.ServiceReference{Namespace: "default", Name: "hook"}}
	if _, err := s.webhookTarget(cc); err == nil || !strings.Contains(err.Error(), "no ready endpoints") {
		t.Fatalf("without endpoints: %v", err)
	}
	expect(t, do(t, h, http.MethodPost, "/apis/discovery.k8s.io/v1/namespaces/default/endpointslices", slice("hook-a", false, "127.0.0.2")), 201, "")
	expect(t, do(t, h, http.MethodPost, "/apis/discovery.k8s.io/v1/namespaces/default/endpointslices", slice("hook-b", true, "127.0.0.1")), 201, "")
	tgt, err := s.webhookTarget(cc)
	if err != nil || tgt.url.Host != fmt.Sprintf("127.0.0.1:%d", f.port()) || tgt.serverName != "hook.default.svc" {
		t.Fatalf("target %+v: %v", tgt, err)
	}
	port := int32(8443)
	if _, err := s.webhookTarget(admissionregistrationv1.WebhookClientConfig{Service: &admissionregistrationv1.ServiceReference{
		Namespace: "default", Name: "hook", Port: &port}}); err == nil || !strings.Contains(err.Error(), "no port 8443") {
		t.Fatalf("wrong port: %v", err)
	}
	if _, err := s.webhookTarget(admissionregistrationv1.WebhookClientConfig{Service: &admissionregistrationv1.ServiceReference{
		Namespace: "default", Name: "nope"}}); err == nil {
		t.Fatal("a service that doesn't exist")
	}

	hook := configMapHook("svc.example.com", "", f.ca)
	hook["clientConfig"] = map[string]any{"caBundle": f.ca, "service": map[string]any{"name": "hook", "namespace": "default", "path": "/validate"}}
	expect(t, do(t, h, http.MethodPost, validatingPath, webhookConfig("Validating", "svc", hook)), 201, "")
	waitHooks(t, a, 0, 1)
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps", configMap("a", nil)), 201, "")
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps", configMap("b", map[string]any{"deny": "true"})), 403, "")

	ext := map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"name": "ext"},
		"spec": map[string]any{"type": "ExternalName", "externalName": "hook.example.com"}}
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/services", ext), 201, "")
	if addr, err := s.serviceAddress("default", "ext", 443); err != nil || addr != "hook.example.com:443" {
		t.Fatalf("external name: %s %v", addr, err)
	}
}

// TestWebhookEquivalent: a webhook naming another version of a resource
// sees requests at the request's version converted to its own
// (matchPolicy Equivalent), and not with Exact.
func TestWebhookEquivalent(t *testing.T) {
	s, h, a := webhookTestServer(t)
	syncing(t, s)
	expect(t, do(t, h, http.MethodPost, crdsPath, widgetCRD()), 201, "")
	eventually(t, func() bool { return do(t, h, http.MethodGet, "/apis/example.com/v1beta1", nil).Code == 200 })
	mut := newFakeWebhook(t, addLabel("seen", "v1beta1"))
	hook := configMapHook("eq.example.com", mut.url("/"), mut.ca)
	r := hook["rules"].([]any)[0].(map[string]any)
	r["apiGroups"], r["apiVersions"], r["resources"] = []any{"example.com"}, []any{"v1beta1"}, []any{"widgets"}
	exact := maps.Clone(hook)
	exact["name"], exact["matchPolicy"] = "exact.example.com", "Exact"
	cfg := webhookConfig("Mutating", "eq", hook)
	cfg["webhooks"] = []any{hook, exact}
	expect(t, do(t, h, http.MethodPost, mutatingPath, cfg), 201, "")
	waitHooks(t, a, 2, 0)
	got := expect(t, do(t, h, http.MethodPost, "/apis/example.com/v1/namespaces/default/widgets", widget("a", nil)), 201, "")
	if dig(got, "metadata", "labels", "seen") != "v1beta1" || got["apiVersion"] != "example.com/v1" {
		t.Fatalf("widget: %v", got)
	}
	reqs := mut.requests()
	if len(reqs) != 1 || reqs[0].Kind.Version != "v1beta1" || reqs[0].RequestKind.Version != "v1" ||
		!strings.Contains(string(reqs[0].Object.Raw), `"apiVersion":"example.com/v1beta1"`) {
		t.Fatalf("requests: %d %+v", len(reqs), reqs)
	}
}

// TestWebhookOptions: deletes carry DeleteOptions, an orphaning one its
// propagation policy.
func TestWebhookOptions(t *testing.T) {
	if o := admissionOptions(OpDelete, writeOptions{orphan: true, dryRun: true}).(*metav1.DeleteOptions); o.PropagationPolicy == nil ||
		*o.PropagationPolicy != metav1.DeletePropagationOrphan || o.DryRun[0] != metav1.DryRunAll || o.Kind != "DeleteOptions" {
		t.Fatalf("delete options: %+v", o)
	}
	if admissionOptions("CONNECT", writeOptions{}) != nil {
		t.Fatal("connect options")
	}
	if err := webhookDenied("x", nil); !strings.Contains(err.Error(), "without explanation") {
		t.Fatal(err)
	}
	if err := webhookDenied("x", &metav1.Status{Reason: "Nope", Status: metav1.StatusSuccess}); !strings.Contains(err.Error(), "request: Nope") {
		t.Fatal(err)
	}
	if _, err := checkReview(&admissionv1.AdmissionReview{Request: &admissionv1.AdmissionRequest{UID: "a"}},
		&admissionv1.AdmissionReview{TypeMeta: metav1.TypeMeta{APIVersion: "admission.k8s.io/v1", Kind: "AdmissionReview"},
			Response: &admissionv1.AdmissionResponse{UID: "b"}}, false); err == nil || !strings.Contains(err.Error(), "response.uid") {
		t.Fatalf("uid: %v", err)
	}
	if _, err := checkReview(&admissionv1.AdmissionReview{}, &admissionv1.AdmissionReview{}, false); err == nil {
		t.Fatal("no kind")
	}
	if _, err := checkReview(&admissionv1.AdmissionReview{}, &admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{APIVersion: "admission.k8s.io/v1", Kind: "AdmissionReview"}}, false); err == nil {
		t.Fatal("no response")
	}
}
