package agent

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestImagePullPolicy(t *testing.T) {
	tests := []struct {
		ref    string
		policy corev1.PullPolicy
		want   corev1.PullPolicy
	}{
		{"kitten:1.0", "", corev1.PullIfNotPresent},
		{"registry:5000/kitten", "", corev1.PullAlways},
		{"kitten:latest", "", corev1.PullAlways},
		{"kitten@sha256:abc", "", corev1.PullIfNotPresent},
		{"kitten:latest", corev1.PullNever, corev1.PullNever},
	}
	for _, tt := range tests {
		if got := imagePullPolicy(&corev1.ImageVolumeSource{Reference: tt.ref, PullPolicy: tt.policy}); got != tt.want {
			t.Errorf("%s %q: %s, want %s", tt.ref, tt.policy, got, tt.want)
		}
	}
}

// The engine fills a volume from an image's export; one that has files
// already is left as it is.
func TestDockerFillVolumeFromImage(t *testing.T) {
	d, e := serveDocker(t)
	ctx := context.Background()
	if err := e.FillVolumeFromImage(ctx, "v1", "kitten:1"); err != nil {
		t.Fatal(err)
	}
	if string(d.tar) != "IMAGE TAR" {
		t.Errorf("imported %q", d.tar)
	}
	if body := d.body["POST /containers/create"]; body["Image"] != "kitten:1" {
		t.Errorf("create %v", body)
	}
	if !slices.Contains(d.reqs, "DELETE /containers/c1?force=1&v=1") {
		t.Errorf("the helper container stays: %v", d.reqs)
	}
	if err := e.FillVolumeFromImage(ctx, "full", "kitten:1"); err != nil {
		t.Errorf("a filled volume: %v", err)
	}
	if err := e.FillVolumeFromImage(ctx, "broken", "kitten:1"); err == nil || !strings.Contains(err.Error(), "disk on fire") {
		t.Errorf("a failing import: %v", err)
	}
}

// An image volume is the image's files, pulled by its policy, mounted
// read-only.
func TestImageVolume(t *testing.T) {
	e := start(t)
	e.engine.images["kitten:1"] = true
	p := simple("iv", "app")
	p.Spec.Volumes = []corev1.Volume{{Name: "volume", VolumeSource: corev1.VolumeSource{Image: &corev1.ImageVolumeSource{Reference: "kitten:1", PullPolicy: corev1.PullAlways}}}}
	p.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "volume", MountPath: "/volume"}}
	e.create(p)
	e.waitPod("iv", "running", phase(corev1.PodRunning))
	e.engine.mu.Lock()
	pulled := slices.Contains(e.engine.pulls, "kitten:1")
	var files map[string]string
	for name, v := range e.engine.volumes {
		if strings.HasSuffix(name, "volume") {
			files = v.files
		}
	}
	e.engine.mu.Unlock()
	if !pulled || files["from"] != "kitten:1" {
		t.Fatalf("pulled %v, files %v", pulled, files)
	}
	specs := e.engine.running("c0")
	if len(specs) != 1 || !slices.ContainsFunc(specs[0].Binds, func(b string) bool { return strings.HasSuffix(b, ":/volume:ro") }) {
		t.Fatalf("binds %+v", specs)
	}
}

// An image volume whose image can't be pulled keeps the pod's containers
// waiting, saying why.
func TestImageVolumeMissing(t *testing.T) {
	e := start(t)
	p := simple("im", "app")
	p.Spec.Volumes = []corev1.Volume{{Name: "v", VolumeSource: corev1.VolumeSource{Image: &corev1.ImageVolumeSource{Reference: "missing:1"}}}}
	e.create(p)
	e.waitPod("im", "waiting", func(p *corev1.Pod) error {
		cs := p.Status.ContainerStatuses
		if len(cs) != 1 || cs[0].State.Waiting == nil || !strings.Contains(cs[0].State.Waiting.Message, "pull missing:1") {
			return fmt.Errorf("statuses %+v", cs)
		}
		return nil
	})
}
