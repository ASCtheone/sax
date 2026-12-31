package apiserver

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilrand "k8s.io/apimachinery/pkg/util/rand"
)

// Where a pod finds its service account's token, its cluster's CA and
// its namespace, as in Kubernetes.
const (
	ServiceAccountMountPath = "/var/run/secrets/kubernetes.io/serviceaccount"
	RootCAConfigMap         = "kube-root-ca.crt"
	defaultServiceAccount   = "default"
	// podTokenSeconds is the kubelet's: an hour and a bit, which marks
	// the token as one the node refreshes
	podTokenSeconds = 3607
)

// serviceAccountAdmission is Kubernetes' ServiceAccount admission: a new
// pod runs as "default" unless it names an account, and gets a
// kube-api-access volume (a token for its account, the cluster's CA and
// its namespace) mounted in every container, unless the pod or its
// account turns automountServiceAccountToken off. It doesn't refuse a
// pod whose account doesn't exist yet (a namespace's "default" comes a
// moment after the namespace): its node waits for the token.
type serviceAccountAdmission struct{ s *Server }

func (a serviceAccountAdmission) Mutate(_ context.Context, req AdmissionRequest) (runtime.Object, error) {
	in, ok := req.Object.(*corev1.Pod)
	if !ok || req.Operation != OpCreate || req.Subresource != "" {
		return nil, nil
	}
	p := in.DeepCopy()
	if p.Spec.ServiceAccountName == "" {
		p.Spec.ServiceAccountName = p.Spec.DeprecatedServiceAccount
	}
	if p.Spec.ServiceAccountName == "" {
		p.Spec.ServiceAccountName = defaultServiceAccount
	}
	p.Spec.DeprecatedServiceAccount = p.Spec.ServiceAccountName
	if a.automount(p) {
		mountToken(p)
	}
	return p, nil
}

func (serviceAccountAdmission) Validate(context.Context, AdmissionRequest) error { return nil }

// automount is whether p gets a token: its own say, else its account's.
func (a serviceAccountAdmission) automount(p *corev1.Pod) bool {
	if p.Spec.AutomountServiceAccountToken != nil {
		return *p.Spec.AutomountServiceAccountToken
	}
	obj, err := a.s.getStored(a.s.byGV[corev1.SchemeGroupVersion]["serviceaccounts"], p.Namespace, p.Spec.ServiceAccountName)
	if err != nil {
		return true
	}
	sa := obj.(*corev1.ServiceAccount)
	return sa.AutomountServiceAccountToken == nil || *sa.AutomountServiceAccountToken
}

// mountToken adds the kube-api-access volume, and mounts it in the
// containers that have nothing at its path.
func mountToken(p *corev1.Pod) {
	name := "kube-api-access-" + utilrand.String(5)
	exp, mode := int64(podTokenSeconds), int32(0o644)
	p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
		DefaultMode: &mode,
		Sources: []corev1.VolumeProjection{
			{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "token", ExpirationSeconds: &exp}},
			{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: RootCAConfigMap},
				Items: []corev1.KeyToPath{{Key: "ca.crt", Path: "ca.crt"}}}},
			{DownwardAPI: &corev1.DownwardAPIProjection{Items: []corev1.DownwardAPIVolumeFile{{Path: "namespace",
				FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.namespace"}}}}},
		},
	}}})
	mount := corev1.VolumeMount{Name: name, ReadOnly: true, MountPath: ServiceAccountMountPath}
	for _, cs := range [][]corev1.Container{p.Spec.InitContainers, p.Spec.Containers} {
		for i := range cs {
			if !hasMountAt(cs[i].VolumeMounts, ServiceAccountMountPath) {
				cs[i].VolumeMounts = append(cs[i].VolumeMounts, mount)
			}
		}
	}
}

func hasMountAt(mounts []corev1.VolumeMount, path string) bool {
	for _, m := range mounts {
		if m.MountPath == path {
			return true
		}
	}
	return false
}
