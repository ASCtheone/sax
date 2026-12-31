package apiserver

import "testing"

func TestStorageVersionMigrations(t *testing.T) {
	_, h := testServer(t)
	cond := `{"type":"TestCondition","status":"True","reason":"TestReason","message":"m","lastTransitionTime":"2026-01-01T00:00:00Z"}`
	runKind(t, h, kindCase{
		path:  "/apis/storagemigration.k8s.io/v1/storageversionmigrations",
		obj:   map[string]any{"spec": map[string]any{"resource": map[string]any{"group": "", "resource": "foo"}}},
		cells: []string{"foo"},
		invalid: map[string]map[string]any{
			"no resource": {"spec": map[string]any{"resource": map[string]any{"group": "apps"}}},
		},
		update:   `{"metadata":{"labels":{"a":"b"}}}`,
		refused:  `{"spec":{"resource":{"resource":"bar"}}}`,
		status:   `{"status":{"conditions":[` + cond + `]}}`,
		statusAt: []string{"status", "conditions"},
		want:     []any{map[string]any{"type": "TestCondition", "status": "True", "reason": "TestReason", "message": "m", "lastTransitionTime": "2026-01-01T00:00:00Z"}},
	})
}
