package apiserver

import (
	"net/http"
	"testing"
)

const storageGV = "/apis/storage.k8s.io/v1"

func TestVolumeAttachments(t *testing.T) {
	_, h := testServer(t)
	spec := func(attacher, node string, src map[string]any) map[string]any {
		return map[string]any{"spec": map[string]any{"attacher": attacher, "nodeName": node, "source": src}}
	}
	pv := map[string]any{"persistentVolumeName": "pv1"}
	runKind(t, h, kindCase{
		path: storageGV + "/volumeattachments", obj: spec("csi.example.com", "node-1", pv),
		cells: []string{"csi.example.com", "pv1", "node-1", "false"},
		invalid: map[string]map[string]any{
			"no attacher": spec("", "node-1", pv),
			"no node":     spec("csi.example.com", "", pv),
			"no source":   spec("csi.example.com", "node-1", map[string]any{}),
			"both sources": spec("csi.example.com", "node-1", map[string]any{"persistentVolumeName": "a",
				"inlineVolumeSpec": map[string]any{"csi": map[string]any{"driver": "d", "volumeHandle": "h"}}}),
		},
		update:  `{"metadata":{"labels":{"a":"b"}}}`,
		refused: `{"spec":{"nodeName":"node-2"}}`,
		status:  `{"status":{"attached":true}}`, statusAt: []string{"status", "attached"}, want: true,
	})
	if d := discovered(t, h, storageGV, "volumeattachments/status"); d["kind"] != "VolumeAttachment" {
		t.Fatalf("status subresource %v", d)
	}
}

func TestCSIDrivers(t *testing.T) {
	_, h := testServer(t)
	path := storageGV + "/csidrivers"
	runKind(t, h, kindCase{
		path: path, obj: map[string]any{"spec": map[string]any{"tokenRequests": []any{map[string]any{"audience": "a"}}}},
		cells: []string{"true", "false", "false", "a", "false", "Persistent"},
		invalid: map[string]map[string]any{
			"mode":     {"spec": map[string]any{"volumeLifecycleModes": []any{"Other"}}},
			"policy":   {"spec": map[string]any{"fsGroupPolicy": "Some"}},
			"audience": {"spec": map[string]any{"tokenRequests": []any{map[string]any{"audience": "a"}, map[string]any{"audience": "a"}}}},
			"expiry":   {"spec": map[string]any{"tokenRequests": []any{map[string]any{"audience": "a", "expirationSeconds": 60}}}},
			"period":   {"spec": map[string]any{"nodeAllocatableUpdatePeriodSeconds": 1}},
		},
		update:  `{"spec":{"podInfoOnMount":true}}`,
		refused: `{"spec":{"attachRequired":false}}`,
	})
	expect(t, do(t, h, http.MethodPost, path, map[string]any{"metadata": map[string]any{"name": "Not_A_Driver"}, "spec": map[string]any{}}), 422, "")
	m := expect(t, do(t, h, http.MethodPost, path, map[string]any{"metadata": map[string]any{"name": "d.example.com"}, "spec": map[string]any{}}), 201, "")
	if dig(m, "spec", "fsGroupPolicy") != "ReadWriteOnceWithFSType" || dig(m, "spec", "seLinuxMount") != false {
		t.Fatalf("defaults %v", m["spec"])
	}
}

func TestCSINodes(t *testing.T) {
	_, h := testServer(t)
	driver := func(name, id string) map[string]any {
		return map[string]any{"name": name, "nodeID": id, "topologyKeys": []any{"zone"}}
	}
	runKind(t, h, kindCase{
		path: storageGV + "/csinodes", obj: map[string]any{"spec": map[string]any{"drivers": []any{driver("csi.example.com", "n1")}}},
		cells: []string{"1"},
		invalid: map[string]map[string]any{
			"no node id": {"spec": map[string]any{"drivers": []any{driver("csi.example.com", "")}}},
			"duplicate":  {"spec": map[string]any{"drivers": []any{driver("csi.example.com", "a"), driver("csi.example.com", "b")}}},
			"count":      {"spec": map[string]any{"drivers": []any{map[string]any{"name": "d", "nodeID": "a", "allocatable": map[string]any{"count": -1}}}}},
		},
		update:  `{"spec":{"drivers":[{"name":"csi.example.com","nodeID":"n1","topologyKeys":["zone"]},{"name":"other.example.com","nodeID":"x"}]}}`,
		refused: `{"spec":{"drivers":[{"name":"csi.example.com","nodeID":"n2","topologyKeys":["zone"]}]}}`,
	})
}

func TestCSIStorageCapacities(t *testing.T) {
	_, h := testServer(t)
	runKind(t, h, kindCase{
		path: storageGV + "/namespaces/default/csistoragecapacities", namespaced: true,
		obj:   map[string]any{"storageClassName": "fast", "capacity": "10Gi", "nodeTopology": map[string]any{"matchLabels": map[string]any{"zone": "a"}}},
		cells: []string{"fast", "10Gi"},
		invalid: map[string]map[string]any{
			"no class": {"capacity": "1Gi"},
			"negative": {"storageClassName": "fast", "capacity": "-1Gi"},
			"selector": {"storageClassName": "fast", "nodeTopology": map[string]any{"matchExpressions": []any{map[string]any{"key": "k", "operator": "Bad"}}}},
		},
		update:  `{"capacity":"20Gi"}`,
		refused: `{"storageClassName":"slow"}`,
	})
}

func TestVolumeAttributesClasses(t *testing.T) {
	_, h := testServer(t)
	runKind(t, h, kindCase{
		path: storageGV + "/volumeattributesclasses", obj: map[string]any{"driverName": "csi.example.com", "parameters": map[string]any{"iops": "100"}},
		cells:   []string{"csi.example.com"},
		invalid: map[string]map[string]any{"no parameters": {"driverName": "csi.example.com"}, "no driver": {"parameters": map[string]any{"a": "b"}}},
		update:  `{"metadata":{"labels":{"a":"b"}}}`,
		refused: `{"parameters":{"iops":"200"}}`,
	})
	if d := discovered(t, h, storageGV, "volumeattributesclasses"); d["shortNames"].([]any)[0] != "vac" {
		t.Fatalf("discovery %v", d)
	}
}
