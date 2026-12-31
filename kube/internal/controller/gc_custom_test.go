package controller

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"fmt"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	certificatesv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var widgets = schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}

// widgetCRD makes the CRD of example.com Widgets, namespaced or not.
func (c *cluster) widgetCRD(plural, kind, scope string) {
	c.t.Helper()
	crd := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
		"metadata": map[string]any{"name": plural + ".example.com"},
		"spec": map[string]any{"group": "example.com", "scope": scope,
			"names": map[string]any{"plural": plural, "kind": kind},
			"versions": []any{map[string]any{"name": "v1", "served": true, "storage": true,
				"schema": map[string]any{"openAPIV3Schema": map[string]any{"type": "object", "x-kubernetes-preserve-unknown-fields": true}}}}}}}
	if _, err := c.dyn.Resource(crdGVR).Create(c.ctx, crd, metav1.CreateOptions{}); err != nil {
		c.t.Fatal(err)
	}
}

func (c *cluster) widget(name string, owners ...metav1.OwnerReference) *unstructured.Unstructured {
	c.t.Helper()
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "example.com/v1", "kind": "Widget",
		"metadata": map[string]any{"name": name}}}
	u.SetOwnerReferences(owners)
	got, err := c.dyn.Resource(widgets).Namespace("default").Create(c.ctx, u, metav1.CreateOptions{})
	if err != nil {
		c.t.Fatal(err)
	}
	return got
}

func refTo(apiVersion, kind string, o metav1.Object) metav1.OwnerReference {
	return metav1.OwnerReference{APIVersion: apiVersion, Kind: kind, Name: o.GetName(), UID: o.GetUID()}
}

// gone waits until get answers NotFound.
func (c *cluster) gone(what string, get func() error) {
	c.t.Helper()
	c.eventually(what+" collected", func() (bool, string) {
		err := get()
		return apierrors.IsNotFound(err), fmt.Sprint(err)
	})
}

// A custom resource's dependents, built-in and custom, go with it.
func TestGCCustomOwner(t *testing.T) {
	c := newCluster(t)
	c.widgetCRD("widgets", "Widget", "Namespaced")
	c.run("a")
	owner := c.widget("owner")
	ref := refTo("example.com/v1", "Widget", owner)
	cm, err := c.client.CoreV1().ConfigMaps("default").Create(c.ctx, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "dep", OwnerReferences: []metav1.OwnerReference{ref}}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c.widget("child", ref)
	// a live owner keeps them
	if _, err := c.client.CoreV1().ConfigMaps("default").Get(c.ctx, cm.Name, metav1.GetOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.dyn.Resource(widgets).Namespace("default").Delete(c.ctx, "owner", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.gone("the configmap", func() error {
		_, err := c.client.CoreV1().ConfigMaps("default").Get(c.ctx, "dep", metav1.GetOptions{})
		return err
	})
	c.gone("the child widget", func() error {
		_, err := c.dyn.Resource(widgets).Namespace("default").Get(c.ctx, "child", metav1.GetOptions{})
		return err
	})
}

// A custom resource owned by a built-in object goes with it.
func TestGCBuiltinOwnerOfCustom(t *testing.T) {
	c := newCluster(t)
	c.widgetCRD("widgets", "Widget", "Namespaced")
	c.run("a")
	d, err := c.client.AppsV1().Deployments("default").Create(c.ctx, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web"},
		Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}},
			Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "web"}},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "nginx"}}}}}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c.widget("owned", refTo("apps/v1", "Deployment", d))
	if err := c.client.AppsV1().Deployments("default").Delete(c.ctx, "web", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.gone("the widget", func() error {
		_, err := c.dyn.Resource(widgets).Namespace("default").Get(c.ctx, "owned", metav1.GetOptions{})
		return err
	})
}

// Deleting a CRD deletes its objects, and so what they owned; a CRD made
// while the controllers run is followed too.
func TestGCCustomResourceDefinitionGone(t *testing.T) {
	c := newCluster(t)
	c.run("a")
	c.widgetCRD("widgets", "Widget", "Namespaced")
	c.eventually("the widgets' informer", func() (bool, string) {
		_, err := c.dyn.Resource(widgets).Namespace("default").List(c.ctx, metav1.ListOptions{})
		return err == nil, fmt.Sprint(err)
	})
	owner := c.widget("owner")
	if _, err := c.client.CoreV1().Secrets("default").Create(c.ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "s",
		OwnerReferences: []metav1.OwnerReference{refTo("example.com/v1", "Widget", owner)}}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.dyn.Resource(crdGVR).Delete(c.ctx, "widgets.example.com", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.gone("the secret", func() error {
		_, err := c.client.CoreV1().Secrets("default").Get(c.ctx, "s", metav1.GetOptions{})
		return err
	})
}

// A cluster-scoped custom resource is a dependent, and an owner, too.
func TestGCClusterScopedCustom(t *testing.T) {
	c := newCluster(t)
	c.widgetCRD("gadgets", "Gadget", "Cluster")
	c.run("a")
	gadgets := schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "gadgets"}
	mk := func(name string, owners ...metav1.OwnerReference) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "example.com/v1", "kind": "Gadget", "metadata": map[string]any{"name": name}}}
		u.SetOwnerReferences(owners)
		got, err := c.dyn.Resource(gadgets).Create(c.ctx, u, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	owner := mk("owner")
	mk("child", refTo("example.com/v1", "Gadget", owner))
	if err := c.dyn.Resource(gadgets).Delete(c.ctx, "owner", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.gone("the child gadget", func() error {
		_, err := c.dyn.Resource(gadgets).Get(c.ctx, "child", metav1.GetOptions{})
		return err
	})
}

// Built-in kinds operators own are collected too; an owner of a kind no
// one serves is never a reason to delete.
func TestGCMoreDependents(t *testing.T) {
	c := newCluster(t)
	c.run("a")
	owner, err := c.client.CoreV1().ConfigMaps("default").Create(c.ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "owner"}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	unknown := metav1.OwnerReference{APIVersion: "nowhere.example.com/v1", Kind: "Ghost", Name: "g", UID: "1"}
	for _, s := range []struct {
		name string
		ref  metav1.OwnerReference
	}{{"owned", refTo("v1", "ConfigMap", owner)}, {"kept", unknown}} {
		if _, err := c.client.CoreV1().Secrets("default").Create(c.ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: s.name,
			OwnerReferences: []metav1.OwnerReference{s.ref}}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.client.CoreV1().ConfigMaps("default").Delete(c.ctx, "owner", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.gone("the owned secret", func() error {
		_, err := c.client.CoreV1().Secrets("default").Get(c.ctx, "owned", metav1.GetOptions{})
		return err
	})
	if _, err := c.client.CoreV1().Secrets("default").Get(c.ctx, "kept", metav1.GetOptions{}); err != nil {
		t.Fatalf("a secret with an unknown owner: %v", err)
	}
}

// TestGCPodCertificateRequests: a pod's certificate requests go with it.
func TestGCPodCertificateRequests(t *testing.T) {
	c := newCluster(t)
	c.run("a")
	p, err := c.client.CoreV1().Pods("default").Create(c.ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web"},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "busybox"}}}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	stub, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	r := &certificatesv1.PodCertificateRequest{ObjectMeta: metav1.ObjectMeta{Name: "req-1", OwnerReferences: []metav1.OwnerReference{refTo("v1", "Pod", p)}},
		Spec: certificatesv1.PodCertificateRequestSpec{SignerName: "e.example.com/s", PodName: "web", PodUID: p.UID, ServiceAccountName: "default",
			ServiceAccountUID: "s", NodeName: "n", NodeUID: "n", StubPKCS10Request: stub}}
	if _, err := c.client.CertificatesV1().PodCertificateRequests("default").Create(c.ctx, r, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.client.CoreV1().Pods("default").Delete(c.ctx, "web", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.gone("the pod's request", func() error {
		_, err := c.client.CertificatesV1().PodCertificateRequests("default").Get(c.ctx, "req-1", metav1.GetOptions{})
		return err
	})
}
