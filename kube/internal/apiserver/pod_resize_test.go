package apiserver

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apiresource "k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

const smp = "application/strategic-merge-patch+json"

func resReqs(kv ...string) map[string]any {
	req, lim := map[string]any{}, map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		k, v := kv[i], kv[i+1]
		if name, ok := strings.CutPrefix(k, "lim."); ok {
			lim[name] = v
		} else {
			req[k] = v
		}
	}
	out := map[string]any{}
	if len(req) > 0 {
		out["requests"] = req
	}
	if len(lim) > 0 {
		out["limits"] = lim
	}
	return out
}

func getPod(t *testing.T, h http.Handler, path string) corev1.Pod {
	t.Helper()
	rec := do(t, h, http.MethodGet, path, nil)
	var p corev1.Pod
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || rec.Code != 200 {
		t.Fatalf("get %s: %d %v", path, rec.Code, err)
	}
	return p
}

// A pod's containers' CPU and memory change through pods/resize, by patch
// or by replace, counting the generation; the rest of the write is not
// taken, and the main endpoint still refuses resources.
func TestPodResize(t *testing.T) {
	_, h := testServer(t)
	c := map[string]any{"name": "c1", "image": "busybox", "resources": resReqs("cpu", "20m", "memory", "35Mi")}
	expect(t, do(t, h, http.MethodPost, podsPath, pod("p", c)), 201, "")

	patch := `{"spec":{"containers":[{"name":"c1","image":"other","resources":{"requests":{"cpu":"25m"}}}]}}`
	rec := do(t, h, http.MethodPatch, podsPath+"/p/resize", patch, "Content-Type", smp)
	if rec.Code != 200 {
		t.Fatalf("resize %d %s", rec.Code, rec.Body)
	}
	got := getPod(t, h, podsPath+"/p/resize")
	cpu := got.Spec.Containers[0].Resources.Requests[corev1.ResourceCPU]
	if cpu.String() != "25m" || got.Generation != 2 || got.Spec.Containers[0].Image != "busybox" {
		t.Fatalf("after patch: cpu %s generation %d image %s", cpu.String(), got.Generation, got.Spec.Containers[0].Image)
	}
	if got.Status.QOSClass != corev1.PodQOSBurstable {
		t.Errorf("qos %q", got.Status.QOSClass)
	}

	got.Spec.Containers[0].Resources.Requests[corev1.ResourceMemory] = apiresource.MustParse("40Mi")
	got.Spec.Containers[0].ResizePolicy = []corev1.ContainerResizePolicy{{ResourceName: corev1.ResourceMemory, RestartPolicy: corev1.RestartContainer}}
	rec = do(t, h, http.MethodPut, podsPath+"/p/resize", &got)
	if rec.Code != 200 {
		t.Fatalf("replace %d %s", rec.Code, rec.Body)
	}
	after := getPod(t, h, podsPath+"/p")
	mem := after.Spec.Containers[0].Resources.Requests[corev1.ResourceMemory]
	if mem.String() != "40Mi" || after.Generation != 3 || len(after.Spec.Containers[0].ResizePolicy) != 1 {
		t.Fatalf("after replace: memory %s generation %d policy %v", mem.String(), after.Generation, after.Spec.Containers[0].ResizePolicy)
	}

	// the main endpoint keeps refusing resources
	after.Spec.Containers[0].Resources.Requests[corev1.ResourceCPU] = apiresource.MustParse("30m")
	expect(t, do(t, h, http.MethodPut, podsPath+"/p", &after), 422, metav1.StatusReasonInvalid)
}

// Resizes upstream refuses, with its messages.
func TestPodResizeRefused(t *testing.T) {
	_, h := testServer(t)
	burstable := map[string]any{"name": "c1", "image": "busybox", "resources": resReqs("cpu", "20m", "memory", "35Mi")}
	limited := map[string]any{"name": "c1", "image": "busybox", "resources": resReqs("cpu", "20m", "lim.cpu", "30m", "memory", "20Mi", "lim.memory", "20Mi")}
	second := map[string]any{"name": "c2", "image": "busybox", "resources": resReqs("cpu", "20m")}
	expect(t, do(t, h, http.MethodPost, podsPath, pod("burst", burstable, second)), 201, "")
	expect(t, do(t, h, http.MethodPost, podsPath, pod("limited", limited)), 201, "")
	expect(t, do(t, h, http.MethodPost, podsPath, pod("none", map[string]any{"name": "c1", "image": "busybox"})), 201, "")
	tests := []struct {
		name, pod, patch, want string
	}{
		{"best effort gets a request", "none", `{"spec":{"containers":[{"name":"c1","resources":{"requests":{"cpu":"20m"}}}]}}`,
			"Pod QOS Class may not change as a result of resizing"},
		{"requests equal limits", "limited", `{"spec":{"containers":[{"name":"c1","resources":{"requests":{"cpu":"30m"}}}]}}`, ""},
		{"limits removed", "limited", `{"spec":{"containers":[{"name":"c1","resources":{"limits":null}}]}}`,
			"resource limits cannot be removed"},
		{"requests removed", "burst", `{"spec":{"containers":[{"name":"c1","resources":{"requests":{"memory":null}}}]}}`,
			"resource requests cannot be removed"},
		{"ephemeral storage", "burst", `{"spec":{"containers":[{"name":"c1","resources":{"requests":{"ephemeral-storage":"1"}}}]}}`,
			"only cpu and memory resources are mutable"},
		{"reordered", "burst", `{"spec":{"$setElementOrder/containers":[{"name":"c2"},{"name":"c1"}]}}`,
			"containers may not be renamed or reordered on resize"},
		{"bad policy", "burst", `{"spec":{"containers":[{"name":"c1","resizePolicy":[{"resourceName":"cpu","restartPolicy":"Sometimes"}]}]}}`,
			"Unsupported value"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, h, http.MethodPatch, podsPath+"/"+tt.pod+"/resize", tt.patch, "Content-Type", smp)
			if tt.want == "" { // Burstable to Guaranteed: refused as a QoS change
				tt.want = "Pod QOS Class may not change"
			}
			if rec.Code != 422 || !strings.Contains(rec.Body.String(), tt.want) {
				t.Fatalf("got %d %s, want 422 %q", rec.Code, rec.Body, tt.want)
			}
		})
	}
}

// Requests default to limits, as upstream's pod defaults.
func TestPodRequestsDefaultToLimits(t *testing.T) {
	_, h := testServer(t)
	c := map[string]any{"name": "c1", "image": "busybox", "resources": resReqs("lim.cpu", "30m", "memory", "10Mi", "lim.memory", "20Mi")}
	expect(t, do(t, h, http.MethodPost, podsPath, pod("p", c)), 201, "")
	got := getPod(t, h, podsPath+"/p")
	req := got.Spec.Containers[0].Resources.Requests
	if cpu, mem := req[corev1.ResourceCPU], req[corev1.ResourceMemory]; cpu.String() != "30m" || mem.String() != "10Mi" {
		t.Errorf("requests %v", req)
	}
}

// An image volume's pull policy defaults as a container image's.
func TestImageVolumePullPolicyDefault(t *testing.T) {
	_, h := testServer(t)
	p := pod("p", map[string]any{"name": "c1", "image": "busybox"})
	p["spec"].(map[string]any)["volumes"] = []any{
		map[string]any{"name": "a", "image": map[string]any{"reference": "kitten"}},
		map[string]any{"name": "b", "image": map[string]any{"reference": "kitten:1.0"}},
	}
	expect(t, do(t, h, http.MethodPost, podsPath, p), 201, "")
	got := getPod(t, h, podsPath+"/p")
	if a, b := got.Spec.Volumes[0].Image.PullPolicy, got.Spec.Volumes[1].Image.PullPolicy; a != corev1.PullAlways || b != corev1.PullIfNotPresent {
		t.Errorf("pull policies %s %s", a, b)
	}
}

func TestValidateResizePolicy(t *testing.T) {
	never := corev1.RestartPolicyNever
	tests := []struct {
		name   string
		policy []corev1.ContainerResizePolicy
		pod    corev1.RestartPolicy
		errs   int
	}{
		{"fine", []corev1.ContainerResizePolicy{{ResourceName: "cpu", RestartPolicy: corev1.NotRequired}, {ResourceName: "memory", RestartPolicy: corev1.RestartContainer}}, "", 0},
		{"duplicate", []corev1.ContainerResizePolicy{{ResourceName: "cpu", RestartPolicy: corev1.NotRequired}, {ResourceName: "cpu", RestartPolicy: corev1.NotRequired}}, "", 1},
		{"other resource", []corev1.ContainerResizePolicy{{ResourceName: "storage", RestartPolicy: corev1.NotRequired}}, "", 1},
		{"restart with Never", []corev1.ContainerResizePolicy{{ResourceName: "cpu", RestartPolicy: corev1.RestartContainer}}, never, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := corev1.Container{ResizePolicy: tt.policy}
			if got := validateResizePolicy(&c, tt.pod, field.NewPath("c")); len(got) != tt.errs {
				t.Errorf("errors %v", got)
			}
		})
	}
}
