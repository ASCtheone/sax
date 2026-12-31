package apiserver

import (
	"net/http"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// csiPV is a CSI volume, as sig-storage's "PersistentVolumes CSI
// Conformance" tests make: sax k stores it (a CSI driver, not sax k,
// would mount it).
func csiPV(name string, csi map[string]any) map[string]any {
	m := pv(name, map[string]any{"hostPath": nil, "csi": csi, "storageClassName": "e2e"})
	m["metadata"].(map[string]any)["labels"] = map[string]any{"e2e-pv-pool": "csi"}
	return m
}

func TestCSIPersistentVolumes(t *testing.T) {
	_, h := testServer(t)
	m := expect(t, do(t, h, http.MethodPost, pvPath, csiPV("csi", map[string]any{"driver": "e2e-driver-1.example.com", "volumeHandle": "h"})), 201, "")
	if dig(m, "spec", "csi", "driver") != "e2e-driver-1.example.com" {
		t.Fatalf("csi %v", m)
	}
	for name, csi := range map[string]map[string]any{
		"no driver":   {"volumeHandle": "h"},
		"no handle":   {"driver": "d.example.com"},
		"bad driver":  {"driver": "not a driver", "volumeHandle": "h"},
		"long driver": {"driver": "a234567890123456789012345678901234567890123456789012345678901234.example.com", "volumeHandle": "h"},
	} {
		if rec := do(t, h, http.MethodPost, pvPath, csiPV("bad", csi)); rec.Code != 422 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	// a volume has one source
	both := csiPV("both", map[string]any{"driver": "d.example.com", "volumeHandle": "h"})
	both["spec"].(map[string]any)["hostPath"] = map[string]any{"path": "/x"}
	expect(t, do(t, h, http.MethodPost, pvPath, both), 422, metav1.StatusReasonInvalid)
	// the source is fixed
	expect(t, do(t, h, http.MethodPatch, pvPath+"/csi", `{"spec":{"csi":{"volumeHandle":"other"}}}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
}

// TestPVStatusWalkthrough is "should apply changes to a pv/pvc status"
// and "should run through the lifecycle of a PV and a PVC".
func TestPVStatusWalkthrough(t *testing.T) {
	_, h := testServer(t)
	expect(t, do(t, h, http.MethodPost, pvPath, csiPV("csi", map[string]any{"driver": "d.example.com", "volumeHandle": "h"})), 201, "")
	expect(t, do(t, h, http.MethodPost, pvcPath, pvc("claim", map[string]any{"storageClassName": "e2e"})), 201, "")

	m := expect(t, do(t, h, http.MethodGet, pvcPath+"/claim/status", nil), 200, "")
	if dig(m, "status", "phase") != "Pending" {
		t.Fatalf("claim status %v", m)
	}
	m = expect(t, do(t, h, http.MethodGet, pvPath+"/csi/status", nil), 200, "")
	if dig(m, "status", "phase") != "Pending" {
		t.Fatalf("volume status %v", m)
	}
	m = expect(t, do(t, h, http.MethodPatch, pvcPath+"/claim/status",
		`{"status":{"conditions":[{"type":"StatusPatched","status":"True","reason":"E2E patchedStatus","message":"Set from e2e test"}]}}`, "Content-Type", mergePatch), 200, "")
	if c := dig(m, "status", "conditions").([]any); len(c) != 1 || c[0].(map[string]any)["reason"] != "E2E patchedStatus" {
		t.Fatalf("claim conditions %v", c)
	}
	m = expect(t, do(t, h, http.MethodPatch, pvPath+"/csi/status", `{"status":{"message":"StatusPatched","reason":"E2E patchStatus"}}`, "Content-Type", mergePatch), 200, "")
	if dig(m, "status", "reason") != "E2E patchStatus" || dig(m, "status", "message") != "StatusPatched" {
		t.Fatalf("volume status %v", m)
	}
	m["status"].(map[string]any)["reason"] = "E2E updateStatus"
	m = expect(t, do(t, h, http.MethodPut, pvPath+"/csi/status", m), 200, "")
	if dig(m, "status", "reason") != "E2E updateStatus" {
		t.Fatalf("volume status %v", m)
	}
	// labels, then delete by collection
	expect(t, do(t, h, http.MethodPatch, pvPath+"/csi", `{"metadata":{"labels":{"csi":"updated"}}}`, "Content-Type", "application/strategic-merge-patch+json"), 200, "")
	expect(t, do(t, h, http.MethodPatch, pvcPath+"/claim", `{"metadata":{"labels":{"claim":"updated"}}}`, "Content-Type", "application/strategic-merge-patch+json"), 200, "")
	expect(t, do(t, h, http.MethodDelete, pvcPath+"?labelSelector=claim%3Dupdated", nil), 200, "")
	expect(t, do(t, h, http.MethodDelete, pvPath+"?labelSelector=csi%3Dupdated", nil), 200, "")
	m = expect(t, do(t, h, http.MethodGet, pvPath+"?labelSelector=csi%3Dupdated", nil), 200, "")
	if items, _ := m["items"].([]any); len(items) != 0 {
		t.Fatalf("volumes left %v", items)
	}
}
