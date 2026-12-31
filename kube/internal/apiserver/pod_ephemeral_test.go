package apiserver

import (
	"encoding/json"
	"net/http"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func TestPodEphemeralContainers(t *testing.T) {
	_, h := testServer(t)
	expect(t, do(t, h, http.MethodPost, podsPath, pod("p", map[string]any{"name": "c", "image": "i"})), 201, "")
	patch := `{"spec":{"ephemeralContainers":[{"name":"debugger","image":"busybox","command":["sh"]}]}}`
	rec := do(t, h, http.MethodPatch, podsPath+"/p/ephemeralcontainers", patch, "Content-Type", "application/strategic-merge-patch+json")
	if rec.Code != 200 {
		t.Fatalf("patch %d %s", rec.Code, rec.Body.String())
	}
	var got corev1.Pod
	if err := json.Unmarshal(do(t, h, http.MethodGet, podsPath+"/p/ephemeralcontainers", nil).Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	ec := got.Spec.EphemeralContainers
	if len(ec) != 1 || ec[0].ImagePullPolicy == "" || ec[0].TerminationMessagePath == "" || got.Generation != 2 {
		t.Fatalf("ephemeral %+v generation %d", ec, got.Generation)
	}
	// changing one, a name taken, a port: refused
	got.Spec.EphemeralContainers[0].Image = "other"
	expect(t, do(t, h, http.MethodPut, podsPath+"/p/ephemeralcontainers", &got), 422, metav1.StatusReasonInvalid)
	got.Spec.EphemeralContainers[0].Image = "busybox"
	got.Spec.EphemeralContainers = append(got.Spec.EphemeralContainers, corev1.EphemeralContainer{EphemeralContainerCommon: corev1.EphemeralContainerCommon{
		Name: "c", Image: "busybox"}})
	expect(t, do(t, h, http.MethodPut, podsPath+"/p/ephemeralcontainers", &got), 422, metav1.StatusReasonInvalid)
	got.Spec.EphemeralContainers[1].Name = "second"
	got.Spec.EphemeralContainers[1].Ports = []corev1.ContainerPort{{ContainerPort: 80}}
	expect(t, do(t, h, http.MethodPut, podsPath+"/p/ephemeralcontainers", &got), 422, metav1.StatusReasonInvalid)
	got.Spec.EphemeralContainers[1].Ports = nil
	rec = do(t, h, http.MethodPut, podsPath+"/p/ephemeralcontainers", &got)
	got = corev1.Pod{}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 {
		t.Fatalf("put %d %v", rec.Code, err)
	}
	// the write changes only the ephemeral containers
	got.Spec.Containers[0].Image = "changed"
	got.Spec.EphemeralContainers = append(got.Spec.EphemeralContainers, corev1.EphemeralContainer{EphemeralContainerCommon: corev1.EphemeralContainerCommon{
		Name: "third", Image: "busybox"}})
	rec = do(t, h, http.MethodPut, podsPath+"/p/ephemeralcontainers", &got)
	var after corev1.Pod
	if err := json.Unmarshal(rec.Body.Bytes(), &after); err != nil || rec.Code != 200 {
		t.Fatalf("put %d %v", rec.Code, err)
	}
	if after.Spec.Containers[0].Image != "i" || len(after.Spec.EphemeralContainers) != 3 {
		t.Errorf("after %+v", after.Spec)
	}
}

func TestValidateEphemeral(t *testing.T) {
	yes := corev1.ContainerRestartPolicyAlways
	ec := func(mod func(c *corev1.EphemeralContainerCommon)) *corev1.PodSpec {
		c := corev1.EphemeralContainerCommon{Name: "d", Image: "i", ImagePullPolicy: corev1.PullIfNotPresent}
		mod(&c)
		return &corev1.PodSpec{EphemeralContainers: []corev1.EphemeralContainer{{EphemeralContainerCommon: c}}}
	}
	tests := []struct {
		name string
		spec *corev1.PodSpec
		errs int
	}{
		{"fine", ec(func(*corev1.EphemeralContainerCommon) {}), 0},
		{"probe", ec(func(c *corev1.EphemeralContainerCommon) { c.ReadinessProbe = &corev1.Probe{} }), 1},
		{"lifecycle and restart policy", ec(func(c *corev1.EphemeralContainerCommon) {
			c.Lifecycle, c.RestartPolicy = &corev1.Lifecycle{}, &yes
		}), 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := validateEphemeral(tt.spec, field.NewPath("spec"), sets.New[string]()); len(got) != tt.errs {
				t.Errorf("errors %v, want %d", got, tt.errs)
			}
		})
	}
	target := ec(func(*corev1.EphemeralContainerCommon) {})
	target.EphemeralContainers[0].TargetContainerName = "missing"
	if errs := validateEphemeral(target, field.NewPath("spec"), sets.New("c")); len(errs) != 1 {
		t.Errorf("a missing target: %v", errs)
	}
	if ephemeralAdded([]corev1.EphemeralContainer{{}}, nil) {
		t.Error("removing one passed")
	}
}
