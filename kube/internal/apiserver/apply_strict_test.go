package apiserver

import (
	"net/http"
	"strings"
	"testing"
)

// fieldValidation on a custom resource's apply reports what Kubernetes
// does: fields the schema doesn't declare (in metadata too) and a YAML
// patch's duplicate keys.
func TestApplyCustomResourceFieldValidation(t *testing.T) {
	s, h := testServer(t)
	syncing(t, s)
	expect(t, do(t, h, http.MethodPost, crdsPath, widgetCRD()), 201, "")
	base := "/apis/example.com/v1/namespaces/default/widgets/w?fieldManager=a&fieldValidation="
	head := "apiVersion: example.com/v1\nkind: Widget\nmetadata:\n  name: w\n"
	for name, tc := range map[string]struct {
		fv, body, want string
		code           int
	}{
		"unknown":        {"Strict", head + "unknownField: x\nspec:\n  replicas: 1\n", `.unknownField: field not declared in schema`, 400},
		"unknown meta":   {"Strict", head + "  unknownMeta: x\nspec:\n  replicas: 1\n", `.metadata.unknownMeta: field not declared in schema`, 400},
		"duplicate":      {"Strict", head + "spec:\n  replicas: 1\n  replicas: 2\n", `line 7: key \"replicas\" already set in map`, 400},
		"duplicate warn": {"Warn", head + "spec:\n  selector: a\n  selector: b\n", "", 201},
		"unknown ignore": {"Ignore", head + "unknownField: x\nspec:\n  replicas: 1\n", "", 200},
	} {
		t.Run(name, func(t *testing.T) {
			rec := do(t, h, http.MethodPatch, base+tc.fv, tc.body, "Content-Type", applyYAML)
			if tc.code == 201 && rec.Code == 200 || tc.code == 200 && rec.Code == 201 {
				rec.Code = tc.code // created or not, depending on the order
			}
			if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("%d %s, want %d with %s", rec.Code, rec.Body, tc.code, tc.want)
			}
			if tc.fv == "Warn" && !strings.Contains(strings.Join(rec.Header().Values("Warning"), " "), `already set in map`) {
				t.Fatalf("no warning: %v", rec.Header())
			}
		})
	}
}
