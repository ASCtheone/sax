package apiserver

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	mutatingPoliciesPath = "/apis/admissionregistration.k8s.io/v1/mutatingadmissionpolicies"
	mutatingBindingsPath = "/apis/admissionregistration.k8s.io/v1/mutatingadmissionpolicybindings"
)

// mutatingPolicy is a MutatingAdmissionPolicy on deployments' creates
// and updates, with mutations and spec's other fields.
func mutatingPolicy(name string, spec map[string]any, mutations ...map[string]any) map[string]any {
	full := map[string]any{"reinvocationPolicy": "Never", "mutations": mutations,
		"matchConstraints": map[string]any{"resourceRules": []any{map[string]any{
			"apiGroups": []any{"apps"}, "apiVersions": []any{"v1"}, "operations": []any{"CREATE", "UPDATE"}, "resources": []any{"deployments"}}}}}
	for k, v := range spec {
		full[k] = v
	}
	return map[string]any{"apiVersion": "admissionregistration.k8s.io/v1", "kind": "MutatingAdmissionPolicy",
		"metadata": map[string]any{"name": name}, "spec": full}
}

func mutatingBinding(name, policy string, spec map[string]any) map[string]any {
	full := map[string]any{"policyName": policy}
	for k, v := range spec {
		full[k] = v
	}
	return map[string]any{"apiVersion": "admissionregistration.k8s.io/v1", "kind": "MutatingAdmissionPolicyBinding",
		"metadata": map[string]any{"name": name}, "spec": full}
}

func applyConfig(expr string) map[string]any {
	return map[string]any{"patchType": "ApplyConfiguration", "applyConfiguration": map[string]any{"expression": expr}}
}

func jsonPatchMutation(expr string) map[string]any {
	return map[string]any{"patchType": "JSONPatch", "jsonPatch": map[string]any{"expression": expr}}
}

// mutated waits until a dry-run create of deploy d is mutated as ok says.
func mutated(t *testing.T, h http.Handler, d map[string]any, ok func(map[string]any) bool) map[string]any {
	t.Helper()
	var m map[string]any
	waitFor(t, func() bool {
		rec := do(t, h, http.MethodPost, deploysPath+"?dryRun=All", d)
		if rec.Code != 201 {
			return false
		}
		m = decode(t, rec)
		return ok(m)
	})
	return m
}

func TestMutatingPolicyApplyConfiguration(t *testing.T) {
	_, h := policyServer(t)
	expect(t, do(t, h, http.MethodPost, mutatingPoliciesPath, mutatingPolicy("replicas", nil,
		applyConfig(`Object{spec: Object.spec{replicas: 1337}}`),
		applyConfig(`Object{metadata: Object.metadata{annotations: {"mutated-by": "admission-policy"}}}`))), 201, "")
	expect(t, do(t, h, http.MethodPost, mutatingBindingsPath, mutatingBinding("replicas-binding", "replicas", nil)), 201, "")
	m := mutated(t, h, deploy("d", 1), func(m map[string]any) bool { return dig(m, "spec", "replicas") == float64(1337) })
	if dig(m, "metadata", "annotations", "mutated-by") != "admission-policy" {
		t.Fatalf("annotations: %v", dig(m, "metadata"))
	}
	// defaults still hold after the mutation
	if dig(m, "spec", "strategy", "type") != "RollingUpdate" {
		t.Fatalf("strategy: %v", dig(m, "spec", "strategy"))
	}
	// updates too
	expect(t, do(t, h, http.MethodPost, deploysPath, deploy("e", 1)), 201, "")
	got := expect(t, do(t, h, http.MethodPatch, deploysPath+"/e", `{"spec":{"replicas":2}}`, "Content-Type", "application/merge-patch+json"), 200, "")
	if dig(got, "spec", "replicas") != float64(1337) {
		t.Fatalf("update: %v", dig(got, "spec"))
	}
}

func TestMutatingPolicyJSONPatchParamsAndConditions(t *testing.T) {
	_, h := policyServer(t)
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps",
		map[string]any{"metadata": map[string]any{"name": "params"}, "data": map[string]any{"team": "blue"}}), 201, "")
	spec := map[string]any{
		"paramKind":       map[string]any{"apiVersion": "v1", "kind": "ConfigMap"},
		"matchConditions": []any{map[string]any{"name": "not-skipped", "expression": `!has(object.metadata.labels) || !("skip" in object.metadata.labels)`}},
		"variables":       []any{map[string]any{"name": "team", "expression": "params.data.team"}},
	}
	expect(t, do(t, h, http.MethodPost, mutatingPoliciesPath, mutatingPolicy("team", spec, jsonPatchMutation(
		`[JSONPatch{op: "add", path: "/metadata/annotations", value: {"team": variables.team}}]`))), 201, "")
	expect(t, do(t, h, http.MethodPost, mutatingBindingsPath, mutatingBinding("team-binding", "team",
		map[string]any{"paramRef": map[string]any{"name": "params", "namespace": "default", "parameterNotFoundAction": "Deny"}})), 201, "")
	mutated(t, h, deploy("d", 1), func(m map[string]any) bool { return dig(m, "metadata", "annotations", "team") == "blue" })
	skipped := deploy("s", 1)
	skipped["metadata"].(map[string]any)["labels"] = map[string]any{"skip": "yes"}
	m := expect(t, do(t, h, http.MethodPost, deploysPath+"?dryRun=All", skipped), 201, "")
	if dig(m, "metadata", "annotations") != nil {
		t.Fatalf("a skipped object was mutated: %v", dig(m, "metadata"))
	}
}

func TestMutatingPolicyReinvocationAndFailure(t *testing.T) {
	_, h := policyServer(t)
	// a (IfNeeded) copies the label b sets into an annotation: it sees
	// b's change only when it runs again
	expect(t, do(t, h, http.MethodPost, mutatingPoliciesPath, mutatingPolicy("a", map[string]any{"reinvocationPolicy": "IfNeeded"},
		applyConfig(`has(object.metadata.labels) && "tier" in object.metadata.labels ? Object{metadata: Object.metadata{annotations: {"tier": object.metadata.labels["tier"]}}} : Object{}`))), 201, "")
	expect(t, do(t, h, http.MethodPost, mutatingPoliciesPath, mutatingPolicy("b", nil,
		applyConfig(`Object{metadata: Object.metadata{labels: {"tier": "gold"}}}`))), 201, "")
	expect(t, do(t, h, http.MethodPost, mutatingBindingsPath, mutatingBinding("a", "a", nil)), 201, "")
	expect(t, do(t, h, http.MethodPost, mutatingBindingsPath, mutatingBinding("b", "b", nil)), 201, "")
	mutated(t, h, deploy("d", 1), func(m map[string]any) bool { return dig(m, "metadata", "annotations", "tier") == "gold" })

	// a failing mutation refuses the write, unless the policy ignores failures
	expect(t, do(t, h, http.MethodPost, mutatingPoliciesPath, mutatingPolicy("c", nil,
		jsonPatchMutation(`[JSONPatch{op: "test", path: "/spec/nope/x", value: 1}, JSONPatch{op: "remove", path: "/spec/nope"}]`))), 201, "")
	expect(t, do(t, h, http.MethodPost, mutatingBindingsPath, mutatingBinding("c", "c", nil)), 201, "")
	rec := applied(t, h, deploysPath, deploy("x", 1), 403)
	if msg := fmt.Sprint(decode(t, rec)["message"]); !strings.Contains(msg, "policy 'c' with binding 'c' denied request") {
		t.Fatalf("refusal: %s", msg)
	}
	expect(t, do(t, h, http.MethodPatch, mutatingPoliciesPath+"/c", `{"spec":{"failurePolicy":"Ignore"}}`, "Content-Type", "application/merge-patch+json"), 200, "")
	applied(t, h, deploysPath, deploy("x", 1), 201)
}

func TestPatchEnv(t *testing.T) {
	s, _ := testServer(t)
	res := s.lookup(admissionGV, "mutatingadmissionpolicies")
	env := patchEnv{res: res, types: typeConverterOf(res)}
	if _, err := env.New(res.gvk); err != nil || !env.Recognizes(res.gvk) || env.Recognizes(admissionGV.WithKind("X")) {
		t.Fatalf("new %v", err)
	}
	if _, err := env.New(admissionGV.WithKind("X")); err == nil {
		t.Fatal("made another kind")
	}
	if env.GetObjectDefaulter() != nil || env.GetObjectConvertor() != nil || env.GetEquivalentResourceMapper() == nil {
		t.Fatal("interfaces")
	}
}

func TestMutatingPolicyValidation(t *testing.T) {
	_, h := policyServer(t)
	for name, tc := range map[string]struct {
		obj   map[string]any
		field string
	}{
		"no mutations":  {mutatingPolicy("p", nil), "spec.mutations"},
		"bad patchType": {mutatingPolicy("p", nil, map[string]any{"patchType": "Merge"}), "spec.mutations[0].patchType"},
		"no apply":      {mutatingPolicy("p", nil, map[string]any{"patchType": "ApplyConfiguration"}), "spec.mutations[0].applyConfiguration"},
		"both":          {mutatingPolicy("p", nil, map[string]any{"patchType": "JSONPatch", "jsonPatch": map[string]any{"expression": "[]"}, "applyConfiguration": map[string]any{"expression": "Object{}"}}), "spec.mutations[0].applyConfiguration"},
		"bad cel":       {mutatingPolicy("p", nil, applyConfig("Object{")), "spec.mutations[0].applyConfiguration.expression"},
		"wrong type":    {mutatingPolicy("p", nil, jsonPatchMutation("Object{}")), "spec.mutations[0].jsonPatch.expression"},
		"reinvocation":  {mutatingPolicy("p", map[string]any{"reinvocationPolicy": "Always"}, applyConfig("Object{}")), "spec.reinvocationPolicy"},
		"failure":       {mutatingPolicy("p", map[string]any{"failurePolicy": "Maybe"}, applyConfig("Object{}")), "spec.failurePolicy"},
		"no match":      {mutatingPolicy("p", map[string]any{"matchConstraints": nil}, applyConfig("Object{}")), "spec.matchConstraints"},
		"param kind":    {mutatingPolicy("p", map[string]any{"paramKind": map[string]any{"apiVersion": "v1"}}, applyConfig("Object{}")), "spec.paramKind.kind"},
		"var":           {mutatingPolicy("p", map[string]any{"variables": []any{map[string]any{"name": "a b", "expression": "1"}}}, applyConfig("Object{}")), "spec.variables[0].name"},
		"condition":     {mutatingPolicy("p", map[string]any{"matchConditions": []any{map[string]any{"name": "c", "expression": "1 +"}}}, applyConfig("Object{}")), "spec.matchConditions[0].expression"},
		"binding":       {mutatingBinding("b", "", nil), "spec.policyName"},
	} {
		t.Run(name, func(t *testing.T) {
			path := mutatingPoliciesPath
			if tc.obj["kind"] == "MutatingAdmissionPolicyBinding" {
				path = mutatingBindingsPath
			}
			m := expect(t, do(t, h, http.MethodPost, path, tc.obj), 422, metav1.StatusReasonInvalid)
			if !strings.Contains(fmt.Sprint(dig(m, "details", "causes")), tc.field) {
				t.Fatalf("want %s in %v", tc.field, dig(m, "details", "causes"))
			}
		})
	}
	// defaults
	got := expect(t, do(t, h, http.MethodPost, mutatingPoliciesPath, mutatingPolicy("ok", nil, applyConfig("Object{}"))), 201, "")
	if dig(got, "spec", "failurePolicy") != "Fail" || dig(got, "spec", "matchConstraints", "matchPolicy") != "Equivalent" {
		t.Fatalf("defaults: %v", got["spec"])
	}
	// tables
	tbl := expect(t, do(t, h, http.MethodGet, mutatingPoliciesPath, nil, "Accept", tableAccept), 200, "")
	if cells := tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any); cells[1] != float64(1) || cells[2] != "<unset>" {
		t.Fatalf("cells %v", cells)
	}
	expect(t, do(t, h, http.MethodPost, mutatingBindingsPath, mutatingBinding("ok", "ok", map[string]any{"paramRef": map[string]any{"name": "p", "parameterNotFoundAction": "Allow"}})), 201, "")
	tbl = expect(t, do(t, h, http.MethodGet, mutatingBindingsPath, nil, "Accept", tableAccept), 200, "")
	if cells := tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any); cells[1] != "ok" || cells[2] != "*/p" {
		t.Fatalf("binding cells %v", cells)
	}
}
