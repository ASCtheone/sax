package apiserver

import (
	"net/http"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apiresource "k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	podsPath   = "/api/v1/namespaces/default/pods"
	deploys    = "/apis/apps/v1/namespaces/default/deployments"
	rsPath     = "/apis/apps/v1/namespaces/default/replicasets"
	mergePatch = "application/merge-patch+json"
)

func pod(name string, containers ...map[string]any) map[string]any {
	if len(containers) == 0 {
		containers = []map[string]any{{"name": "c", "image": "busybox"}}
	}
	return map[string]any{"metadata": map[string]any{"name": name}, "spec": map[string]any{"containers": containers}}
}

func deployment(name, kind string, labels map[string]string, image string) map[string]any {
	return map[string]any{
		"apiVersion": "apps/v1", "kind": kind, "metadata": map[string]any{"name": name},
		"spec": map[string]any{
			"selector": map[string]any{"matchLabels": map[string]string{"app": name}},
			"template": map[string]any{"metadata": map[string]any{"labels": labels},
				"spec": map[string]any{"containers": []map[string]any{{"name": "c", "image": image}}}},
		},
	}
}

func TestPods(t *testing.T) {
	_, h := testServer(t)
	m := expect(t, do(t, h, http.MethodPost, podsPath, pod("p", map[string]any{"name": "c", "image": "nginx:1.27", "ports": []map[string]any{{"containerPort": 80}}})), 201, "")
	c := dig(m, "spec").(map[string]any)["containers"].([]any)[0].(map[string]any)
	if dig(m, "status", "phase") != "Pending" || dig(m, "status", "qosClass") != "BestEffort" || dig(m, "spec", "restartPolicy") != "Always" ||
		c["imagePullPolicy"] != "IfNotPresent" || c["ports"].([]any)[0].(map[string]any)["protocol"] != "TCP" || dig(m, "metadata", "generation") != 1.0 {
		t.Fatalf("pod %v", m)
	}
	// the image may change, the rest of the spec may not
	m = expect(t, do(t, h, http.MethodPatch, podsPath+"/p", `{"spec":{"containers":[{"name":"c","image":"nginx:1.28"}]}}`, "Content-Type", "application/strategic-merge-patch+json"), 200, "")
	if dig(m, "metadata", "generation") != 2.0 {
		t.Fatalf("generation %v", dig(m, "metadata", "generation"))
	}
	expect(t, do(t, h, http.MethodPatch, podsPath+"/p", `{"spec":{"restartPolicy":"Never"}}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	// status is written through /status only
	m = expect(t, do(t, h, http.MethodPatch, podsPath+"/p", `{"status":{"phase":"Running"},"metadata":{"labels":{"a":"b"}}}`, "Content-Type", mergePatch), 200, "")
	if dig(m, "status", "phase") != "Pending" || dig(m, "metadata", "labels", "a") != "b" {
		t.Fatalf("status through the object %v", m)
	}
	m = expect(t, do(t, h, http.MethodPatch, podsPath+"/p/status", `{"status":{"phase":"Running","containerStatuses":[{"name":"c","ready":true,"restartCount":2,"image":"x","imageID":"","state":{}}]},"metadata":{"labels":{"a":"c"}}}`, "Content-Type", mergePatch), 200, "")
	if dig(m, "status", "phase") != "Running" || dig(m, "metadata", "labels", "a") != "b" || dig(m, "metadata", "generation") != 2.0 {
		t.Fatalf("status %v", m)
	}
	expect(t, do(t, h, http.MethodGet, podsPath+"/p/status", nil), 200, "")
	tbl := expect(t, do(t, h, http.MethodGet, podsPath, nil, "Accept", tableAccept), 200, "")
	if cells := tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any); strings.Join(strs(cells[:4]), " ") != "p 1/1 Running 2" {
		t.Fatalf("pod row %v", cells)
	}
	for name, body := range map[string]map[string]any{
		"no containers": {"metadata": map[string]any{"name": "x"}, "spec": map[string]any{}},
		"no image":      pod("x", map[string]any{"name": "c"}),
		"bad name":      pod("x", map[string]any{"name": "C_1", "image": "i"}),
		"duplicate":     pod("x", map[string]any{"name": "c", "image": "i"}, map[string]any{"name": "c", "image": "i"}),
		"bad port":      pod("x", map[string]any{"name": "c", "image": "i", "ports": []map[string]any{{"containerPort": 70000, "protocol": "HTTP"}}}),
		"bad env":       pod("x", map[string]any{"name": "c", "image": "i", "env": []map[string]any{{"name": "1=x"}}}),
		"bad pull":      pod("x", map[string]any{"name": "c", "image": "i", "imagePullPolicy": "Sometimes"}),
		"bad policies":  {"metadata": map[string]any{"name": "x"}, "spec": map[string]any{"restartPolicy": "Maybe", "dnsPolicy": "Any", "containers": []map[string]any{{"name": "c", "image": "i"}}}},
	} {
		t.Run(name, func(t *testing.T) {
			expect(t, do(t, h, http.MethodPost, podsPath, body), 422, metav1.StatusReasonInvalid)
		})
	}
	expect(t, do(t, h, http.MethodPost, podsPath, `{"metadata":{"name":"s"},"spec":{"containers":[{"name":"c","image":"i"}]},"status":{"phase":"Running"}}`), 201, "")
	if m := expect(t, do(t, h, http.MethodGet, podsPath+"/s", nil), 200, ""); dig(m, "status", "phase") != "Pending" {
		t.Fatalf("a created pod's status is the server's: %v", m)
	}
	expect(t, do(t, h, http.MethodDelete, podsPath+"/p/status", nil), 405, metav1.StatusReasonMethodNotAllowed)
	expect(t, do(t, h, http.MethodGet, podsPath+"/p/proxy", nil), 404, metav1.StatusReasonNotFound)
	expect(t, do(t, h, http.MethodGet, podsPath+"/p/attach", nil), 400, metav1.StatusReasonBadRequest) // no streams asked for
	expect(t, do(t, h, http.MethodPut, podsPath+"/p/attach?stdout=1", nil), 405, metav1.StatusReasonMethodNotAllowed)
	expect(t, do(t, h, http.MethodPut, podsPath+"/p/portforward", nil), 405, metav1.StatusReasonMethodNotAllowed)
	expect(t, do(t, h, http.MethodPost, podsPath+"/s/portforward", nil), 400, metav1.StatusReasonBadRequest) // on no node
	expect(t, do(t, h, http.MethodGet, podsPath+"/s/log", nil), 400, metav1.StatusReasonBadRequest)
}

func strs(v []any) []string {
	out := make([]string, len(v))
	for i, x := range v {
		out[i], _ = x.(string)
	}
	return out
}

func TestPodHelpers(t *testing.T) {
	for image, want := range map[string]bool{"nginx": true, "nginx:latest": true, "nginx:1.27": false, "localhost:5000/app": true,
		"localhost:5000/app:v1": false, "nginx@sha256:abc": false} {
		if latest(image) != want {
			t.Errorf("latest(%q) = %v", image, !want)
		}
	}
	res := func(req, lim string) corev1.ResourceRequirements {
		r := corev1.ResourceRequirements{Limits: corev1.ResourceList{}, Requests: corev1.ResourceList{}}
		for _, n := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
			if lim != "" {
				r.Limits[n] = apiresource.MustParse(lim)
			}
			if req != "" {
				r.Requests[n] = apiresource.MustParse(req)
			}
		}
		return r
	}
	for want, r := range map[corev1.PodQOSClass]corev1.ResourceRequirements{
		corev1.PodQOSGuaranteed: res("1", "1"), corev1.PodQOSBurstable: res("1", "2"), corev1.PodQOSBestEffort: {},
	} {
		if got := qosClass(&corev1.PodSpec{Containers: []corev1.Container{{Resources: r}}}); got != want {
			t.Errorf("qos %v = %v", want, got)
		}
	}
	now := metav1.Now()
	for want, p := range map[string]corev1.Pod{
		"Terminating":      {ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &now}},
		"Evicted":          {Status: corev1.PodStatus{Reason: "Evicted"}},
		"ImagePullBackOff": {Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}}}}},
		"Error":            {Status: corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error"}}}}}},
		"Succeeded":        {Status: corev1.PodStatus{Phase: corev1.PodSucceeded, ContainerStatuses: []corev1.ContainerStatus{{State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed"}}}}}},
	} {
		if got := podStatus(&p); got != want {
			t.Errorf("podStatus = %q, want %q", got, want)
		}
	}
}

func TestDeployments(t *testing.T) {
	_, h := testServer(t)
	m := expect(t, do(t, h, http.MethodPost, deploys, deployment("web", "Deployment", map[string]string{"app": "web"}, "nginx")), 201, "")
	if dig(m, "spec", "replicas") != 1.0 || dig(m, "spec", "strategy", "type") != "RollingUpdate" || dig(m, "spec", "strategy", "rollingUpdate", "maxSurge") != "25%" ||
		dig(m, "spec", "revisionHistoryLimit") != 10.0 || dig(m, "spec", "progressDeadlineSeconds") != 600.0 || dig(m, "metadata", "generation") != 1.0 || m["kind"] != "Deployment" {
		t.Fatalf("deployment %v", m)
	}
	// scale: GET, PUT with a stale and a current resourceVersion, PATCH
	sc := expect(t, do(t, h, http.MethodGet, deploys+"/web/scale", nil), 200, "")
	if sc["kind"] != "Scale" || dig(sc, "spec", "replicas") != 1.0 || dig(sc, "status", "selector") != "app=web" {
		t.Fatalf("scale %v", sc)
	}
	expect(t, do(t, h, http.MethodPut, deploys+"/web/scale", map[string]any{"metadata": map[string]any{"name": "web", "resourceVersion": "1"}, "spec": map[string]any{"replicas": 3}}), 409, metav1.StatusReasonConflict)
	sc = expect(t, do(t, h, http.MethodPut, deploys+"/web/scale", map[string]any{"metadata": map[string]any{"name": "web", "resourceVersion": dig(sc, "metadata", "resourceVersion")}, "spec": map[string]any{"replicas": 3}}), 200, "")
	if dig(sc, "spec", "replicas") != 3.0 {
		t.Fatalf("scaled %v", sc)
	}
	sc = expect(t, do(t, h, http.MethodPatch, deploys+"/web/scale", `{"spec":{"replicas":5}}`, "Content-Type", mergePatch), 200, "")
	m = expect(t, do(t, h, http.MethodGet, deploys+"/web", nil), 200, "")
	if dig(sc, "spec", "replicas") != 5.0 || dig(m, "spec", "replicas") != 5.0 || dig(m, "metadata", "generation") != 3.0 {
		t.Fatalf("patched scale %v, deployment %v", sc, m)
	}
	for name, c := range map[string]struct {
		method, body, ct string
		code             int
	}{
		"negative":   {http.MethodPut, `{"spec":{"replicas":-1}}`, "", 422},
		"other name": {http.MethodPut, `{"metadata":{"name":"x"},"spec":{"replicas":1}}`, "", 400},
		"not json":   {http.MethodPut, `{`, "", 400},
		"bad patch":  {http.MethodPatch, `{`, mergePatch, 400},
		"apply":      {http.MethodPatch, `{}`, "application/apply-patch+yaml", 415},
		"bad option": {http.MethodPut, `{}`, "", 400},
		"delete":     {http.MethodDelete, ``, "", 405},
	} {
		t.Run(name, func(t *testing.T) {
			path := deploys + "/web/scale"
			if name == "bad option" {
				path += "?dryRun=x"
			}
			var hdr []string
			if c.ct != "" {
				hdr = []string{"Content-Type", c.ct}
			}
			if rec := do(t, h, c.method, path, c.body, hdr...); rec.Code != c.code {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
		})
	}
	expect(t, do(t, h, http.MethodGet, deploys+"/nope/scale", nil), 404, metav1.StatusReasonNotFound)
	// the status: through /status only, without a generation change
	expect(t, do(t, h, http.MethodPatch, deploys+"/web/status", `{"status":{"readyReplicas":2,"updatedReplicas":3,"availableReplicas":2}}`, "Content-Type", mergePatch), 200, "")
	tbl := expect(t, do(t, h, http.MethodGet, deploys+"/web", nil, "Accept", tableAccept), 200, "")
	if cells := tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any); cells[1] != "2/5" || cells[2] != 3.0 || cells[3] != 2.0 {
		t.Fatalf("deployment row %v", cells)
	}
	if m := expect(t, do(t, h, http.MethodGet, deploys+"/web", nil), 200, ""); dig(m, "metadata", "generation") != 3.0 {
		t.Fatalf("a status write changed the generation: %v", m)
	}
	// the selector is immutable
	expect(t, do(t, h, http.MethodPatch, deploys+"/web", `{"spec":{"selector":{"matchLabels":{"app":"x"}},"template":{"metadata":{"labels":{"app":"x"}}}}}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	bad := func(edit func(spec map[string]any)) map[string]any {
		d := deployment("bad", "Deployment", map[string]string{"app": "bad"}, "i")
		edit(d["spec"].(map[string]any))
		return d
	}
	for name, body := range map[string]map[string]any{
		"selector mismatch": deployment("bad", "Deployment", map[string]string{"app": "other"}, "i"),
		"no selector":       bad(func(s map[string]any) { delete(s, "selector") }),
		"empty selector":    bad(func(s map[string]any) { s["selector"] = map[string]any{} }),
		"bad selector":      bad(func(s map[string]any) { s["selector"] = map[string]any{"matchLabels": map[string]string{"a b": "c"}} }),
		"negative":          bad(func(s map[string]any) { s["replicas"] = -1 }),
		"never restart": bad(func(s map[string]any) {
			s["template"].(map[string]any)["spec"].(map[string]any)["restartPolicy"] = "Never"
		}),
		"recreate with rolling": bad(func(s map[string]any) {
			s["strategy"] = map[string]any{"type": "Recreate", "rollingUpdate": map[string]any{"maxSurge": 1}}
		}),
		"bad strategy": bad(func(s map[string]any) { s["strategy"] = map[string]any{"type": "Blue"} }),
		"zero and zero": bad(func(s map[string]any) {
			s["strategy"] = map[string]any{"rollingUpdate": map[string]any{"maxSurge": 0, "maxUnavailable": 0}}
		}),
		"negative surge": bad(func(s map[string]any) {
			s["strategy"] = map[string]any{"rollingUpdate": map[string]any{"maxSurge": -1}}
		}),
		"bad surge": bad(func(s map[string]any) {
			s["strategy"] = map[string]any{"rollingUpdate": map[string]any{"maxSurge": "x%"}}
		}),
		"bad unavail": bad(func(s map[string]any) {
			s["strategy"] = map[string]any{"rollingUpdate": map[string]any{"maxUnavailable": "x%"}}
		}),
		"over 100%": bad(func(s map[string]any) {
			s["strategy"] = map[string]any{"rollingUpdate": map[string]any{"maxUnavailable": "150%"}}
		}),
	} {
		t.Run(name, func(t *testing.T) {
			expect(t, do(t, h, http.MethodPost, deploys, body), 422, metav1.StatusReasonInvalid)
		})
	}
	recreate := bad(func(s map[string]any) { s["strategy"] = map[string]any{"type": "Recreate"} })
	recreate["metadata"] = map[string]any{"name": "recreate"}
	recreate["spec"].(map[string]any)["selector"] = map[string]any{"matchLabels": map[string]string{"app": "bad"}}
	expect(t, do(t, h, http.MethodPost, deploys, recreate), 201, "")
}

func TestReplicaSets(t *testing.T) {
	_, h := testServer(t)
	expect(t, do(t, h, http.MethodPost, rsPath, deployment("rs", "ReplicaSet", map[string]string{"app": "rs"}, "i")), 201, "")
	sc := expect(t, do(t, h, http.MethodPatch, rsPath+"/rs/scale", `{"spec":{"replicas":2}}`, "Content-Type", "application/strategic-merge-patch+json"), 200, "")
	if dig(sc, "spec", "replicas") != 2.0 {
		t.Fatalf("scale %v", sc)
	}
	expect(t, do(t, h, http.MethodPatch, rsPath+"/rs/status", `{"status":{"replicas":2,"readyReplicas":1}}`, "Content-Type", mergePatch), 200, "")
	tbl := expect(t, do(t, h, http.MethodGet, rsPath, nil, "Accept", tableAccept), 200, "")
	if cells := tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any); cells[1] != 2.0 || cells[2] != 2.0 || cells[3] != 1.0 {
		t.Fatalf("replicaset row %v", cells)
	}
	expect(t, do(t, h, http.MethodPatch, rsPath+"/rs", `{"spec":{"selector":{"matchLabels":{"app":"x"}}}}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, h, http.MethodPost, rsPath, deployment("other", "ReplicaSet", map[string]string{"app": "nope"}, "i")), 422, metav1.StatusReasonInvalid)
	// all namespaces, from the apps group
	l := expect(t, do(t, h, http.MethodGet, "/apis/apps/v1/replicasets", nil), 200, "")
	if names(l)[0] != "rs" || l["kind"] != "ReplicaSetList" || l["apiVersion"] != "apps/v1" {
		t.Fatalf("list %v", l)
	}
	if got := selectorString(&metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "a", Operator: "Bad"}}}); got != "" {
		t.Errorf("bad selector string %q", got)
	}
}

func TestGroupRoutes(t *testing.T) {
	_, h := testServer(t)
	for path, code := range map[string]int{
		"/apis/apps/v1/deployments":                     200,
		"/apis/apps/v2/deployments":                     404,
		"/apis/apps":                                    200,
		"/apis/batch":                                   200,
		"/apis/policy":                                  200,
		"/apis/networking.k8s.io":                       200,
		"/apis/rbac.authorization.k8s.io":               404,
		"/apis/apps/v1":                                 200,
		"/apis/batch/v1":                                200,
		"/apis/batch/v2":                                404,
		"/apis/apps/v1/namespaces/default/configmaps":   404, // configmaps are core
		"/api/v1/namespaces/default/deployments":        404,
		"/apis/apps/v1/namespaces/default/deployments/": 200,
		"/apis/x":                    404,
		"/openapi/v3/apis/batch/v1":  200,
		"/openapi/v3/apis/policy/v1": 200,
		"/openapi/v3/apis/x/v1":      404,
	} {
		if rec := do(t, h, http.MethodGet, path, nil); rec.Code != code {
			t.Errorf("%s: %d, want %d", path, rec.Code, code)
		}
	}
	// a namespace's status subresource
	m := expect(t, do(t, h, http.MethodPatch, "/api/v1/namespaces/default/status", `{"status":{"phase":"Terminating"}}`, "Content-Type", mergePatch), 200, "")
	if dig(m, "status", "phase") != "Terminating" {
		t.Fatalf("namespace status %v", m)
	}
}
