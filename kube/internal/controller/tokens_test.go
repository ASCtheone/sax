package controller

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestTokenCleaner(t *testing.T) {
	c := newCluster(t)
	defer c.run("a")()
	sa, err := c.client.CoreV1().ServiceAccounts("default").Create(c.ctx,
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "robot"}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	secret := func(name, account, uid string) {
		t.Helper()
		ann := map[string]string{corev1.ServiceAccountNameKey: account}
		if uid != "" {
			ann[corev1.ServiceAccountUIDKey] = uid
		}
		s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: ann}, Type: corev1.SecretTypeServiceAccountToken}
		if _, err := c.client.CoreV1().Secrets("default").Create(c.ctx, s, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	gone := func(name string) func() (bool, string) {
		return func() (bool, string) {
			_, err := c.client.CoreV1().Secrets("default").Get(c.ctx, name, metav1.GetOptions{})
			return err != nil, name + " deleted"
		}
	}
	secret("mine", "robot", string(sa.UID))
	secret("unfilled", "robot", "")
	secret("old", "robot", "old-uid")
	secret("ghost", "ghost", "")
	// an opaque secret is no token
	if _, err := c.client.CoreV1().Secrets("default").Create(c.ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "plain",
		Annotations: map[string]string{corev1.ServiceAccountNameKey: "ghost"}}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("another account's token", gone("old"))
	c.eventually("no account's token", gone("ghost"))
	for _, name := range []string{"mine", "unfilled", "plain"} {
		if _, err := c.client.CoreV1().Secrets("default").Get(c.ctx, name, metav1.GetOptions{}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// the account goes, its tokens with it
	if err := c.client.CoreV1().ServiceAccounts("default").Delete(c.ctx, "robot", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("its token", gone("mine"))
	c.eventually("its unfilled token", gone("unfilled"))
}
