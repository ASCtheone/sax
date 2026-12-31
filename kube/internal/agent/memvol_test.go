package agent

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Memory-backed emptyDirs are one tmpfs per pod where the node can mount
// it (Linux, root); elsewhere each container gets its own.
func TestMemoryVolumes(t *testing.T) {
	limit := resource.MustParse("1Mi")
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: "u1"}, Spec: corev1.PodSpec{Volumes: []corev1.Volume{
		{Name: "mem", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory, SizeLimit: &limit}}},
		{Name: "disk", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
	}}}
	a := &Agent{opts: Options{Logf: t.Logf}}
	if got := a.memoryVolumes(p); len(got) != 0 {
		t.Errorf("no data dir: %v", got)
	}
	a.opts.DataDir = t.TempDir()
	got := a.memoryVolumes(p)
	canMount := runtime.GOOS == "linux" && os.Geteuid() == 0
	if canMount != (got["mem"] != "") || got["disk"] != "" {
		t.Fatalf("mounted %v (can mount: %v)", got, canMount)
	}
	if canMount {
		if !mounted(got["mem"]) {
			t.Fatalf("%s isn't a mount", got["mem"])
		}
		if err := os.WriteFile(filepath.Join(got["mem"], "f"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if again := a.memoryVolumes(p); again["mem"] != got["mem"] {
			t.Errorf("mounted again: %v", again)
		}
		if _, err := os.Stat(filepath.Join(got["mem"], "f")); err != nil {
			t.Errorf("a second mount hid the files: %v", err)
		}
	}
	if err := a.unmountMemory("u1"); err != nil {
		t.Fatal(err)
	}
	if canMount && mounted(got["mem"]) {
		t.Errorf("still mounted")
	}
	if err := a.unmountMemory("nothing"); err != nil {
		t.Errorf("a pod without memory volumes: %v", err)
	}
}

func TestWithHostIP(t *testing.T) {
	p := &corev1.Pod{}
	got := withHostIP(p, "192.0.2.1")
	if got.Status.HostIP != "192.0.2.1" || len(got.Status.HostIPs) != 1 || p.Status.HostIP != "" {
		t.Errorf("%+v (the pod: %+v)", got.Status, p.Status)
	}
	if withHostIP(got, "192.0.2.2") != got || withHostIP(p, "") != p {
		t.Error("kept as it is")
	}
}

func TestMemoryVolumeShared(t *testing.T) {
	e := start(t)
	e.engine.images["app"] = true
	p := simple("mem", "app", "app")
	p.Spec.Volumes = []corev1.Volume{{Name: "m", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}}}
	for i := range p.Spec.Containers {
		p.Spec.Containers[i].VolumeMounts = []corev1.VolumeMount{{Name: "m", MountPath: "/m"}}
	}
	pod := e.create(p)
	t.Cleanup(func() { _ = e.agent.unmountMemory(pod.UID) })
	e.waitPod("mem", "running", phase(corev1.PodRunning))
	s := e.engine.running("c0")[0]
	if runtime.GOOS == "linux" && os.Geteuid() == 0 {
		if want := e.agent.memoryDir(pod.UID, "m") + ":/m"; !slices.Contains(s.Binds, want) || len(s.Tmpfs) != 0 {
			t.Errorf("binds %v, want %s", s.Binds, want)
		}
	} else if s.Tmpfs["/m"] != "rw" {
		t.Errorf("tmpfs %v", s.Tmpfs)
	}
}

// unmountAll unmounts the pods' memory volumes the agent left under
// dataDir, for the test's directory to go.
func unmountAll(t *testing.T, dataDir string) {
	dirs, _ := filepath.Glob(filepath.Join(dataDir, "pods", "*", "memory", "*"))
	for _, d := range dirs {
		if err := unmountTmpfs(d); err != nil {
			t.Error(err)
		}
	}
}
