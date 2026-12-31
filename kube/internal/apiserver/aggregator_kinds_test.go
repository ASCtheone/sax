package apiserver

import (
	"net/http"
	"testing"
)

const apiServicesPath = "/apis/apiregistration.k8s.io/v1/apiservices"

func TestLocalAPIServices(t *testing.T) {
	_, h := surfaceServer(t)
	m := expect(t, do(t, h, http.MethodGet, apiServicesPath, nil), 200, "")
	got := names(m)
	for _, want := range []string{"v1.", "v1.apps", "v1.apiregistration.k8s.io", "v1.resource.k8s.io", "v2.autoscaling", "v1beta1.metrics.k8s.io"} {
		if !contains(got, want) {
			t.Fatalf("%s missing from %v", want, got)
		}
	}
	apps := expect(t, do(t, h, http.MethodGet, apiServicesPath+"/v1.apps", nil), 200, "")
	if dig(apps, "spec", "groupPriorityMinimum") != float64(17800) || dig(apps, "metadata", "labels", automanagedLabel) != "onstart" ||
		dig(apps, "status", "conditions").([]any)[0].(map[string]any)["reason"] != "Local" {
		t.Fatalf("v1.apps %v", apps)
	}
	tbl := expect(t, do(t, h, http.MethodGet, apiServicesPath+"/v1.", nil, "Accept", tableAccept), 200, "")
	if row := tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any); row[1] != "Local" || row[2] != "True" {
		t.Fatalf("table %v", row)
	}
	// a deleted local one comes back with the next sync; an admin's stays
	expect(t, do(t, h, http.MethodDelete, apiServicesPath+"/v1.apps", nil), 200, "")
}

func apiService(group, version string, svc map[string]any) map[string]any {
	sp := map[string]any{"group": group, "version": version, "groupPriorityMinimum": 1000, "versionPriority": 15}
	if svc != nil {
		sp["service"] = svc
	}
	return map[string]any{"metadata": map[string]any{"name": version + "." + group}, "spec": sp}
}

func TestAPIServicesBehindServices(t *testing.T) {
	s, h := surfaceServer(t)
	svc := map[string]any{"namespace": "default", "name": "sample-api"}
	m := expect(t, do(t, h, http.MethodPost, apiServicesPath, apiService("wardle.example.com", "v1alpha1", svc)), 201, "")
	cond := dig(m, "status", "conditions").([]any)[0].(map[string]any)
	if cond["status"] != "False" || cond["reason"] != reasonNotProxied || dig(m, "spec", "service", "port") != float64(443) {
		t.Fatalf("created %v", m)
	}
	tbl := expect(t, do(t, h, http.MethodGet, apiServicesPath+"/v1alpha1.wardle.example.com", nil, "Accept", tableAccept), 200, "")
	if row := tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any); row[1] != "default/sample-api" || row[2] != "False (ServiceNotProxied)" {
		t.Fatalf("table %v", row)
	}
	// its status is a controller's to write
	m = expect(t, do(t, h, http.MethodPatch, apiServicesPath+"/v1alpha1.wardle.example.com/status",
		`{"status":{"conditions":[{"type":"Available","status":"True","reason":"Passed","lastTransitionTime":"2026-12-29T12:00:00Z"}]}}`, "Content-Type", mergePatch), 200, "")
	if dig(m, "status", "conditions").([]any)[0].(map[string]any)["reason"] != "Passed" {
		t.Fatalf("status %v", m)
	}
	bad := map[string]map[string]any{
		"name":      {"metadata": map[string]any{"name": "x"}, "spec": apiService("g.example.com", "v1", nil)["spec"]},
		"group":     apiService("", "v2", nil),
		"version":   apiService("g.example.com", "V1", nil),
		"priority":  {"metadata": map[string]any{"name": "v1.g.example.com"}, "spec": map[string]any{"group": "g.example.com", "version": "v1"}},
		"local ca":  {"metadata": map[string]any{"name": "v1.g.example.com"}, "spec": map[string]any{"group": "g.example.com", "version": "v1", "groupPriorityMinimum": 1, "versionPriority": 1, "insecureSkipTLSVerify": true}},
		"svc name":  apiService("g.example.com", "v1", map[string]any{"namespace": "default"}),
		"svc port":  apiService("g.example.com", "v1", map[string]any{"namespace": "default", "name": "s", "port": 70000}),
		"ca+skip":   {"metadata": map[string]any{"name": "v1.g.example.com"}, "spec": map[string]any{"group": "g.example.com", "version": "v1", "groupPriorityMinimum": 1, "versionPriority": 1, "insecureSkipTLSVerify": true, "caBundle": "QQ==", "service": svc}},
		"too great": {"metadata": map[string]any{"name": "v1.g.example.com"}, "spec": map[string]any{"group": "g.example.com", "version": "v1", "groupPriorityMinimum": 30000, "versionPriority": 1}},
	}
	for what, obj := range bad {
		if rec := do(t, h, http.MethodPost, apiServicesPath, obj); rec.Code != 422 {
			t.Fatalf("%s: %d %s", what, rec.Code, rec.Body)
		}
	}
	// a sync keeps an admin's APIService, and brings back a local one
	expect(t, do(t, h, http.MethodDelete, apiServicesPath+"/v1.apps", nil), 200, "")
	if err := s.SyncAPIServices(); err != nil {
		t.Fatal(err)
	}
	expect(t, do(t, h, http.MethodGet, apiServicesPath+"/v1.apps", nil), 200, "")
	expect(t, do(t, h, http.MethodGet, apiServicesPath+"/v1alpha1.wardle.example.com", nil), 200, "")
	if d := discovered(t, h, "/apis/apiregistration.k8s.io/v1", "apiservices/status"); d["kind"] != "APIService" {
		t.Fatalf("discovery %v", d)
	}
}

func TestCRDAPIServices(t *testing.T) {
	s, h := surfaceServer(t)
	syncing(t, s)
	expect(t, do(t, h, http.MethodPost, crdsPath, widgetCRD()), 201, "")
	for _, v := range []string{"v1", "v1beta1"} {
		waitFor(t, func() bool { return do(t, h, http.MethodGet, apiServicesPath+"/"+v+".example.com", nil).Code == 200 })
	}
	m := expect(t, do(t, h, http.MethodGet, apiServicesPath+"/v1.example.com", nil), 200, "")
	if dig(m, "metadata", "labels", automanagedLabel) != "true" || dig(m, "spec", "groupPriorityMinimum") != float64(crdGroupPriority) {
		t.Fatalf("crd's %v", m)
	}
	expect(t, do(t, h, http.MethodDelete, crdsPath+"/widgets.example.com", nil), 200, "")
	waitFor(t, func() bool { return do(t, h, http.MethodGet, apiServicesPath+"/v1.example.com", nil).Code == 404 })
	expect(t, do(t, h, http.MethodGet, apiServicesPath+"/v1.apps", nil), 200, "")
}
