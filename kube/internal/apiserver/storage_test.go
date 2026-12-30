package apiserver

import (
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	scPath  = "/apis/storage.k8s.io/v1/storageclasses"
	pvPath  = "/api/v1/persistentvolumes"
	pvcPath = "/api/v1/namespaces/default/persistentvolumeclaims"
)

func pv(name string, spec map[string]any) map[string]any {
	base := map[string]any{"capacity": map[string]any{"storage": "1Gi"}, "accessModes": []string{"ReadWriteOnce"}, "hostPath": map[string]any{"path": "/data/" + name}}
	for k, v := range spec {
		if v == nil {
			delete(base, k)
		} else {
			base[k] = v
		}
	}
	return map[string]any{"metadata": map[string]any{"name": name}, "spec": base}
}

func pvc(name string, spec map[string]any) map[string]any {
	base := map[string]any{"accessModes": []string{"ReadWriteOnce"}, "resources": map[string]any{"requests": map[string]any{"storage": "1Gi"}}}
	for k, v := range spec {
		if v == nil {
			delete(base, k)
		} else {
			base[k] = v
		}
	}
	return map[string]any{"metadata": map[string]any{"name": name}, "spec": base}
}

func TestStorageClasses(t *testing.T) {
	s, h := testServer(t)
	if err := s.EnsureStorageClass(); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureStorageClass(); err != nil { // again: it's there
		t.Fatal(err)
	}
	m := expect(t, do(t, h, http.MethodGet, scPath+"/"+LocalPathClass, nil), 200, "")
	if m["provisioner"] != LocalPathProvisioner || m["volumeBindingMode"] != "WaitForFirstConsumer" || m["reclaimPolicy"] != "Delete" ||
		dig(m, "metadata", "annotations", defaultClassAnnotation) != "true" {
		t.Fatalf("local-path %v", m)
	}
	m = expect(t, do(t, h, http.MethodPost, scPath, map[string]any{"metadata": map[string]any{"name": "fast"}, "provisioner": "example.com/fast"}), 201, "")
	if m["reclaimPolicy"] != "Delete" || m["volumeBindingMode"] != "Immediate" {
		t.Fatalf("defaults %v", m)
	}
	expect(t, do(t, h, http.MethodPatch, scPath+"/fast", `{"provisioner":"example.com/slow"}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, h, http.MethodPatch, scPath+"/fast", `{"metadata":{"labels":{"a":"b"}}}`, "Content-Type", mergePatch), 200, "")
	for name, body := range map[string]map[string]any{
		"no provisioner": {"metadata": map[string]any{"name": "x"}},
		"bad reclaim":    {"metadata": map[string]any{"name": "x"}, "provisioner": "a/b", "reclaimPolicy": "Recycle"},
		"bad mode":       {"metadata": map[string]any{"name": "x"}, "provisioner": "a/b", "volumeBindingMode": "Later"},
		"bad name":       {"metadata": map[string]any{"name": "x"}, "provisioner": "a b"},
	} {
		if rec := do(t, h, http.MethodPost, scPath, body); rec.Code != 422 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	rec := do(t, h, http.MethodGet, scPath, nil, "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
	if !strings.Contains(rec.Body.String(), `"WaitForFirstConsumer"`) {
		t.Fatalf("table %s", rec.Body.String())
	}
}

func TestPersistentVolumes(t *testing.T) {
	_, h := testServer(t)
	m := expect(t, do(t, h, http.MethodPost, pvPath, pv("data", nil)), 201, "")
	if dig(m, "spec", "persistentVolumeReclaimPolicy") != "Retain" || dig(m, "spec", "volumeMode") != "Filesystem" || dig(m, "status", "phase") != "Pending" {
		t.Fatalf("defaults %v", m)
	}
	expect(t, do(t, h, http.MethodPatch, pvPath+"/data", `{"spec":{"hostPath":{"path":"/elsewhere"}}}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, h, http.MethodPatch, pvPath+"/data", `{"spec":{"persistentVolumeReclaimPolicy":"Delete"}}`, "Content-Type", mergePatch), 200, "")
	for name, spec := range map[string]map[string]any{
		"no capacity": {"capacity": nil},
		"zero":        {"capacity": map[string]any{"storage": "0"}},
		"no modes":    {"accessModes": nil},
		"bad mode":    {"accessModes": []string{"ReadSometimes"}},
		"rwop+":       {"accessModes": []string{"ReadWriteOncePod", "ReadWriteOnce"}},
		"relative":    {"hostPath": map[string]any{"path": "data"}},
		"no source":   {"hostPath": nil},
		"nfs":         {"hostPath": nil, "nfs": map[string]any{"server": "nfs.example.com", "path": "/x"}},
		"local":       {"hostPath": nil, "local": map[string]any{"path": "/x"}},
		"reclaim":     {"persistentVolumeReclaimPolicy": "Recycle"},
		"block":       {"volumeMode": "Block"},
	} {
		if rec := do(t, h, http.MethodPost, pvPath, pv("bad", spec)); rec.Code != 422 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	local := pv("local", map[string]any{"hostPath": nil, "local": map[string]any{"path": "/mnt/x"}, "nodeAffinity": map[string]any{"required": map[string]any{
		"nodeSelectorTerms": []any{map[string]any{"matchExpressions": []any{map[string]any{"key": "kubernetes.io/hostname", "operator": "In", "values": []string{"n1"}}}}}}}})
	expect(t, do(t, h, http.MethodPost, pvPath, local), 201, "")
	rec := do(t, h, http.MethodGet, pvPath, nil, "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
	if !strings.Contains(rec.Body.String(), `"RWO"`) || !strings.Contains(rec.Body.String(), `"1Gi"`) {
		t.Fatalf("table %s", rec.Body.String())
	}
}

func TestPersistentVolumeClaims(t *testing.T) {
	s, h := testServer(t)
	// no default class yet: none
	m := expect(t, do(t, h, http.MethodPost, pvcPath, pvc("plain", nil)), 201, "")
	if dig(m, "spec", "storageClassName") != nil || dig(m, "status", "phase") != "Pending" || dig(m, "spec", "volumeMode") != "Filesystem" {
		t.Fatalf("claim %v", m)
	}
	if err := s.EnsureStorageClass(); err != nil {
		t.Fatal(err)
	}
	m = expect(t, do(t, h, http.MethodPost, pvcPath, pvc("data", nil)), 201, "")
	if dig(m, "spec", "storageClassName") != LocalPathClass {
		t.Fatalf("default class %v", dig(m, "spec"))
	}
	// an empty class asks for none
	m = expect(t, do(t, h, http.MethodPost, pvcPath, pvc("none", map[string]any{"storageClassName": ""})), 201, "")
	if dig(m, "spec", "storageClassName") != "" {
		t.Fatalf("empty class %v", dig(m, "spec"))
	}
	// the binder sets the volume once; the rest is fixed
	expect(t, do(t, h, http.MethodPatch, pvcPath+"/data", `{"spec":{"volumeName":"pv-1"}}`, "Content-Type", mergePatch), 200, "")
	expect(t, do(t, h, http.MethodPatch, pvcPath+"/data", `{"spec":{"volumeName":"pv-2"}}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, h, http.MethodPatch, pvcPath+"/data", `{"spec":{"resources":{"requests":{"storage":"2Gi"}}}}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, h, http.MethodPatch, pvcPath+"/plain", `{"spec":{"storageClassName":"local-path"}}`, "Content-Type", mergePatch), 200, "")
	for name, spec := range map[string]map[string]any{
		"no modes":   {"accessModes": nil},
		"no request": {"resources": nil},
		"zero":       {"resources": map[string]any{"requests": map[string]any{"storage": "0"}}},
		"block":      {"volumeMode": "Block"},
		"selector":   {"selector": map[string]any{"matchExpressions": []any{map[string]any{"key": "a", "operator": "Within"}}}},
		"source":     {"dataSource": map[string]any{"kind": "PersistentVolumeClaim", "name": "data"}},
	} {
		if rec := do(t, h, http.MethodPost, pvcPath, pvc("bad", spec)); rec.Code != 422 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	rec := do(t, h, http.MethodGet, pvcPath, nil, "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
	if !strings.Contains(rec.Body.String(), `"Pending"`) || !strings.Contains(rec.Body.String(), `"pv-1"`) {
		t.Fatalf("table %s", rec.Body.String())
	}
	// StatefulSets take claim templates now, checked as claims
	expect(t, do(t, h, http.MethodPost, stsPath, statefulSet("db", func(s map[string]any) { s["volumeClaimTemplates"] = []any{pvc("data", nil)} })), 201, "")
	expect(t, do(t, h, http.MethodPost, stsPath, statefulSet("db2", func(s map[string]any) {
		s["volumeClaimTemplates"] = []any{pvc("data", map[string]any{"accessModes": nil})}
	})), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, h, http.MethodPost, stsPath, statefulSet("db3", func(s map[string]any) { s["volumeClaimTemplates"] = []any{pvc("Data_1", nil)} })), 422, metav1.StatusReasonInvalid)
}
