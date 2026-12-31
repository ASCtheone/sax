package apiserver

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestStored(t *testing.T) {
	s, _ := testServer(t)
	res := s.byGV[corev1.SchemeGroupVersion]["configmaps"]
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "default"}}
	obj, err := s.createStored(res, cm)
	if err != nil || obj.(*corev1.ConfigMap).UID == "" {
		t.Fatalf("%v %v", obj, err)
	}
	if _, err := s.createStored(res, cm); !apierrors.IsAlreadyExists(err) {
		t.Fatalf("twice: %v", err)
	}
	if _, err := s.updateStored(res, cm); !apierrors.IsBadRequest(err) {
		t.Fatalf("no resourceVersion: %v", err)
	}
	cur := obj.(*corev1.ConfigMap)
	cur.Data = map[string]string{"k": "v"}
	if _, err := s.updateStored(res, cur); err != nil {
		t.Fatal(err)
	}
	if _, err := s.updateStored(res, cur); !apierrors.IsConflict(err) {
		t.Fatalf("a stale update: %v", err)
	}
	if err := s.deleteStored(res, "default", "a"); err != nil {
		t.Fatal(err)
	}
	if err := s.deleteStored(res, "default", "a"); !apierrors.IsNotFound(err) {
		t.Fatalf("deleted twice: %v", err)
	}
	if _, err := s.getStored(res, "default", "a"); !apierrors.IsNotFound(err) {
		t.Fatalf("get: %v", err)
	}
}

// A bootstrap binding to another role is made again, to its own role.
func TestReconcileRecreatesBinding(t *testing.T) {
	s, _ := testServer(t)
	res := s.byGV[rbacv1.SchemeGroupVersion]["clusterrolebindings"]
	b := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "system:node"},
		RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "view"}}
	if _, err := s.createStored(res, b); err != nil {
		t.Fatal(err)
	}
	if err := s.reconcileBootstrapPolicy(); err != nil {
		t.Fatal(err)
	}
	obj, err := s.getStored(res, "", "system:node")
	if err != nil || obj.(*rbacv1.ClusterRoleBinding).RoleRef.Name != "system:node" {
		t.Fatalf("%v %v", obj, err)
	}
}
