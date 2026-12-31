package controller

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestDefaultServiceAccount(t *testing.T) {
	c := newCluster(t)
	defer c.run("a")()
	has := func(ns string) func() (bool, string) {
		return func() (bool, string) {
			_, err := c.client.CoreV1().ServiceAccounts(ns).Get(c.ctx, DefaultServiceAccount, metav1.GetOptions{})
			return err == nil, "the default service account in " + ns
		}
	}
	c.eventually("default's", has("default"))
	c.eventually("kube-system's", has("kube-system"))

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team"}}
	if _, err := c.client.CoreV1().Namespaces().Create(c.ctx, ns, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("a new namespace's", has("team"))

	if err := c.client.CoreV1().ServiceAccounts("team").Delete(c.ctx, DefaultServiceAccount, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("back once deleted", has("team"))

	// another account is the user's
	other := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "robot", Namespace: "team"}}
	if _, err := c.client.CoreV1().ServiceAccounts("team").Create(c.ctx, other, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	list, err := c.client.CoreV1().ServiceAccounts("team").List(c.ctx, metav1.ListOptions{})
	if err != nil || len(list.Items) != 2 {
		t.Fatalf("%v %v", list, err)
	}
}
