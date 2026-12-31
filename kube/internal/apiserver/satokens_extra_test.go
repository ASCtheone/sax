package apiserver

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/asc/sax/kube/internal/satoken"
)

// TestTokenUserExtras: a pod's token tells its pod and node, by name and
// UID, as "should mount an API token into pods" checks.
func TestTokenUserExtras(t *testing.T) {
	c := satoken.Claims{ID: "j1"}
	c.Kubernetes.Namespace = "ns"
	c.Kubernetes.Pod = &satoken.Ref{Name: "p", UID: "pu"}
	c.Kubernetes.Node = &satoken.Ref{Name: "n", UID: "nu"}
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "sa", UID: "su"}}
	u := tokenUser(c, sa)
	want := map[string]string{extraCredentialID: "JTI=j1", extraPodName: "p", extraPodUID: "pu", extraNodeName: "n", extraNodeUID: "nu"}
	for k, v := range want {
		if got := u.Extra[k]; len(got) != 1 || got[0] != v {
			t.Errorf("%s: %v, want %s", k, got, v)
		}
	}
	// a node without a UID adds none
	c.Kubernetes.Node = &satoken.Ref{Name: "n"}
	if _, ok := tokenUser(c, sa).Extra[extraNodeUID]; ok {
		t.Error("empty node UID")
	}
}
