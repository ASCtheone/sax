package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func (e *env) volume(name, path, onNode string, edit func(*corev1.PersistentVolume)) {
	e.t.Helper()
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: map[string]string{provisionedByAnnotation: localPathProvisioner}},
		Spec: corev1.PersistentVolumeSpec{
			Capacity:    corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, PersistentVolumeReclaimPolicy: corev1.PersistentVolumeReclaimDelete,
			PersistentVolumeSource: corev1.PersistentVolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: path}},
			NodeAffinity: &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
				MatchExpressions: []corev1.NodeSelectorRequirement{{Key: corev1.LabelHostname, Operator: corev1.NodeSelectorOpIn, Values: []string{onNode}}}}}}},
			ClaimRef: &corev1.ObjectReference{Namespace: "default", Name: "c-" + name, UID: "gone"},
		}}
	if edit != nil {
		edit(pv)
	}
	out, err := e.client.CoreV1().PersistentVolumes().Create(e.ctx, pv, metav1.CreateOptions{})
	if err != nil {
		e.t.Fatal(err)
	}
	out.Status.Phase = corev1.VolumeReleased
	if _, err := e.client.CoreV1().PersistentVolumes().UpdateStatus(e.ctx, out, metav1.UpdateOptions{}); err != nil {
		e.t.Fatal(err)
	}
}

func TestReclaimLocalPath(t *testing.T) {
	e := start(t)
	base := t.TempDir()
	dir := func(name string) string {
		d := filepath.Join(base, name+"_default_c-"+name)
		if err := os.MkdirAll(filepath.Join(d, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		return d
	}
	// a pod here still mounts pvc-4's claim
	p := simple("user", "busybox")
	p.Spec.Volumes = []corev1.Volume{{Name: "d", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "c-pvc-4"}}}}
	e.create(p)
	e.waitPod("user", "seen", func(p *corev1.Pod) error {
		if len(p.Status.ContainerStatuses) == 0 {
			return fmt.Errorf("not yet")
		}
		return nil
	})
	gone := dir("pvc-1")
	e.volume("pvc-1", gone, node, nil)
	keep := map[string]string{"pvc-2": dir("pvc-2"), "pvc-3": dir("pvc-3"), "pvc-4": dir("pvc-4"), "pvc-5": filepath.Join(base, "elsewhere")}
	e.volume("pvc-2", keep["pvc-2"], "node-2", nil) // another node's
	e.volume("pvc-3", keep["pvc-3"], node, func(pv *corev1.PersistentVolume) {
		pv.Spec.PersistentVolumeReclaimPolicy = corev1.PersistentVolumeReclaimRetain
	})
	e.volume("pvc-4", keep["pvc-4"], node, nil)
	e.volume("pvc-5", keep["pvc-5"], node, nil) // not its directory
	e.eventually("pvc-1 deleted", func() error {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			return fmt.Errorf("its directory: %v", err)
		}
		if _, err := e.client.CoreV1().PersistentVolumes().Get(e.ctx, "pvc-1", metav1.GetOptions{}); err == nil {
			return fmt.Errorf("still there")
		}
		return nil
	})
	l, err := e.client.CoreV1().PersistentVolumes().List(e.ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, pv := range l.Items {
		left = append(left, pv.Name)
	}
	if !slices.Equal(left, []string{"pvc-2", "pvc-3", "pvc-4", "pvc-5"}) {
		t.Fatalf("volumes left %v", left)
	}
	for name, d := range keep {
		if _, err := os.Stat(d); err != nil && name != "pvc-5" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestClaimMounts(t *testing.T) {
	e := start(t)
	data := filepath.Join(t.TempDir(), "k", "data") // made at the pod's start
	e.volume("data", data, node, func(pv *corev1.PersistentVolume) { pv.Spec.ClaimRef = nil })
	claim := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: "default"},
		Spec: corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, VolumeName: "data",
			Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}}}}
	claim, err := e.client.CoreV1().PersistentVolumeClaims("default").Create(e.ctx, claim, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	p := simple("db", "postgres")
	p.Spec.Volumes = []corev1.Volume{
		{Name: "d", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data"}}},
		{Name: "ro", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data", ReadOnly: true}}},
	}
	p.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "d", MountPath: "/var/lib/db"}, {Name: "ro", MountPath: "/ro"}}
	e.create(p)
	// not bound yet: it waits
	e.waitPod("db", "waiting for its claim", func(p *corev1.Pod) error {
		if len(p.Status.ContainerStatuses) == 0 || p.Status.ContainerStatuses[0].State.Waiting == nil {
			return fmt.Errorf("%+v", p.Status.ContainerStatuses)
		}
		return nil
	})
	claim.Status.Phase = corev1.ClaimBound
	if _, err := e.client.CoreV1().PersistentVolumeClaims("default").UpdateStatus(e.ctx, claim, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	e.waitPod("db", "running", phase(corev1.PodRunning))
	specs := e.engine.running("c0")
	if len(specs) != 1 || !slices.Equal(withoutAgentFiles(specs[0].Binds), []string{data + ":/var/lib/db", data + ":/ro:ro"}) {
		t.Fatalf("binds %+v", specs)
	}
	// a local-path volume's directory is open to the pod's user
	if fi, err := os.Stat(data); err != nil || fi.Mode().Perm() != 0o777 {
		t.Fatalf("its directory: %v %v", fi, err)
	}
}

func TestMakeLocalPathDir(t *testing.T) {
	base := t.TempDir()
	mine := filepath.Join(base, "mine")
	if err := os.Mkdir(mine, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := makeLocalPathDir(mine); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(mine); fi.Mode().Perm() != 0o700 {
		t.Errorf("an existing directory changed: %v", fi.Mode())
	}
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := makeLocalPathDir(filepath.Join(file, "under")); err == nil {
		t.Error("a directory under a file")
	}
}
