package dashboard

import (
	"context"
	"net/http"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"
)

func forbidden(res string) error {
	return apierrors.NewForbidden(schema.GroupResource{Resource: res}, "x", errString(`User "dev" cannot do that`))
}

func workloadsRig(t *testing.T) *rig {
	return newRig(t, []runtime.Object{
		&appsv1.Deployment{ObjectMeta: meta("default", "web"), Spec: appsv1.DeploymentSpec{Replicas: ptr(int32(2)), Template: template()}},
		&appsv1.StatefulSet{ObjectMeta: meta("default", "db"), Spec: appsv1.StatefulSetSpec{Replicas: ptr(int32(1)), Template: template()}},
		&appsv1.DaemonSet{ObjectMeta: meta("default", "agent"), Spec: appsv1.DaemonSetSpec{Template: template()}},
	})
}

func TestScaleSetsReplicas(t *testing.T) {
	r := workloadsRig(t)
	ctx := context.Background()
	for _, c := range []struct{ res, name string }{{"deployments", "web"}, {"statefulsets", "db"}} {
		body := `{"ref":{"group":"apps","version":"v1","resource":"` + c.res + `","namespace":"default","name":"` + c.name + `"},"replicas":5}`
		if rec := r.do(t, http.MethodPost, "/api/scale", body, true); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", c.res, rec.Code, rec.Body)
		}
	}
	d, _ := r.kube.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
	ss, _ := r.kube.AppsV1().StatefulSets("default").Get(ctx, "db", metav1.GetOptions{})
	if *d.Spec.Replicas != 5 || *ss.Spec.Replicas != 5 {
		t.Errorf("replicas %d, %d", *d.Spec.Replicas, *ss.Spec.Replicas)
	}
}

func TestScaleRefusals(t *testing.T) {
	r := workloadsRig(t)
	ref := `{"group":"apps","version":"v1","resource":"deployments","namespace":"default","name":"web"}`
	cases := map[string]int{
		`{"ref":` + ref + `,"replicas":-1}`:   http.StatusBadRequest,
		`{"ref":` + ref + `,"replicas":5000}`: http.StatusBadRequest,
		`{"ref":{"group":"apps","version":"v1","resource":"daemonsets","namespace":"default","name":"agent"},"replicas":1}`: http.StatusBadRequest,
		`{"ref":{"version":"v1","resource":"pods","namespace":"default","name":"x"},"replicas":1}`:                          http.StatusBadRequest,
		`{"ref":{"group":"apps","version":"v1","resource":"deployments","namespace":"default","name":"gone"},"replicas":1}`: http.StatusNotFound,
		`{"ref":{"group":"apps","version":"v1","resource":"deployments"},"replicas":1}`:                                     http.StatusBadRequest,
		`not json`: http.StatusBadRequest,
	}
	for body, code := range cases {
		if rec := r.do(t, http.MethodPost, "/api/scale", body, true); rec.Code != code {
			t.Errorf("%s: %d, want %d: %s", body, rec.Code, code, rec.Body)
		}
	}
	r.kube.PrependReactor("patch", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, forbidden("deployments")
	})
	rec := r.do(t, http.MethodPost, "/api/scale", `{"ref":`+ref+`,"replicas":1}`, true)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `User \"dev\" cannot do that`) ||
		!strings.Contains(rec.Body.String(), `"reason":"Forbidden"`) {
		t.Errorf("RBAC's refusal, verbatim: %d %s", rec.Code, rec.Body)
	}
}

func TestRestartAnnotatesTheTemplate(t *testing.T) {
	r := workloadsRig(t)
	ctx := context.Background()
	for _, c := range []struct{ res, name string }{{"deployments", "web"}, {"statefulsets", "db"}, {"daemonsets", "agent"}} {
		body := `{"ref":{"group":"apps","version":"v1","resource":"` + c.res + `","namespace":"default","name":"` + c.name + `"}}`
		if rec := r.do(t, http.MethodPost, "/api/restart", body, true); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", c.res, rec.Code, rec.Body)
		}
	}
	want := "2026-12-31T12:00:00Z"
	d, _ := r.kube.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
	ss, _ := r.kube.AppsV1().StatefulSets("default").Get(ctx, "db", metav1.GetOptions{})
	ds, _ := r.kube.AppsV1().DaemonSets("default").Get(ctx, "agent", metav1.GetOptions{})
	for _, a := range []map[string]string{d.Spec.Template.Annotations, ss.Spec.Template.Annotations, ds.Spec.Template.Annotations} {
		if a[restartedAt] != want {
			t.Errorf("annotations %v", a)
		}
	}
	if *d.Spec.Replicas != 2 || d.Spec.Template.Spec.Containers[0].Image != "nginx:1" {
		t.Error("a restart changes nothing else")
	}
	for body, code := range map[string]int{
		`{"ref":{"group":"batch","version":"v1","resource":"jobs","namespace":"default","name":"x"}}`: http.StatusBadRequest,
		`{"ref":{"group":"apps","version":"v1","resource":"deployments","name":""}}`:                  http.StatusBadRequest,
		``: http.StatusBadRequest,
	} {
		if rec := r.do(t, http.MethodPost, "/api/restart", body, true); rec.Code != code {
			t.Errorf("%s: %d, want %d", body, rec.Code, code)
		}
	}
}

func TestPatchRejectsUnknownResources(t *testing.T) {
	r := workloadsRig(t)
	err := r.s.patch(context.Background(), Ref{Group: "apps", Version: "v1", Resource: "replicasets", Name: "x"}, []byte(`{}`), "replicasets")
	if err == nil {
		t.Error("replicasets are not patched here")
	}
}

func TestDeleteDeletesTheObject(t *testing.T) {
	r := newRig(t, nil, unstr(schema.GroupVersionKind{Version: "v1", Kind: "Pod"}, "default", "web-1", nil),
		gadget("default", "g", 1))
	for _, body := range []string{
		`{"ref":{"version":"v1","resource":"pods","namespace":"default","name":"web-1"}}`,
		`{"ref":{"group":"example.com","version":"v1","resource":"gadgets","namespace":"default","name":"g"}}`,
	} {
		if rec := r.do(t, http.MethodPost, "/api/delete", body, true); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	var deletes []string
	for _, a := range r.dyn.Actions() {
		if d, ok := a.(k8stesting.DeleteAction); ok {
			deletes = append(deletes, d.GetResource().Resource+"/"+d.GetNamespace()+"/"+d.GetName())
			if p := d.GetDeleteOptions().PropagationPolicy; p == nil || *p != metav1.DeletePropagationBackground {
				t.Errorf("propagation %v", p)
			}
		}
	}
	if strings.Join(deletes, ",") != "pods/default/web-1,gadgets/default/g" {
		t.Errorf("deletes %v", deletes)
	}
	r.dyn.PrependReactor("delete", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, forbidden("pods")
	})
	rec := r.do(t, http.MethodPost, "/api/delete", `{"ref":{"version":"v1","resource":"pods","namespace":"default","name":"x"}}`, true)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "cannot do that") {
		t.Errorf("refused: %d %s", rec.Code, rec.Body)
	}
}
