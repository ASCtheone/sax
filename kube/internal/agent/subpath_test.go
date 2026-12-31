package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestSubPathOf(t *testing.T) {
	vars := map[string]string{"POD": "web-1", "UP": "..", "ABS": "/tmp", "EMPTY": ""}
	for _, tc := range []struct {
		m       corev1.VolumeMount
		want    string
		wantErr string
	}{
		{corev1.VolumeMount{}, "", ""},
		{corev1.VolumeMount{SubPath: "a/b"}, "a/b", ""},
		{corev1.VolumeMount{SubPathExpr: "logs/$(POD)"}, "logs/web-1", ""},
		{corev1.VolumeMount{SubPathExpr: "$$x"}, "$x", ""},
		{corev1.VolumeMount{SubPathExpr: "$(UP)"}, "", "'..'"},
		{corev1.VolumeMount{SubPathExpr: "$(ABS)"}, "", "absolute"},
		{corev1.VolumeMount{SubPathExpr: "$(NOPE)/$(EMPTY)"}, "", "missing value for EMPTY, NOPE"},
		{corev1.VolumeMount{SubPath: "a/../../b"}, "", "'..'"},
	} {
		got, err := subPathOf(tc.m, vars)
		if got != tc.want || (tc.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
			t.Errorf("%+v: %q %v, want %q %q", tc.m, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestSubPathDir(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o777); err != nil {
		t.Fatal(err)
	}
	got, err := subPathDir(root, "a/b")
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(got); err != nil || !fi.IsDir() || fi.Mode().Perm()&0o700 != 0o700 {
		t.Fatalf("made %s: %v %v", got, fi, err)
	}
	if err := os.WriteFile(filepath.Join(root, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := subPathDir(root, "f"); err != nil || filepath.Base(got) != "f" {
		t.Errorf("a file: %q %v", got, err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "out")); err != nil {
		t.Fatal(err)
	}
	if _, err := subPathDir(root, "out"); err == nil || !strings.Contains(err.Error(), "leaves") {
		t.Errorf("a link out of the volume: %v", err)
	}
	if _, err := subPathDir(filepath.Join(root, "missing"), "x"); err == nil {
		t.Error("a missing root passed")
	}
}

func TestSubPathMounts(t *testing.T) {
	e := startWith(t, func(e *env) { e.engine.volRoot = t.TempDir() })
	e.engine.images["app"] = true
	host := t.TempDir()
	p := simple("sub", "app")
	p.Spec.Volumes = []corev1.Volume{
		{Name: "work", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		{Name: "host", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: host}}},
	}
	p.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "POD", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"}}}}
	p.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{
		{Name: "work", MountPath: "/logs", SubPathExpr: "$(POD)"},
		{Name: "host", MountPath: "/h", SubPath: "x", ReadOnly: true},
	}
	pod := e.create(p)
	e.waitPod("sub", "running", phase(corev1.PodRunning))
	binds := withoutAgentFiles(e.engine.running("c0")[0].Binds)
	realHost, _ := filepath.EvalSymlinks(host)
	work, _ := filepath.EvalSymlinks(filepath.Join(e.engine.volRoot, volumeName(pod, "work")))
	want := []string{filepath.Join(work, "sub") + ":/logs", filepath.Join(realHost, "x") + ":/h:ro"}
	if strings.Join(binds, " ") != strings.Join(want, " ") {
		t.Errorf("binds %v, want %v", binds, want)
	}

	bad := simple("bad", "app")
	bad.Spec.Volumes = p.Spec.Volumes[:1]
	bad.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "work", MountPath: "/x", SubPathExpr: "$(NOPE)"}}
	e.create(bad)
	e.waitPod("bad", "a config error", func(p *corev1.Pod) error {
		if cs := p.Status.ContainerStatuses; len(cs) == 0 || cs[0].State.Waiting == nil || cs[0].State.Waiting.Reason != "CreateContainerConfigError" {
			return fmt.Errorf("%+v", cs)
		}
		return nil
	})
	if err := e.client.CoreV1().Pods("default").Delete(e.ctx, "bad", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestVolumeRootsWithoutEngineDir(t *testing.T) {
	e := start(t) // the fake engine has no volume directories
	e.engine.images["app"] = true
	p := simple("noroot", "app")
	p.Spec.Volumes = []corev1.Volume{{Name: "work", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}}}
	p.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "work", MountPath: "/x", SubPath: "a"}}
	e.create(p)
	e.waitPod("noroot", "a config error", func(p *corev1.Pod) error {
		if cs := p.Status.ContainerStatuses; len(cs) == 0 || cs[0].State.Waiting == nil || cs[0].State.Waiting.Reason != "CreateContainerConfigError" {
			return fmt.Errorf("%+v", cs)
		}
		return nil
	})
	if !engineVolume(&corev1.Volume{VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{}}}) ||
		engineVolume(&corev1.Volume{VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{}}}) {
		t.Error("engineVolume")
	}
}
