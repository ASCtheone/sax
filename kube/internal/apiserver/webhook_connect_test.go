package apiserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// A validating webhook on pods/attach CONNECT sees PodAttachOptions and
// may refuse the attach, before the server connects to the node.
func TestWebhookDeniesAttach(t *testing.T) {
	_, h, a := webhookTestServer(t)
	deny := newFakeWebhook(t, func(r *admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
		var o corev1.PodAttachOptions
		if err := json.Unmarshal(r.Object.Raw, &o); err != nil || o.Kind != "PodAttachOptions" || r.Kind.Kind != "PodAttachOptions" ||
			r.Operation != admissionv1.Connect || r.SubResource != "attach" {
			return &admissionv1.AdmissionResponse{Result: &metav1.Status{Message: fmt.Sprintf("unexpected review %+v", r)}}
		}
		if o.Stdin && o.Container == "c" {
			return &admissionv1.AdmissionResponse{Result: &metav1.Status{Message: "attaching to pod 'p' is not allowed"}}
		}
		return &admissionv1.AdmissionResponse{Allowed: true}
	})
	hook := configMapHook("attach.example.com", deny.url("/"), deny.ca)
	hook["rules"] = []any{map[string]any{"operations": []any{"CONNECT"}, "apiGroups": []any{""}, "apiVersions": []any{"v1"}, "resources": []any{"pods/attach"}}}
	expect(t, do(t, h, http.MethodPost, validatingPath, webhookConfig("Validating", "attach", hook)), 201, "")
	waitHooks(t, a, 0, 1)
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/pods", pod("p", map[string]any{"name": "c", "image": "pause"})), 201, "")
	m := expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/pods/p/attach?container=c&stdin=true&stdout=true", nil), 400, "")
	if msg := fmt.Sprint(m["message"]); !strings.Contains(msg, "attaching to pod 'p' is not allowed") {
		t.Fatalf("refusal: %s", msg)
	}
	if len(deny.requests()) != 1 {
		t.Fatalf("webhook called %d times", len(deny.requests()))
	}
}

func TestConnectOptions(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/x?command=ls&command=-l&stdin=true&ports=80&ports=nope", nil)
	if o := connectOptions("exec", r).(*corev1.PodExecOptions); len(o.Command) != 2 || !o.Stdin || o.Kind != "PodExecOptions" {
		t.Errorf("exec %+v", o)
	}
	if o := connectOptions("portforward", r).(*corev1.PodPortForwardOptions); len(o.Ports) != 1 || o.Ports[0] != 80 {
		t.Errorf("portforward %+v", o)
	}
	if connectOptions("log", r) != nil {
		t.Error("log is no connect")
	}
}

// A mutating webhook's additions are defaulted, as Kubernetes defaults
// after mutating webhooks: an init container it adds gets a pull policy
// and a termination message policy.
func TestWebhookMutationDefaulted(t *testing.T) {
	_, h, a := webhookTestServer(t)
	addInit := newFakeWebhook(t, func(*admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
		patch := `[{"op":"add","path":"/spec/initContainers","value":[{"name":"webhook-added-init-container","image":"busybox"}]}]`
		return &admissionv1.AdmissionResponse{Allowed: true, PatchType: &jsonPatch, Patch: []byte(patch)}
	})
	hook := configMapHook("init.example.com", addInit.url("/"), addInit.ca)
	hook["rules"] = []any{map[string]any{"operations": []any{"CREATE"}, "apiGroups": []any{""}, "apiVersions": []any{"v1"}, "resources": []any{"pods"}}}
	expect(t, do(t, h, http.MethodPost, mutatingPath, webhookConfig("Mutating", "init", hook)), 201, "")
	waitHooks(t, a, 1, 0)
	got := expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/pods", pod("p", map[string]any{"name": "c", "image": "pause"})), 201, "")
	init := dig(got, "spec", "initContainers").([]any)[0].(map[string]any)
	if init["terminationMessagePolicy"] != "File" || init["imagePullPolicy"] == nil {
		t.Fatalf("init container not defaulted: %v", init)
	}
}
