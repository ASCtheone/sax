package apiserver

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func admitPod(t *testing.T, s *Server, p *corev1.Pod) *corev1.Pod {
	t.Helper()
	req := AdmissionRequest{Operation: OpCreate, Kind: corev1.SchemeGroupVersion.WithKind("Pod"), Namespace: p.Namespace, Name: p.Name, Object: p}
	out, err := serviceAccountAdmission{s: s}.Mutate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if out == nil {
		return p
	}
	return out.(*corev1.Pod)
}

func saPod(name string, edit func(*corev1.Pod)) *corev1.Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}, Spec: corev1.PodSpec{
		InitContainers: []corev1.Container{{Name: "init", Image: "busybox"}},
		Containers:     []corev1.Container{{Name: "a", Image: "busybox"}, {Name: "b", Image: "busybox"}}}}
	if edit != nil {
		edit(p)
	}
	return p
}

func TestServiceAccountAdmission(t *testing.T) {
	s, _, _, _ := tokenServer(t)
	in := saPod("p", nil)
	out := admitPod(t, s, in)
	if in.Spec.ServiceAccountName != "" || len(in.Spec.Volumes) != 0 {
		t.Fatal("the pod given was changed")
	}
	if out.Spec.ServiceAccountName != "default" || out.Spec.DeprecatedServiceAccount != "default" {
		t.Fatalf("account %q", out.Spec.ServiceAccountName)
	}
	if len(out.Spec.Volumes) != 1 || !strings.HasPrefix(out.Spec.Volumes[0].Name, "kube-api-access-") {
		t.Fatalf("volumes %+v", out.Spec.Volumes)
	}
	src := out.Spec.Volumes[0].Projected
	if src == nil || len(src.Sources) != 3 || src.Sources[0].ServiceAccountToken.ExpirationSeconds == nil ||
		*src.Sources[0].ServiceAccountToken.ExpirationSeconds != 3607 || src.Sources[0].ServiceAccountToken.Path != "token" ||
		src.Sources[1].ConfigMap.Name != "kube-root-ca.crt" || src.Sources[2].DownwardAPI.Items[0].FieldRef.FieldPath != "metadata.namespace" {
		t.Fatalf("projection %+v", src)
	}
	for _, c := range append(out.Spec.InitContainers, out.Spec.Containers...) {
		if len(c.VolumeMounts) != 1 || c.VolumeMounts[0].MountPath != ServiceAccountMountPath || !c.VolumeMounts[0].ReadOnly ||
			c.VolumeMounts[0].Name != out.Spec.Volumes[0].Name {
			t.Fatalf("%s's mounts %+v", c.Name, c.VolumeMounts)
		}
	}

	// automount off in the pod; off in the account, unless the pod says on
	off, on := false, true
	if got := admitPod(t, s, saPod("p", func(p *corev1.Pod) { p.Spec.AutomountServiceAccountToken = &off })); len(got.Spec.Volumes) != 0 {
		t.Fatal("automount off in the pod: mounted")
	}
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "quiet", Namespace: "default"}, AutomountServiceAccountToken: &off}
	if _, err := s.createStored(s.byGV[corev1.SchemeGroupVersion]["serviceaccounts"], sa); err != nil {
		t.Fatal(err)
	}
	if got := admitPod(t, s, saPod("p", func(p *corev1.Pod) { p.Spec.ServiceAccountName = "quiet" })); len(got.Spec.Volumes) != 0 {
		t.Fatal("automount off in the account: mounted")
	}
	if got := admitPod(t, s, saPod("p", func(p *corev1.Pod) {
		p.Spec.ServiceAccountName, p.Spec.AutomountServiceAccountToken = "quiet", &on
	})); len(got.Spec.Volumes) != 1 {
		t.Fatal("the pod's automount on: not mounted")
	}
	// a container with its own mount there keeps it
	got := admitPod(t, s, saPod("p", func(p *corev1.Pod) {
		p.Spec.Volumes = []corev1.Volume{{Name: "mine", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
		p.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "mine", MountPath: ServiceAccountMountPath}}
	}))
	if len(got.Spec.Containers[0].VolumeMounts) != 1 || got.Spec.Containers[0].VolumeMounts[0].Name != "mine" || len(got.Spec.Containers[1].VolumeMounts) != 1 {
		t.Fatalf("mounts %+v", got.Spec.Containers)
	}
	// updates, and other kinds, are left alone
	req := AdmissionRequest{Operation: OpUpdate, Kind: corev1.SchemeGroupVersion.WithKind("Pod"), Object: saPod("p", nil)}
	if out, err := (serviceAccountAdmission{s: s}).Mutate(context.Background(), req); out != nil || err != nil {
		t.Fatal("an update was mutated")
	}
	if err := (serviceAccountAdmission{s: s}).Validate(context.Background(), req); err != nil {
		t.Fatal(err)
	}
}
