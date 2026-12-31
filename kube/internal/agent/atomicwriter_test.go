package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func readVolume(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name()[:1] == "." {
			continue
		}
		_ = filepath.Walk(filepath.Join(dir, e.Name()), func(p string, fi os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if fi.Mode()&os.ModeSymlink != 0 {
				real, err := filepath.EvalSymlinks(p)
				if err != nil {
					return err
				}
				if st, err := os.Stat(real); err == nil && st.IsDir() {
					return filepath.Walk(real, func(q string, qi os.FileInfo, err error) error {
						if err == nil && !qi.IsDir() {
							rel, _ := filepath.Rel(real, q)
							b, _ := os.ReadFile(q)
							out[filepath.Join(e.Name(), rel)] = string(b)
						}
						return err
					})
				}
			}
			if b, err := os.ReadFile(p); err == nil {
				rel, _ := filepath.Rel(dir, p)
				out[rel] = string(b)
			}
			return nil
		})
	}
	return out
}

func TestWriteAtomic(t *testing.T) {
	dir := t.TempDir()
	// what an earlier fill left: a plain file
	if err := os.WriteFile(filepath.Join(dir, "stale"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	files := map[string]file{"a": {data: []byte("1"), mode: 0o400}, "sub/b": {data: []byte("2"), mode: 0o644}, "stale": {data: []byte("new"), mode: 0o644}}
	if err := writeAtomic(dir, files, -1); err != nil {
		t.Fatal(err)
	}
	got := readVolume(t, dir)
	if got["a"] != "1" || got["sub/b"] != "2" || got["stale"] != "new" {
		t.Fatalf("first write %v", got)
	}
	if fi, err := os.Stat(filepath.Join(dir, "a")); err != nil || fi.Mode().Perm() != 0o400 {
		t.Errorf("a's mode %v %v", fi, err)
	}
	first, _ := os.Readlink(filepath.Join(dir, dataLink))
	// an update: a changed, sub gone, c new; the old directory removed
	if err := writeAtomic(dir, map[string]file{"a": {data: []byte("3"), mode: 0o644}, "c": {data: []byte("4"), mode: 0o644}}, -1); err != nil {
		t.Fatal(err)
	}
	got = readVolume(t, dir)
	keys := make([]string, 0, len(got))
	for k := range got {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if got["a"] != "3" || got["c"] != "4" || len(got) != 2 {
		t.Fatalf("update %v (%v)", got, keys)
	}
	if _, err := os.Stat(filepath.Join(dir, first)); !os.IsNotExist(err) {
		t.Errorf("the old files stayed: %v", err)
	}
	if target, _ := os.Readlink(filepath.Join(dir, "a")); target != filepath.Join(dataLink, "a") {
		t.Errorf("a links to %q", target)
	}
	if err := writeAtomic(filepath.Join(dir, "missing"), files, -1); err == nil {
		t.Error("a missing volume directory passed")
	}
	if err := writeAtomic(t.TempDir(), map[string]file{"x": {data: nil, mode: 0o644}}, os.Getgid()); err != nil {
		t.Errorf("own group: %v", err)
	}
}

func TestFsGroup(t *testing.T) {
	g := int64(1234)
	if fsGroup(&corev1.Pod{}) != -1 || fsGroup(&corev1.Pod{Spec: corev1.PodSpec{SecurityContext: &corev1.PodSecurityContext{FSGroup: &g}}}) != 1234 {
		t.Error("fsGroup")
	}
}

// ConfigMap volumes are written in place, through ..data, where the
// engine gives the volume's directory: an update reaches running pods.
func TestConfigMapVolumeUpdatesInPlace(t *testing.T) {
	e := startWith(t, func(e *env) { e.engine.volRoot = t.TempDir() })
	e.engine.images["app"] = true
	cm := &corev1.ConfigMap{}
	cm.Name, cm.Namespace, cm.Data = "cfg", "default", map[string]string{"k": "v1"}
	if _, err := e.client.CoreV1().ConfigMaps("default").Create(e.ctx, cm, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	p := simple("cmpod", "app")
	p.Spec.Volumes = []corev1.Volume{{Name: "conf", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "cfg"}}}}}
	p.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "conf", MountPath: "/conf"}}
	pod := e.create(p)
	e.waitPod("cmpod", "running", phase(corev1.PodRunning))
	dir := filepath.Join(e.engine.volRoot, volumeName(pod, "conf"))
	read := func() string { b, _ := os.ReadFile(filepath.Join(dir, "k")); return string(b) }
	if read() != "v1" {
		t.Fatalf("k = %q", read())
	}
	cm.Data["k"] = "v2"
	if _, err := e.client.CoreV1().ConfigMaps("default").Update(e.ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	e.eventually("the update reaches the volume", func() error {
		if got := read(); got != "v2" {
			return fmt.Errorf("k = %s", got)
		}
		return nil
	})
}
