package apiserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/rest"
)

const metadataAccept = "application/vnd.kubernetes.protobuf;as=PartialObjectMetadata;g=meta.k8s.io;v=v1,application/json;as=PartialObjectMetadata;g=meta.k8s.io;v=v1,application/json"

// client-go's metadata client (controller-runtime's metadata-only
// watches: cert-manager's CA injector watches Secrets so) gets, lists
// and watches objects as PartialObjectMetadata.
func TestMetadataClient(t *testing.T) {
	_, h := testServer(t)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	expect(t, do(t, h, http.MethodPost, cmsPath, configMap("a", map[string]any{"x": "1"})), 201, "")
	mc, err := metadata.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	cms := mc.Resource(corev1.SchemeGroupVersion.WithResource("configmaps")).Namespace("default")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	got, err := cms.Get(ctx, "a", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "a" || got.Labels["x"] != "1" {
		t.Fatalf("get %+v", got)
	}
	l, err := cms.List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Items) != 1 || l.Items[0].Name != "a" || l.ResourceVersion == "" {
		t.Fatalf("list %+v", l)
	}
	w, err := cms.Watch(ctx, metav1.ListOptions{ResourceVersion: l.ResourceVersion, AllowWatchBookmarks: true})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	expect(t, do(t, h, http.MethodPost, cmsPath, configMap("b", nil)), 201, "")
	select {
	case ev := <-w.ResultChan():
		pom, ok := ev.Object.(*metav1.PartialObjectMetadata)
		if ev.Type != watch.Added || !ok || pom.Name != "b" {
			t.Fatalf("event %s %#v", ev.Type, ev.Object)
		}
	case <-ctx.Done():
		t.Fatal("no event")
	}

	// the watch-list's initial events and their end
	wl, err := cms.Watch(ctx, metav1.ListOptions{SendInitialEvents: ptr(true), AllowWatchBookmarks: true,
		ResourceVersionMatch: metav1.ResourceVersionMatchNotOlderThan})
	if err != nil {
		t.Fatal(err)
	}
	defer wl.Stop()
	var seen []string
	for len(seen) < 3 {
		select {
		case ev := <-wl.ResultChan():
			pom, ok := ev.Object.(*metav1.PartialObjectMetadata)
			if !ok {
				t.Fatalf("event %s %#v", ev.Type, ev.Object)
			}
			seen = append(seen, string(ev.Type)+" "+pom.Name)
		case <-ctx.Done():
			t.Fatalf("events %v", seen)
		}
	}
	if seen[0] != "ADDED a" || seen[1] != "ADDED b" || seen[2] != "BOOKMARK " {
		t.Fatalf("events %v", seen)
	}
}

// a custom resource's objects are unstructured
func TestPartialMetadataUnstructured(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "example.com/v1", "kind": "Widget",
		"metadata": map[string]any{"name": "w", "namespace": "ns", "labels": map[string]any{"a": "b"}}, "spec": map[string]any{"x": 1}}}
	pom, err := partialMetadata(u)
	if err != nil {
		t.Fatal(err)
	}
	if pom.Name != "w" || pom.Namespace != "ns" || pom.Labels["a"] != "b" || pom.Kind != "PartialObjectMetadata" {
		t.Fatalf("%+v", pom)
	}
	if _, err := partialMetadataList([]runtime.Object{u, &metav1.Status{}}, metav1.ListMeta{}); err == nil {
		t.Fatal("an object without metadata")
	}
}

func TestWantsMetadata(t *testing.T) {
	for accept, want := range map[string]bool{
		metadataAccept: true,
		"application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1": true,
		"application/json": false,
		"":                 false,
		"application/json, application/json;as=PartialObjectMetadata;g=meta.k8s.io;v=v1": false,
		"application/json;as=PartialObjectMetadata;g=meta.k8s.io;v=v1beta1":              false,
		"application/yaml;as=PartialObjectMetadata;g=meta.k8s.io;v=v1":                   false,
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if accept != "" {
			r.Header.Set("Accept", accept)
		}
		if got := wantsMetadata(r); got != want {
			t.Errorf("%q: %v, want %v", accept, got, want)
		}
	}
	// a plain GET and list answer metadata too
	_, h := testServer(t)
	expect(t, do(t, h, http.MethodPost, cmsPath, configMap("a", nil)), 201, "")
	m := expect(t, do(t, h, http.MethodGet, cmsPath+"/a", nil, "Accept", metadataAccept), 200, "")
	if m["kind"] != "PartialObjectMetadata" || m["apiVersion"] != "meta.k8s.io/v1" || m["data"] != nil {
		t.Fatalf("get %v", m)
	}
	m = expect(t, do(t, h, http.MethodGet, cmsPath, nil, "Accept", metadataAccept), 200, "")
	if m["kind"] != "PartialObjectMetadataList" || m["apiVersion"] != "meta.k8s.io/v1" || len(m["items"].([]any)) != 1 ||
		dig(m["items"].([]any)[0].(map[string]any), "kind") != "PartialObjectMetadata" {
		t.Fatalf("list %v", m)
	}
}
