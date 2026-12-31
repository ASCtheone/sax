package apiserver

import (
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/structured-merge-diff/v6/typed"
)

func TestManagerFromAgent(t *testing.T) {
	for agent, want := range map[string]string{
		"kubectl/v1.33.0 (darwin/arm64) kubernetes/abc": "kubectl",
		"":                       "",
		"bad\x00name/1":          "badname",
		strings.Repeat("a", 200): strings.Repeat("a", 128),
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("User-Agent", agent)
		if got := managerFromAgent(r); got != want {
			t.Errorf("%q: got %q, want %q", agent, got, want)
		}
	}
}

func TestObjConverter(t *testing.T) {
	s, _ := testServer(t)
	cms := s.byGV[corev1.SchemeGroupVersion]["configmaps"]
	c := objConverter{res: cms}
	cm := &corev1.ConfigMap{}
	if _, err := c.ConvertToVersion(cm, schema.GroupVersion{Group: "apps", Version: "v1"}); !runtime.IsNotRegisteredError(err) {
		t.Fatalf("other group: %v", err)
	}
	if _, err := c.UnsafeConvertToVersion(cm, schema.GroupVersion{Version: "v2"}); !runtime.IsNotRegisteredError(err) {
		t.Fatalf("other version: %v", err)
	}
	if _, err := c.ConvertToVersion(cm, schema.GroupVersions{}); err == nil {
		t.Fatal("not a group version")
	}
	out, err := c.UnsafeConvertToVersion(&unstructured.Unstructured{Object: map[string]any{"data": map[string]any{"a": "b"}}}, corev1.SchemeGroupVersion)
	if err != nil || out.(*corev1.ConfigMap).Data["a"] != "b" {
		t.Fatalf("to typed: %v %v", out, err)
	}
	if _, err := c.ConvertToVersion(&unstructured.Unstructured{Object: map[string]any{"data": 1}}, corev1.SchemeGroupVersion); err == nil {
		t.Fatal("a bad unstructured object converted")
	}
	if c.Convert(cm, cm, nil) == nil {
		t.Fatal("Convert works")
	}
	if l, v, err := c.ConvertFieldLabel(schema.GroupVersionKind{}, "a", "b"); l != "a" || v != "b" || err != nil {
		t.Fatal("field label")
	}
	withThings(t, s)
	things := objConverter{res: s.custom.all[0]}
	if _, err := things.ConvertToVersion(cm, schema.GroupVersion{Group: "example.com", Version: "v1"}); err == nil {
		t.Fatal("a typed custom resource converted")
	}
	things.Default(cm) // not unstructured: nothing to do
}

func TestKindTypes(t *testing.T) {
	k := &kindTypes{types: map[schema.GroupVersionKind]*typed.ParseableType{}}
	if _, err := k.ObjectToTyped(&corev1.ConfigMap{}); !runtime.IsNotRegisteredError(err) {
		t.Fatalf("unknown kind: %v", err)
	}
	tv, err := typed.DeducedParseableType.FromUnstructured("x")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.TypedToObject(tv); err == nil {
		t.Fatal("a string became an object")
	}
}
