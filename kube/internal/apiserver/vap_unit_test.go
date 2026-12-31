package apiserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	authnuser "k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	"k8s.io/apiserver/pkg/warning"

	"github.com/asc/sax/kube/internal/store"
)

type fixedAuthorizer struct {
	d    Decision
	seen *Attributes
}

func (f fixedAuthorizer) Authorize(_ context.Context, a Attributes) (Decision, string, error) {
	*f.seen = a
	return f.d, "because", nil
}

func TestPolicyAuthorizer(t *testing.T) {
	s, _ := testServer(t)
	at := authorizer.AttributesRecord{User: &authnuser.DefaultInfo{Name: "u", Groups: []string{"g"}}, Verb: "create",
		APIGroup: "apps", Resource: "deployments", Namespace: "default", ResourceRequest: true}
	if d, _, _ := (policyAuthorizer{s: s}).Authorize(context.Background(), at); d != authorizer.DecisionAllow {
		t.Fatalf("no authorizer: %v", d)
	}
	var seen Attributes
	for d, want := range map[Decision]authorizer.Decision{DecisionAllow: authorizer.DecisionAllow,
		DecisionDeny: authorizer.DecisionDeny, DecisionNoOpinion: authorizer.DecisionNoOpinion} {
		s.SetAuthorizer(fixedAuthorizer{d: d, seen: &seen})
		if got, reason, _ := (policyAuthorizer{s: s}).Authorize(context.Background(), at); got != want || reason != "because" {
			t.Fatalf("%v: %v %q", d, got, reason)
		}
	}
	if seen.User.Name != "u" || seen.Verb != "create" || seen.Resource != "deployments" || !seen.ResourceRequest {
		t.Fatalf("attributes: %+v", seen)
	}
}

func TestNamespaceLister(t *testing.T) {
	s, _ := testServer(t)
	l := namespaceLister{s: s}
	all, err := l.List(labels.Everything())
	if err != nil || len(all) == 0 {
		t.Fatalf("list: %v %v", all, err)
	}
	none, _ := l.List(labels.SelectorFromSet(labels.Set{"nope": "x"}))
	if len(none) != 0 {
		t.Fatalf("selected: %v", none)
	}
	c := namespaceClient(l.Get)
	if ns, err := c.CoreV1().Namespaces().Get(context.Background(), "default", metav1.GetOptions{}); err != nil || ns.Name != "default" {
		t.Fatalf("get: %v %v", ns, err)
	}
	if _, err := c.CoreV1().Namespaces().Get(context.Background(), "missing", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("missing: %v", err)
	}
}

func TestPolicyHelpers(t *testing.T) {
	for r, code := range map[metav1.StatusReason]int32{metav1.StatusReasonForbidden: 403, metav1.StatusReasonUnauthorized: 401,
		metav1.StatusReasonRequestEntityTooLarge: 413, metav1.StatusReasonInvalid: 422} {
		if reasonCode(r) != code {
			t.Fatalf("%s: %d", r, reasonCode(r))
		}
	}
	gvk := appsv1.SchemeGroupVersion.WithKind("Deployment")
	if withKind(nil, gvk) != nil {
		t.Fatal("nil")
	}
	d := &appsv1.Deployment{}
	if out := withKind(d, gvk); out.GetObjectKind().GroupVersionKind() != gvk || !d.GroupVersionKind().Empty() {
		t.Fatal("kind not set on a copy")
	}
	var o objectInterfaces
	if o.GetObjectCreater() != nil || o.GetObjectTyper() != nil || o.GetObjectDefaulter() != nil || o.GetObjectConvertor() != nil {
		t.Fatal("object interfaces")
	}
	if errs := celFieldError(nil, "x", nil); errs != nil {
		t.Fatal(errs)
	}
}

// TestPolicyDelete: on a delete the stored object is oldObject, and the
// namespace is namespaceObject.
func TestPolicyDelete(t *testing.T) {
	_, h := policyServer(t)
	p := policy("keep", map[string]any{"validations": []any{map[string]any{
		"expression": "namespaceObject.metadata.name != 'default' || !has(oldObject.metadata.labels) || !('keep' in oldObject.metadata.labels)"}}})
	p["spec"].(map[string]any)["matchConstraints"] = map[string]any{"resourceRules": []any{map[string]any{
		"apiGroups": []any{""}, "apiVersions": []any{"v1"}, "operations": []any{"DELETE"}, "resources": []any{"configmaps"}}}}
	expect(t, do(t, h, http.MethodPost, policiesPath, p), 201, "")
	expect(t, do(t, h, http.MethodPost, bindingsPath, binding("keep", "keep", nil)), 201, "")
	for _, n := range []string{"kept", "gone"} {
		cm := map[string]any{"metadata": map[string]any{"name": n}}
		if n == "kept" {
			cm["metadata"].(map[string]any)["labels"] = map[string]any{"keep": "yes"}
		}
		expect(t, do(t, h, http.MethodPost, configMapPath, cm), 201, "")
	}
	waitFor(t, func() bool { return do(t, h, http.MethodDelete, configMapPath+"/kept?dryRun=All", nil).Code == 422 })
	expect(t, do(t, h, http.MethodDelete, configMapPath+"/gone", nil), 200, "")
}

func TestPolicyCacheRelists(t *testing.T) {
	s, _ := testServer(t)
	c := newPolicyCache(s, t.Logf)
	if _, err := c.list(); err != nil {
		t.Fatal(err)
	}
	c.apply(store.Event{Type: store.Added, KV: store.KeyValue{Key: policyPrefix + "ies/x", Value: []byte("{")}})
	c.apply(store.Event{Type: store.Deleted, KV: store.KeyValue{Key: policyPrefix + "ybindings/x"}})
	c.apply(store.Event{Type: store.Deleted, KV: store.KeyValue{Key: policyPrefix + "ies/x"}})
	if len(c.snapshot()) != 0 {
		t.Fatal("snapshot")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.follow(ctx, 0) // returns at once
}

func TestHeaderWarnings(t *testing.T) {
	rec := httptest.NewRecorder()
	ctx := withWarnings(context.Background(), rec)
	warning.AddWarning(ctx, "", "a")
	warning.AddWarning(ctx, "", "a")
	warning.AddWarning(ctx, "agent", "b")
	warning.AddWarning(ctx, "", "")
	if got := rec.Header().Values("Warning"); len(got) != 2 || got[0] != `299 - "a"` || got[1] != `299 agent "b"` {
		t.Fatalf("warnings: %q", got)
	}
}
