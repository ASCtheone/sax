package controller

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const testCA = "-----BEGIN CERTIFICATE-----\nMIIB-test\n-----END CERTIFICATE-----\n"

func TestRootCAPublisher(t *testing.T) {
	c := newCluster(t)
	defer c.runWith("a", func(o *Options) { o.RootCA = []byte(testCA) })()
	has := func(ns string) func() (bool, string) {
		return func() (bool, string) {
			cm, err := c.client.CoreV1().ConfigMaps(ns).Get(c.ctx, RootCAConfigMap, metav1.GetOptions{})
			return err == nil && cm.Data["ca.crt"] == testCA, "the root CA in " + ns
		}
	}
	c.eventually("default's", has("default"))
	c.eventually("kube-system's", has("kube-system"))
	if _, err := c.client.CoreV1().Namespaces().Create(c.ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("a new namespace's", has("team"))
	// changed or deleted, it comes back
	cm, err := c.client.CoreV1().ConfigMaps("team").Get(c.ctx, RootCAConfigMap, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cm.Data["ca.crt"] = "nope"
	if _, err := c.client.CoreV1().ConfigMaps("team").Update(c.ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("put back", has("team"))
	if err := c.client.CoreV1().ConfigMaps("team").Delete(c.ctx, RootCAConfigMap, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("back once deleted", has("team"))
	// a terminating namespace gets nothing new
	if err := c.client.CoreV1().Namespaces().Delete(c.ctx, "team", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("the namespace gone", func() (bool, string) {
		_, err := c.client.CoreV1().Namespaces().Get(c.ctx, "team", metav1.GetOptions{})
		return err != nil, "team deleted"
	})
	if _, err := c.client.CoreV1().ConfigMaps("team").Get(c.ctx, RootCAConfigMap, metav1.GetOptions{}); err == nil {
		t.Fatal("published in a deleted namespace")
	}
}

// Without a CA (tests, a server without one), nothing is published.
func TestRootCAPublisherOff(t *testing.T) {
	c := newCluster(t)
	defer c.run("a")()
	c.eventually("the controllers running", func() (bool, string) {
		_, err := c.client.CoreV1().ServiceAccounts("default").Get(c.ctx, DefaultServiceAccount, metav1.GetOptions{})
		return err == nil, "the default account"
	})
	if _, err := c.client.CoreV1().ConfigMaps("default").Get(c.ctx, RootCAConfigMap, metav1.GetOptions{}); err == nil {
		t.Fatal("published without a CA")
	}
}
