package apiserver

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// upstreamResources are the resources kube-apiserver 1.37 serves with its
// defaults (GA groups, and the kinds behind GA feature gates; no beta or
// alpha API is on by default), by group version, as `kubectl
// api-resources` lists them. From k8s.io/api v0.37.0's types and
// pkg/features (ClusterTrustBundle, PodCertificateRequest, DRADeviceTaintRules
// and StorageVersionMigrator GA in 1.37; MutatingAdmissionPolicy in 1.36).
var upstreamResources = map[string][]string{
	"v1": {"bindings", "componentstatuses", "configmaps", "endpoints", "events", "limitranges", "namespaces", "nodes",
		"persistentvolumeclaims", "persistentvolumes", "pods", "podtemplates", "replicationcontrollers", "resourcequotas",
		"secrets", "serviceaccounts", "services"},
	"admissionregistration.k8s.io/v1": {"mutatingadmissionpolicies", "mutatingadmissionpolicybindings", "mutatingwebhookconfigurations",
		"validatingadmissionpolicies", "validatingadmissionpolicybindings", "validatingwebhookconfigurations"},
	"apiextensions.k8s.io/v1":         {"customresourcedefinitions"},
	"apiregistration.k8s.io/v1":       {"apiservices"},
	"apps/v1":                         {"controllerrevisions", "daemonsets", "deployments", "replicasets", "statefulsets"},
	"authentication.k8s.io/v1":        {"selfsubjectreviews", "tokenreviews"},
	"authorization.k8s.io/v1":         {"localsubjectaccessreviews", "selfsubjectaccessreviews", "selfsubjectrulesreviews", "subjectaccessreviews"},
	"autoscaling/v1":                  {"horizontalpodautoscalers"},
	"autoscaling/v2":                  {"horizontalpodautoscalers"},
	"batch/v1":                        {"cronjobs", "jobs"},
	"certificates.k8s.io/v1":          {"certificatesigningrequests", "clustertrustbundles", "podcertificaterequests"},
	"coordination.k8s.io/v1":          {"leases"},
	"discovery.k8s.io/v1":             {"endpointslices"},
	"events.k8s.io/v1":                {"events"},
	"flowcontrol.apiserver.k8s.io/v1": {"flowschemas", "prioritylevelconfigurations"},
	"networking.k8s.io/v1":            {"ingressclasses", "ingresses", "ipaddresses", "networkpolicies", "servicecidrs"},
	"node.k8s.io/v1":                  {"runtimeclasses"},
	"policy/v1":                       {"poddisruptionbudgets"},
	"rbac.authorization.k8s.io/v1":    {"clusterrolebindings", "clusterroles", "rolebindings", "roles"},
	"resource.k8s.io/v1":              {"deviceclasses", "devicetaintrules", "resourceclaims", "resourceclaimtemplates", "resourceslices"},
	"scheduling.k8s.io/v1":            {"priorityclasses"},
	"storage.k8s.io/v1": {"csidrivers", "csinodes", "csistoragecapacities", "storageclasses", "volumeattachments",
		"volumeattributesclasses"},
	"storagemigration.k8s.io/v1": {"storageversionmigrations"},
}

// stillMissing are upstream's resources sax k doesn't serve yet, and why.
var stillMissing = map[string]string{
	"v1/bindings":             "the deprecated top-level form; pods/binding serves it",
	"v1/events":               "the Events lane (k8.x) adds core and events.k8s.io Events",
	"events.k8s.io/v1/events": "the Events lane (k8.x) adds core and events.k8s.io Events",
	"admissionregistration.k8s.io/v1/mutatingadmissionpolicies":       "needs CEL mutations (apply configurations, JSON patches) to be enforced, not just stored",
	"admissionregistration.k8s.io/v1/mutatingadmissionpolicybindings": "with MutatingAdmissionPolicy",
	"storagemigration.k8s.io/v1/storageversionmigrations":             "needs a migrator that rewrites a resource's objects",
}

// TestAPISurface compares what sax k serves with kube-apiserver 1.37's
// defaults: every upstream resource is served, or listed as still
// missing with a reason.
func TestAPISurface(t *testing.T) {
	s, h := surfaceServer(t)
	served := map[string][]string{}
	for _, r := range s.allResources() {
		gv := r.gvk.GroupVersion().String()
		served[gv] = append(served[gv], r.plural)
	}
	var missing []string
	for gv, plurals := range upstreamResources {
		for _, p := range plurals {
			if slices.Contains(served[gv], p) {
				continue
			}
			if _, ok := stillMissing[gv+"/"+p]; !ok {
				t.Errorf("%s/%s: upstream serves it, sax k doesn't", gv, p)
			}
			missing = append(missing, gv+"/"+p)
		}
	}
	slices.Sort(missing)
	t.Logf("still missing: %s", strings.Join(missing, ", "))
	// discovery agrees with what is registered
	for gv, plurals := range upstreamResources {
		path := "/apis/" + gv
		if gv == "v1" {
			path = "/api/v1"
		}
		rec := do(t, h, http.MethodGet, path, nil)
		allMissing := !slices.ContainsFunc(plurals, func(p string) bool { return stillMissing[gv+"/"+p] == "" })
		if rec.Code == http.StatusNotFound && allMissing {
			continue
		}
		if rec.Code != http.StatusOK {
			t.Errorf("%s: %d", path, rec.Code)
			continue
		}
		have := map[string]bool{}
		for _, r := range decode(t, rec)["resources"].([]any) {
			have[r.(map[string]any)["name"].(string)] = true
		}
		for _, p := range plurals {
			if !have[p] && stillMissing[gv+"/"+p] == "" {
				t.Errorf("discovery of %s lacks %s", gv, p)
			}
		}
	}
}
