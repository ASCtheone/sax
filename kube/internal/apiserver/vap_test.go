package apiserver

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	policiesPath  = "/apis/admissionregistration.k8s.io/v1/validatingadmissionpolicies"
	bindingsPath  = "/apis/admissionregistration.k8s.io/v1/validatingadmissionpolicybindings"
	deploysPath   = "/apis/apps/v1/namespaces/default/deployments"
	configMapPath = "/api/v1/namespaces/default/configmaps"
)

// policyServer is a test server with admission policies on.
func policyServer(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	s, h := testServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := s.EnableAdmissionPolicies(ctx, t.Logf); err != nil {
		t.Fatal(err)
	}
	return s, h
}

// deploy is a deployment with n replicas.
func deploy(name string, n int) map[string]any {
	d := deployment(name, "Deployment", map[string]string{"app": name}, "nginx")
	d["spec"].(map[string]any)["replicas"] = n
	return d
}

// policy is a ValidatingAdmissionPolicy on deployments' creates and
// updates, with spec's other fields added.
func policy(name string, spec map[string]any) map[string]any {
	full := map[string]any{"matchConstraints": map[string]any{"resourceRules": []any{map[string]any{
		"apiGroups": []any{"apps"}, "apiVersions": []any{"v1"}, "operations": []any{"CREATE", "UPDATE"}, "resources": []any{"deployments"}}}}}
	for k, v := range spec {
		full[k] = v
	}
	return map[string]any{"apiVersion": "admissionregistration.k8s.io/v1", "kind": "ValidatingAdmissionPolicy",
		"metadata": map[string]any{"name": name}, "spec": full}
}

func binding(name, policy string, spec map[string]any) map[string]any {
	full := map[string]any{"policyName": policy, "validationActions": []any{"Deny"}}
	for k, v := range spec {
		full[k] = v
	}
	return map[string]any{"apiVersion": "admissionregistration.k8s.io/v1", "kind": "ValidatingAdmissionPolicyBinding",
		"metadata": map[string]any{"name": name}, "spec": full}
}

var maxFive = map[string]any{"validations": []any{map[string]any{
	"expression": "object.spec.replicas <= 5", "message": "replicas must be no more than 5"}}}

// applied waits for the cache to have what was just written: until a
// probe write is answered with code.
func applied(t *testing.T, h http.Handler, path string, probe map[string]any, code int) *httptest.ResponseRecorder {
	t.Helper()
	var rec *httptest.ResponseRecorder
	waitFor(t, func() bool {
		rec = do(t, h, http.MethodPost, path+"?dryRun=All", probe)
		return rec.Code == code
	})
	return rec
}

func TestPolicyDenyReplicas(t *testing.T) {
	_, h := policyServer(t)
	expect(t, do(t, h, http.MethodPost, policiesPath, policy("max-replicas", maxFive)), 201, "")
	b := expect(t, do(t, h, http.MethodPost, bindingsPath, binding("max-replicas-binding", "max-replicas", nil)), 201, "")
	if dig(b, "spec", "policyName") != "max-replicas" {
		t.Fatalf("binding: %v", b)
	}
	rec := applied(t, h, deploysPath, deploy("big", 6), 422)
	m := expect(t, rec, 422, metav1.StatusReasonInvalid)
	want := `deployments.apps "big" is forbidden: ValidatingAdmissionPolicy 'max-replicas' with binding 'max-replicas-binding' denied request: replicas must be no more than 5`
	if m["message"] != want {
		t.Fatalf("message: %v\nwant %s", m["message"], want)
	}
	expect(t, do(t, h, http.MethodPost, deploysPath, deploy("small", 3)), 201, "")
	// updates too
	p := do(t, h, http.MethodPatch, deploysPath+"/small", `{"spec":{"replicas":9}}`, "Content-Type", "application/merge-patch+json")
	expect(t, p, 422, metav1.StatusReasonInvalid)
	// deleting the binding lets it through
	expect(t, do(t, h, http.MethodDelete, bindingsPath+"/max-replicas-binding", nil), 200, "")
	applied(t, h, deploysPath, deploy("big", 6), 201)
}

func TestPolicyParams(t *testing.T) {
	_, h := policyServer(t)
	spec := map[string]any{
		"paramKind": map[string]any{"apiVersion": "v1", "kind": "ConfigMap"},
		"variables": []any{map[string]any{"name": "max", "expression": "int(params.data.max)"}},
		"validations": []any{map[string]any{"expression": "object.spec.replicas <= variables.max", "reason": "Forbidden",
			"messageExpression": "'replicas ' + string(object.spec.replicas) + ' over ' + params.data.max"}}}
	expect(t, do(t, h, http.MethodPost, policiesPath, policy("limit", spec)), 201, "")
	expect(t, do(t, h, http.MethodPost, bindingsPath, binding("limit", "limit", map[string]any{"paramRef": map[string]any{
		"name": "limits", "parameterNotFoundAction": "Deny"}})), 201, "")
	rec := applied(t, h, deploysPath, deploy("a", 1), 422)
	if msg := fmt.Sprint(decode(t, rec)["message"]); !strings.Contains(msg, "failed to configure binding: no params found for policy binding with `Deny` parameterNotFoundAction") {
		t.Fatalf("no params: %s", msg)
	}
	expect(t, do(t, h, http.MethodPost, configMapPath, map[string]any{"metadata": map[string]any{"name": "limits"},
		"data": map[string]any{"max": "2"}}), 201, "")
	m := expect(t, do(t, h, http.MethodPost, deploysPath, deploy("a", 3)), 403, metav1.StatusReasonForbidden)
	if !strings.Contains(fmt.Sprint(m["message"]), "denied request: replicas 3 over 2") {
		t.Fatalf("params: %v", m["message"])
	}
	expect(t, do(t, h, http.MethodPost, deploysPath, deploy("a", 2)), 201, "")
	// by selector: no params, and Allow lets it through
	expect(t, do(t, h, http.MethodDelete, bindingsPath+"/limit", nil), 200, "")
	expect(t, do(t, h, http.MethodPost, bindingsPath, binding("by-label", "limit", map[string]any{"paramRef": map[string]any{
		"selector": map[string]any{"matchLabels": map[string]any{"tier": "x"}}, "parameterNotFoundAction": "Allow"}})), 201, "")
	applied(t, h, deploysPath, deploy("b", 7), 201)
	expect(t, do(t, h, http.MethodPost, configMapPath, map[string]any{"metadata": map[string]any{"name": "x",
		"labels": map[string]any{"tier": "x"}}, "data": map[string]any{"max": "4"}}), 201, "")
	expect(t, do(t, h, http.MethodPost, deploysPath, deploy("b", 7)), 403, metav1.StatusReasonForbidden)
}

func TestPolicyCustomResourceParams(t *testing.T) {
	s, h := policyServer(t)
	syncing(t, s)
	plain := map[string]any{"type": "object", "properties": map[string]any{"max": map[string]any{"type": "integer"}}}
	expect(t, do(t, h, http.MethodPost, crdsPath, gizmoCRD(plain)), 201, "")
	waitFor(t, func() bool { return do(t, h, http.MethodGet, gizmosPath, nil).Code == 200 })
	expect(t, do(t, h, http.MethodPost, gizmosPath, gizmo("limits", map[string]any{"max": 1})), 201, "")
	spec := map[string]any{"paramKind": map[string]any{"apiVersion": "example.com/v1", "kind": "Gizmo"},
		"validations": []any{map[string]any{"expression": "object.spec.replicas <= params.spec.max"}}}
	expect(t, do(t, h, http.MethodPost, policiesPath, policy("gizmo-limit", spec)), 201, "")
	expect(t, do(t, h, http.MethodPost, bindingsPath, binding("gizmo-limit", "gizmo-limit", map[string]any{"paramRef": map[string]any{
		"name": "limits", "parameterNotFoundAction": "Deny"}})), 201, "")
	rec := applied(t, h, deploysPath, deploy("a", 2), 422)
	if msg := fmt.Sprint(decode(t, rec)["message"]); !strings.Contains(msg, "failed expression: object.spec.replicas <= params.spec.max") {
		t.Fatalf("custom params: %s", msg)
	}
}

func TestPolicyNamespaceSelector(t *testing.T) {
	_, h := policyServer(t)
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces", map[string]any{"metadata": map[string]any{"name": "prod",
		"labels": map[string]any{"env": "prod"}}}), 201, "")
	p := policy("prod-only", maxFive)
	p["spec"].(map[string]any)["matchConstraints"].(map[string]any)["namespaceSelector"] = map[string]any{"matchLabels": map[string]any{"env": "prod"}}
	expect(t, do(t, h, http.MethodPost, policiesPath, p), 201, "")
	expect(t, do(t, h, http.MethodPost, bindingsPath, binding("prod-only", "prod-only", nil)), 201, "")
	applied(t, h, "/apis/apps/v1/namespaces/prod/deployments", deploy("big", 6), 422)
	expect(t, do(t, h, http.MethodPost, deploysPath, deploy("big", 6)), 201, "")
}

func TestPolicyWarnAndAudit(t *testing.T) {
	_, h := policyServer(t)
	expect(t, do(t, h, http.MethodPost, policiesPath, policy("max-replicas", maxFive)), 201, "")
	expect(t, do(t, h, http.MethodPost, bindingsPath, binding("warn", "max-replicas", map[string]any{"validationActions": []any{"Warn", "Audit"}})), 201, "")
	want := "Validation failed for ValidatingAdmissionPolicy 'max-replicas' with binding 'warn': replicas must be no more than 5"
	var rec *httptest.ResponseRecorder
	waitFor(t, func() bool {
		rec = do(t, h, http.MethodPost, deploysPath+"?dryRun=All", deploy("big", 6))
		return strings.Contains(strings.Join(rec.Header().Values("Warning"), ";"), want)
	})
	expect(t, rec, 201, "")
}

func TestPolicyFailurePolicy(t *testing.T) {
	_, h := policyServer(t)
	broken := map[string]any{"validations": []any{map[string]any{"expression": "object.spec.nope == 1"}}}
	expect(t, do(t, h, http.MethodPost, policiesPath, policy("broken", broken)), 201, "")
	expect(t, do(t, h, http.MethodPost, bindingsPath, binding("broken", "broken", nil)), 201, "")
	rec := applied(t, h, deploysPath, deploy("a", 1), 422)
	if msg := fmt.Sprint(decode(t, rec)["message"]); !strings.Contains(msg, "no such key: nope") {
		t.Fatalf("fail: %s", msg)
	}
	p := expect(t, do(t, h, http.MethodGet, policiesPath+"/broken", nil), 200, "")
	p["spec"].(map[string]any)["failurePolicy"] = "Ignore"
	expect(t, do(t, h, http.MethodPut, policiesPath+"/broken", p), 200, "")
	applied(t, h, deploysPath, deploy("a", 1), 201)
	// a paramKind no server serves: a configuration error, ignored too
	unknown := map[string]any{"failurePolicy": "Fail", "paramKind": map[string]any{"apiVersion": "example.com/v1", "kind": "Nope"},
		"validations": []any{map[string]any{"expression": "true"}}}
	expect(t, do(t, h, http.MethodPost, policiesPath, policy("unknown", unknown)), 201, "")
	expect(t, do(t, h, http.MethodPost, bindingsPath, binding("unknown", "unknown", map[string]any{"paramRef": map[string]any{
		"name": "x", "parameterNotFoundAction": "Allow"}})), 201, "")
	rec = applied(t, h, deploysPath, deploy("b", 1), 422)
	if msg := fmt.Sprint(decode(t, rec)["message"]); !strings.Contains(msg, "failed to configure binding: paramKind kind `&ParamKind{APIVersion:example.com/v1,Kind:Nope,}` not known") {
		t.Fatalf("unknown kind: %s", msg)
	}
}

func TestPolicyMatchConditionsAndMissingPolicy(t *testing.T) {
	_, h := policyServer(t)
	// a binding of no policy does nothing
	expect(t, do(t, h, http.MethodPost, bindingsPath, binding("orphan", "nope", nil)), 201, "")
	expect(t, do(t, h, http.MethodPost, deploysPath, deploy("a", 9)), 201, "")
	spec := map[string]any{"validations": maxFive["validations"],
		"matchConditions": []any{map[string]any{"name": "not-skipped", "expression": "object.metadata.name != 'skip'"}}}
	expect(t, do(t, h, http.MethodPost, policiesPath, policy("conditional", spec)), 201, "")
	b := binding("conditional", "conditional", map[string]any{"matchResources": map[string]any{
		"objectSelector": map[string]any{"matchExpressions": []any{map[string]any{"key": "exempt", "operator": "DoesNotExist"}}}}})
	expect(t, do(t, h, http.MethodPost, bindingsPath, b), 201, "")
	applied(t, h, deploysPath, deploy("big", 9), 422)
	expect(t, do(t, h, http.MethodPost, deploysPath, deploy("skip", 9)), 201, "")
}

func TestPolicyValidation(t *testing.T) {
	_, h := testServer(t)
	for _, c := range []struct {
		name string
		obj  map[string]any
		want string
	}{
		{"compile", policy("p", map[string]any{"validations": []any{map[string]any{"expression": "object.spec.replicas <"}}}),
			"spec.validations[0].expression: Invalid value: \"object.spec.replicas <\": compilation failed"},
		{"type", policy("p", map[string]any{"validations": []any{map[string]any{"expression": "'x'"}}}),
			"spec.validations[0].expression"},
		{"messageExpression", policy("p", map[string]any{"validations": []any{map[string]any{"expression": "true", "messageExpression": "1"}}}),
			"spec.validations[0].messageExpression"},
		{"params without paramKind", policy("p", map[string]any{"validations": []any{map[string]any{"expression": "params.x == 1"}}}),
			"undeclared reference to 'params'"},
		{"variable", policy("p", map[string]any{"variables": []any{map[string]any{"name": "1x", "expression": "1"}},
			"validations": []any{map[string]any{"expression": "true"}}}), "name is not a valid CEL identifier"},
		{"nothing to check", policy("p", nil), "spec.validations: Required value: validations or auditAnnotations must contain at least one item"},
		{"failurePolicy", policy("p", map[string]any{"failurePolicy": "Maybe", "validations": maxFive["validations"]}),
			"spec.failurePolicy: Unsupported value: \"Maybe\""},
		{"no match", map[string]any{"apiVersion": "admissionregistration.k8s.io/v1", "kind": "ValidatingAdmissionPolicy",
			"metadata": map[string]any{"name": "p"}, "spec": maxFive}, "spec.matchConstraints: Required value"},
		{"rule", policy("p", map[string]any{"validations": maxFive["validations"], "matchConstraints": map[string]any{
			"resourceRules": []any{map[string]any{"operations": []any{"PATCH"}}}}}), "spec.matchConstraints.resourceRules[0].apiGroups: Required value"},
		{"reason", policy("p", map[string]any{"validations": []any{map[string]any{"expression": "true", "reason": "Nope"}}}),
			"spec.validations[0].reason: Unsupported value: \"Nope\""},
		{"paramKind", policy("p", map[string]any{"paramKind": map[string]any{"apiVersion": "/"}, "validations": maxFive["validations"]}),
			"spec.paramKind.kind: Required value"},
		{"actions", binding("b", "p", map[string]any{"validationActions": []any{}}),
			"spec.validationActions: Required value: at least one validation action is required"},
		{"deny and warn", binding("b", "p", map[string]any{"validationActions": []any{"Deny", "Warn", "Warn"}}),
			"must not contain both Deny and Warn"},
		{"paramRef", binding("b", "p", map[string]any{"paramRef": map[string]any{"name": "x", "selector": map[string]any{}}}),
			"name and selector are mutually exclusive"},
		{"paramRef action", binding("b", "p", map[string]any{"paramRef": map[string]any{"name": "x"}}),
			"spec.paramRef.parameterNotFoundAction: Required value"},
		{"policyName", binding("b", "", nil), "spec.policyName: Required value"},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := policiesPath
			if c.obj["kind"] == "ValidatingAdmissionPolicyBinding" {
				path = bindingsPath
			}
			m := expect(t, do(t, h, http.MethodPost, path, c.obj), 422, metav1.StatusReasonInvalid)
			if msg := fmt.Sprint(m["message"]); !strings.Contains(msg, c.want) {
				t.Fatalf("%s\nwant %q", msg, c.want)
			}
		})
	}
}

func TestPolicyTables(t *testing.T) {
	_, h := testServer(t)
	expect(t, do(t, h, http.MethodPost, policiesPath, policy("p", map[string]any{"validations": maxFive["validations"],
		"paramKind": map[string]any{"apiVersion": "v1", "kind": "ConfigMap"}})), 201, "")
	expect(t, do(t, h, http.MethodPost, bindingsPath, binding("b", "p", map[string]any{"paramRef": map[string]any{
		"name": "x", "parameterNotFoundAction": "Allow"}})), 201, "")
	table := "application/json;as=Table;v=v1;g=meta.k8s.io"
	if body := do(t, h, http.MethodGet, policiesPath, nil, "Accept", table).Body.String(); !strings.Contains(body, `"cells":["p",1,"v1/ConfigMap"`) {
		t.Fatalf("policies: %s", body)
	}
	if body := do(t, h, http.MethodGet, bindingsPath, nil, "Accept", table).Body.String(); !strings.Contains(body, `"cells":["b","p","*/x"`) {
		t.Fatalf("bindings: %s", body)
	}
	p := expect(t, do(t, h, http.MethodGet, policiesPath+"/p", nil), 200, "")
	if dig(p, "spec", "failurePolicy") != "Fail" || dig(p, "spec", "matchConstraints", "matchPolicy") != "Equivalent" {
		t.Fatalf("defaults: %v", p["spec"])
	}
}
