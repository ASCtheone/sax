package apiserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// gizmoCRD is gizmos.example.com, its spec schema given.
func gizmoCRD(spec map[string]any) map[string]any {
	return map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
		"metadata": map[string]any{"name": "gizmos.example.com"},
		"spec": map[string]any{"group": "example.com", "scope": "Namespaced",
			"names": map[string]any{"plural": "gizmos", "kind": "Gizmo"},
			"versions": []any{map[string]any{"name": "v1", "served": true, "storage": true,
				"schema": map[string]any{"openAPIV3Schema": map[string]any{"type": "object",
					"properties": map[string]any{"spec": spec}}}}}}}
}

func gizmo(name string, spec map[string]any) map[string]any {
	return map[string]any{"apiVersion": "example.com/v1", "kind": "Gizmo", "metadata": map[string]any{"name": name}, "spec": spec}
}

const gizmosPath = "/apis/example.com/v1/namespaces/default/gizmos"

// ruledSpec is a spec with rules: a plain one, one with a
// messageExpression, a transition rule, and one with a reason and a
// fieldPath.
func ruledSpec() map[string]any {
	return map[string]any{"type": "object",
		"properties": map[string]any{
			"replicas": map[string]any{"type": "integer"},
			"max":      map[string]any{"type": "integer"},
			"mode": map[string]any{"type": "string", "x-kubernetes-validations": []any{
				map[string]any{"rule": "self == oldSelf", "message": "mode is immutable"}}},
			"name": map[string]any{"type": "string", "maxLength": 64},
		},
		"x-kubernetes-validations": []any{
			map[string]any{"rule": "!has(self.max) || self.replicas <= self.max", "message": "replicas over max"},
			map[string]any{"rule": "self.replicas >= 0",
				"messageExpression": "'replicas of ' + self.name + ' must be >= 0'"},
			map[string]any{"rule": "!has(self.name) || self.name != 'bad'", "reason": "FieldValueForbidden", "fieldPath": ".name",
				"message": "bad is forbidden"},
		}}
}

func TestCRDRules(t *testing.T) {
	s, h := testServer(t)
	syncing(t, s)
	expect(t, do(t, h, http.MethodPost, crdsPath, gizmoCRD(ruledSpec())), 201, "")
	expect(t, do(t, h, http.MethodPost, gizmosPath, gizmo("ok", map[string]any{"replicas": 2, "max": 3, "mode": "a"})), 201, "")
	for _, c := range []struct {
		spec map[string]any
		want string
	}{
		{map[string]any{"replicas": 4, "max": 3}, "spec: Invalid value: replicas over max"},
		{map[string]any{"replicas": -1, "name": "x"}, "spec: Invalid value: replicas of x must be >= 0"},
		{map[string]any{"replicas": 1, "name": "bad"}, "spec.name: Forbidden: bad is forbidden"},
	} {
		bad := expect(t, do(t, h, http.MethodPost, gizmosPath, gizmo("bad", c.spec)), 422, metav1.StatusReasonInvalid)
		if msg := fmt.Sprint(bad["message"]); !strings.Contains(msg, c.want) {
			t.Fatalf("%v: %s, want %q", c.spec, msg, c.want)
		}
	}
	// a transition rule: checked on update only
	p := do(t, h, http.MethodPatch, gizmosPath+"/ok", `{"spec":{"mode":"b"}}`, "Content-Type", "application/merge-patch+json")
	if msg := fmt.Sprint(expect(t, p, 422, metav1.StatusReasonInvalid)["message"]); !strings.Contains(msg, "spec.mode: Invalid value: \"b\": mode is immutable") {
		t.Fatalf("transition: %s", msg)
	}
	expect(t, do(t, h, http.MethodPatch, gizmosPath+"/ok", `{"spec":{"replicas":3}}`, "Content-Type", "application/merge-patch+json"), 200, "")
}

// TestCRDRulesRatchet: an object made valid under an older schema keeps
// being writable where its invalid parts don't change.
func TestCRDRulesRatchet(t *testing.T) {
	s, h := testServer(t)
	syncing(t, s)
	plain := map[string]any{"type": "object", "properties": map[string]any{
		"name": map[string]any{"type": "string"}, "other": map[string]any{"type": "string"}}}
	crd := expect(t, do(t, h, http.MethodPost, crdsPath, gizmoCRD(plain)), 201, "")
	expect(t, do(t, h, http.MethodPost, gizmosPath, gizmo("old", map[string]any{"name": "toolong"})), 201, "")
	ruled := map[string]any{"type": "object", "properties": map[string]any{
		"name": map[string]any{"type": "string", "maxLength": 10,
			"x-kubernetes-validations": []any{map[string]any{"rule": "self.size() < 5", "message": "name too long"}}},
		"other": map[string]any{"type": "string", "maxLength": 3}}}
	crd["spec"] = gizmoCRD(ruled)["spec"]
	expect(t, do(t, h, http.MethodPut, crdsPath+"/gizmos.example.com", crd), 200, "")
	waitFor(t, func() bool {
		r := do(t, h, http.MethodPost, gizmosPath+"?dryRun=All", gizmo("probe", map[string]any{"name": "toolong"}))
		return r.Code == 422
	})
	expect(t, do(t, h, http.MethodPatch, gizmosPath+"/old", `{"spec":{"other":"x"}}`, "Content-Type", "application/merge-patch+json"), 200, "")
	bad := do(t, h, http.MethodPatch, gizmosPath+"/old", `{"spec":{"name":"longer!"}}`, "Content-Type", "application/merge-patch+json")
	if msg := fmt.Sprint(expect(t, bad, 422, metav1.StatusReasonInvalid)["message"]); !strings.Contains(msg, "name too long") {
		t.Fatalf("changed: %s", msg)
	}
	// the schema's own checks ratchet too
	bad = do(t, h, http.MethodPatch, gizmosPath+"/old", `{"spec":{"other":"toolong"}}`, "Content-Type", "application/merge-patch+json")
	expect(t, bad, 422, metav1.StatusReasonInvalid)
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out")
}

func TestCRDRulesRefused(t *testing.T) {
	_, h := testServer(t)
	str := map[string]any{"type": "string"}
	list := map[string]any{"type": "array", "items": str}
	for _, c := range []struct {
		name string
		spec map[string]any
		want string
	}{
		{"compile", map[string]any{"type": "object", "properties": map[string]any{"a": str},
			"x-kubernetes-validations": []any{map[string]any{"rule": "self.nope > 1"}}},
			"spec.versions[0].schema.openAPIV3Schema.properties[spec].x-kubernetes-validations[0].rule: Invalid value: {\"rule\":\"self.nope \\u003e 1\"}: compilation failed: ERROR: <input>:1:5: undefined field 'nope'"},
		{"type", map[string]any{"type": "object", "properties": map[string]any{"a": str},
			"x-kubernetes-validations": []any{map[string]any{"rule": "self.a"}}},
			"x-kubernetes-validations[0].rule: Invalid value: {\"rule\":\"self.a\"}: cel expression must evaluate to a bool"},
		{"messageExpression", map[string]any{"type": "object", "properties": map[string]any{"a": str},
			"x-kubernetes-validations": []any{map[string]any{"rule": "true", "messageExpression": "self.zip"}}},
			"x-kubernetes-validations[0].messageExpression: Invalid value: {\"rule\":\"true\",\"messageExpression\":\"self.zip\"}: messageExpression compilation failed"},
		{"cost", map[string]any{"type": "object", "properties": map[string]any{"l": list},
			"x-kubernetes-validations": []any{map[string]any{"rule": "self.l.all(x, self.l.all(y, x == y))"}}},
			"x-kubernetes-validations[0].rule: Forbidden: estimated rule cost exceeds budget by factor of"},
		{"oldSelf in a list", map[string]any{"type": "object", "properties": map[string]any{"l": map[string]any{
			"type": "array", "maxItems": 3, "items": map[string]any{"type": "string", "maxLength": 3,
				"x-kubernetes-validations": []any{map[string]any{"rule": "self == oldSelf"}}}}}},
			"oldSelf cannot be used on the uncorrelatable portion of the schema within spec.versions[0].schema.openAPIV3Schema.properties[spec].properties[l]"},
		{"optionalOldSelf", map[string]any{"type": "object", "properties": map[string]any{"a": str},
			"x-kubernetes-validations": []any{map[string]any{"rule": "true", "optionalOldSelf": true}}},
			"optionalOldSelf: Invalid value: true: may not be set if oldSelf is not used in rule"},
		{"empty rule", map[string]any{"type": "object",
			"x-kubernetes-validations": []any{map[string]any{"rule": " "}}},
			"x-kubernetes-validations[0].rule: Required value: rule is not specified"},
		{"reason", map[string]any{"type": "object",
			"x-kubernetes-validations": []any{map[string]any{"rule": "true", "reason": "Nope"}}},
			"x-kubernetes-validations[0].reason: Unsupported value: \"Nope\""},
		{"fieldPath", map[string]any{"type": "object", "properties": map[string]any{"a": str},
			"x-kubernetes-validations": []any{map[string]any{"rule": "true", "fieldPath": ".b"}}},
			"x-kubernetes-validations[0].fieldPath: Invalid value: \".b\": must be a valid path"},
		{"message", map[string]any{"type": "object",
			"x-kubernetes-validations": []any{map[string]any{"rule": "true", "message": "a\nb"}}},
			"x-kubernetes-validations[0].message: Invalid value: \"a\\nb\": must not contain line breaks"},
	} {
		t.Run(c.name, func(t *testing.T) {
			bad := expect(t, do(t, h, http.MethodPost, crdsPath, gizmoCRD(c.spec)), 422, metav1.StatusReasonInvalid)
			if msg := fmt.Sprint(bad["message"]); !strings.Contains(msg, c.want) {
				t.Fatalf("%s\nwant %q", msg, c.want)
			}
		})
	}
}

// TestCRDRulesTotalCost: rules each under the limit, together over the
// CRD's, are refused, the most expensive named.
func TestCRDRulesTotalCost(t *testing.T) {
	_, h := testServer(t)
	props := map[string]any{}
	for i := range 12 {
		props[fmt.Sprintf("p%d", i)] = map[string]any{"type": "array", "maxItems": 3000,
			"items":                    map[string]any{"type": "string", "maxLength": 10},
			"x-kubernetes-validations": []any{map[string]any{"rule": "self.all(x, self.exists(y, x == y))"}}}
	}
	bad := expect(t, do(t, h, http.MethodPost, crdsPath, gizmoCRD(map[string]any{"type": "object", "properties": props})), 422, metav1.StatusReasonInvalid)
	msg := fmt.Sprint(bad["message"])
	if !strings.Contains(msg, "x-kubernetes-validations estimated rule cost total for entire OpenAPIv3 schema exceeds budget by factor of") ||
		!strings.Contains(msg, "contributed to estimated rule cost total exceeding cost limit for entire OpenAPIv3 schema") {
		t.Fatalf("total: %s", msg)
	}
}

// TestCRDRulesUnchanged: an update keeps a version whose schema is
// unchanged even if its rules cost too much now, as Kubernetes does.
func TestCRDRulesUnchanged(t *testing.T) {
	list := map[string]any{"type": "array", "maxItems": 1500, "items": map[string]any{"type": "string", "maxLength": 10}}
	spec := map[string]any{"type": "object", "properties": map[string]any{"l": list},
		"x-kubernetes-validations": []any{map[string]any{"rule": "self.l.all(x, self.l.all(y, x == y))"}}}
	var crd apiextensionsv1.CustomResourceDefinition
	if err := json.Unmarshal(mustJSON(gizmoCRD(spec)), &crd); err != nil {
		t.Fatal(err)
	}
	if errs := validateCRDRules(&crd, nil); len(errs) == 0 {
		t.Fatal("a new expensive rule passed")
	}
	if errs := validateCRDRules(&crd, crd.DeepCopy()); len(errs) != 0 {
		t.Fatalf("unchanged: %v", errs)
	}
	if errs := validateCRDRules(nil, nil); len(errs) != 0 {
		t.Fatal(errs)
	}
}
