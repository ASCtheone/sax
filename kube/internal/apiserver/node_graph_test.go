package apiserver

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Every way a pod names a secret, config map, claim or account.
func TestPodUses(t *testing.T) {
	sel := func(name string) corev1.LocalObjectReference { return corev1.LocalObjectReference{Name: name} }
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p"}, Spec: corev1.PodSpec{
		ServiceAccountName: "robot",
		ImagePullSecrets:   []corev1.LocalObjectReference{sel("pull")},
		Volumes: []corev1.Volume{
			{Name: "s", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "vol-secret"}}},
			{Name: "c", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: sel("vol-cm")}}},
			{Name: "pvc", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "claim"}}},
			{Name: "eph", VolumeSource: corev1.VolumeSource{Ephemeral: &corev1.EphemeralVolumeSource{}}},
			{Name: "csi", VolumeSource: corev1.VolumeSource{CSI: &corev1.CSIVolumeSource{Driver: "d", NodePublishSecretRef: &corev1.LocalObjectReference{Name: "csi-secret"}}}},
			{Name: "proj", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{
				{Secret: &corev1.SecretProjection{LocalObjectReference: sel("proj-secret")}},
				{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: sel("kube-root-ca.crt")}},
			}}}},
		},
		InitContainers: []corev1.Container{{Name: "i", EnvFrom: []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: sel("init-from")}}}}},
		Containers: []corev1.Container{{Name: "c", EnvFrom: []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: sel("from-cm")}}},
			Env: []corev1.EnvVar{{Name: "plain", Value: "x"},
				{Name: "a", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: sel("env-secret"), Key: "k"}}},
				{Name: "b", ValueFrom: &corev1.EnvVarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{LocalObjectReference: sel("env-cm"), Key: "k"}}}}}},
		EphemeralContainers: []corev1.EphemeralContainer{{EphemeralContainerCommon: corev1.EphemeralContainerCommon{Name: "e",
			Env: []corev1.EnvVar{{Name: "e", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: sel("debug-secret")}}}}}}},
	}}
	for _, c := range []struct {
		kind int
		name string
	}{
		{refServiceAccount, "robot"}, {refSecret, "pull"}, {refSecret, "vol-secret"}, {refConfigMap, "vol-cm"},
		{refClaim, "claim"}, {refClaim, "p-eph"}, {refSecret, "csi-secret"}, {refSecret, "proj-secret"},
		{refConfigMap, "kube-root-ca.crt"}, {refSecret, "init-from"}, {refConfigMap, "from-cm"},
		{refSecret, "env-secret"}, {refConfigMap, "env-cm"}, {refSecret, "debug-secret"},
	} {
		if !podUses(p, c.kind, c.name) {
			t.Errorf("doesn't use %d %s", c.kind, c.name)
		}
	}
	for _, c := range []struct {
		kind int
		name string
	}{{refSecret, "vol-cm"}, {refConfigMap, "vol-secret"}, {refSecret, "nope"}, {refClaim, "eph"}, {refSecret, ""}} {
		if podUses(p, c.kind, c.name) {
			t.Errorf("uses %d %q", c.kind, c.name)
		}
	}
}

// The cache relists once its watch breaks (the store compacted, closed).
func TestObjectCacheFollows(t *testing.T) {
	s, h := testServer(t)
	c := newObjectCache(s, s.byGV[corev1.SchemeGroupVersion]["pods"], t.Logf)
	rev, err := c.list()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.follow(ctx, rev); close(done) }()
	expect(t, do(t, h, "POST", "/api/v1/namespaces/default/pods", map[string]any{"metadata": map[string]any{"name": "p"},
		"spec": map[string]any{"containers": []any{map[string]any{"name": "c", "image": "busybox"}}}}), 201, "")
	for i := 0; len(c.in("default")) != 1; i++ {
		if i > 200 {
			t.Fatal("never cached")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(c.stored("default")) != 1 || len(c.in("other")) != 0 {
		t.Fatal("stored")
	}
	cancel()
	<-done
}
