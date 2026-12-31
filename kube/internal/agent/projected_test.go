package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// tokenObjects are ConfigMaps and Secrets in memory, and a token issuer
// that counts what it was asked.
type tokenObjects struct {
	cms     map[string]*corev1.ConfigMap
	secrets map[string]*corev1.Secret
	asked   []*authenticationv1.TokenRequest
	now     func() time.Time
	fail    error
}

func (o *tokenObjects) ConfigMap(_ context.Context, ns, name string) (*corev1.ConfigMap, error) {
	if cm := o.cms[ns+"/"+name]; cm != nil {
		return cm, nil
	}
	return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, name)
}

func (o *tokenObjects) Secret(_ context.Context, ns, name string) (*corev1.Secret, error) {
	if s := o.secrets[ns+"/"+name]; s != nil {
		return s, nil
	}
	return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, name)
}

func (o *tokenObjects) RuntimeHandler(context.Context, string) (string, error) {
	return RuntimeRunc, nil
}
func (o *tokenObjects) Services(context.Context, string) ([]corev1.Service, error) {
	return nil, nil
}
func (o *tokenObjects) ClaimVolume(context.Context, string, string) (*corev1.PersistentVolume, error) {
	return nil, errors.New("no claims")
}

func (o *tokenObjects) ServiceAccountToken(_ context.Context, ns, sa string, req *authenticationv1.TokenRequest) (*authenticationv1.TokenRequest, error) {
	if o.fail != nil {
		return nil, o.fail
	}
	o.asked = append(o.asked, req)
	out := req.DeepCopy()
	out.Status = authenticationv1.TokenRequestStatus{Token: fmt.Sprintf("token-%s-%s-%d", ns, sa, len(o.asked)),
		ExpirationTimestamp: metav1.NewTime(o.now().Add(time.Duration(*req.Spec.ExpirationSeconds) * time.Second))}
	return out, nil
}

func projectedPod() *corev1.Pod {
	exp, mode := int64(3607), int32(0o640)
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team", UID: "uid-1", Labels: map[string]string{"app": "web"}},
		Spec: corev1.PodSpec{ServiceAccountName: "robot", NodeName: "n1", Volumes: []corev1.Volume{{Name: "kube-api-access-abcde",
			VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{DefaultMode: &mode, Sources: []corev1.VolumeProjection{
				{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "token", ExpirationSeconds: &exp, Audience: "vault"}},
				{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "kube-root-ca.crt"},
					Items: []corev1.KeyToPath{{Key: "ca.crt", Path: "ca.crt"}}}},
				{Secret: &corev1.SecretProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "creds"}}},
				{DownwardAPI: &corev1.DownwardAPIProjection{Items: []corev1.DownwardAPIVolumeFile{
					{Path: "namespace", FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.namespace"}},
					{Path: "labels/app", FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.labels['app']"}}}}},
			}}}}}}}
}

func TestProjectedVolume(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	objs := &tokenObjects{now: func() time.Time { return now },
		cms:     map[string]*corev1.ConfigMap{"team/kube-root-ca.crt": {Data: map[string]string{"ca.crt": "CA"}}},
		secrets: map[string]*corev1.Secret{"team/creds": {Data: map[string][]byte{"user": []byte("u")}}}}
	e := newFakeEngine()
	v := newVolumes(e, objs, nil)
	v.tokens = newPodTokens(func() time.Time { return now })
	p := projectedPod()
	if err := v.ensure(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	vol := e.volumes[volumeName(p, "kube-api-access-abcde")]
	if vol == nil {
		t.Fatal("no volume")
	}
	want := map[string]string{"token": "token-team-robot-1", "ca.crt": "CA", "user": "u", "namespace": "team", "labels/app": "web"}
	for f, data := range want {
		if vol.files[f] != data+" 640" { // the fake keeps each file as "DATA MODE"
			t.Errorf("%s = %q, want %q (files %v)", f, vol.files[f], data, vol.files)
		}
	}
	req := objs.asked[0]
	if req.Spec.Audiences[0] != "vault" || *req.Spec.ExpirationSeconds != 3607 || req.Spec.BoundObjectRef.Name != "web" ||
		req.Spec.BoundObjectRef.UID != "uid-1" || req.Spec.BoundObjectRef.Kind != "Pod" {
		t.Fatalf("asked %+v", req.Spec)
	}
	// the token is kept until 80% of its life is gone, then renewed
	now = now.Add(30 * time.Minute)
	if err := v.ensure(context.Background(), p); err != nil || len(objs.asked) != 1 {
		t.Fatalf("renewed too soon: %v %d", err, len(objs.asked))
	}
	now = now.Add(20 * time.Minute)
	if err := v.ensure(context.Background(), p); err != nil || len(objs.asked) != 2 {
		t.Fatalf("not renewed: %v %d", err, len(objs.asked))
	}
	if vol.files["token"] != "token-team-robot-2 640" {
		t.Fatalf("the volume's token: %q", vol.files["token"])
	}
	// a token that can't be had keeps the pod waiting
	objs.fail = errors.New("forbidden")
	now = now.Add(2 * time.Hour)
	if err := v.ensure(context.Background(), p); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("a failed token: %v", err)
	}
}

func TestProjectedSources(t *testing.T) {
	objs := &tokenObjects{now: time.Now}
	p := projectedPod()
	src := p.Spec.Volumes[0].Projected
	v := newVolumes(newFakeEngine(), objs, nil)
	// a missing ConfigMap is an error, unless optional
	if _, err := v.projectedFiles(context.Background(), p, "v", src); err == nil {
		t.Fatal("no CA: no error")
	}
	yes := true
	src.Sources[1].ConfigMap.Optional, src.Sources[2].Secret.Optional = &yes, &yes
	files, err := v.projectedFiles(context.Background(), p, "v", src)
	if err != nil || files["token"].mode != 0o640 {
		t.Fatalf("%v %v", files, err)
	}
	// resource fields aren't supported; a downward API volume of its own
	src.Sources[3].DownwardAPI.Items = append(src.Sources[3].DownwardAPI.Items, corev1.DownwardAPIVolumeFile{Path: "cpu",
		ResourceFieldRef: &corev1.ResourceFieldSelector{Resource: "limits.cpu"}})
	if _, err := v.projectedFiles(context.Background(), p, "v", src); err == nil {
		t.Fatal("a resource field: no error")
	}
	files, err = downwardFiles(p, []corev1.DownwardAPIVolumeFile{{Path: "name", FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"}}}, nil, nil)
	if err != nil || string(files["name"].data) != "web" || files["name"].mode != 0o644 {
		t.Fatalf("%v %v", files, err)
	}
	if _, err := downwardFiles(p, []corev1.DownwardAPIVolumeFile{{Path: "../x", FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"}}}, nil, nil); err == nil {
		t.Fatal("a path out of the volume")
	}
	// an engine without tokens (not the API server's objects)
	plain := newVolumes(newFakeEngine(), fakeObjectsWithoutTokens{objs}, nil)
	if _, err := plain.projectedFiles(context.Background(), p, "v", src); err == nil {
		t.Fatal("tokens without an issuer")
	}
}

type fakeObjectsWithoutTokens struct{ *tokenObjects }

func (fakeObjectsWithoutTokens) ServiceAccountToken() {}

func TestMountsProjected(t *testing.T) {
	p := projectedPod()
	c := &corev1.Container{Name: "c", VolumeMounts: []corev1.VolumeMount{{Name: "kube-api-access-abcde", MountPath: "/var/run/secrets/kubernetes.io/serviceaccount"}}}
	binds, _, err := mounts(p, c, nil, nil)
	if err != nil || len(binds) != 1 || !strings.HasSuffix(binds[0], ":/var/run/secrets/kubernetes.io/serviceaccount:ro") {
		t.Fatalf("%v %v", binds, err)
	}
}
