package openapidefs

import (
	"encoding/json"
	"regexp"
	"slices"
	"testing"
)

func TestDefinitions(t *testing.T) {
	for _, c := range []struct {
		name string
		get  func() (Definitions, error)
		ref  string
	}{
		{"v2", V2, "#/definitions/io.k8s.api.core.v1.PodSpec"},
		{"v3", V3, "#/components/schemas/io.k8s.api.core.v1.PodSpec"},
	} {
		t.Run(c.name, func(t *testing.T) {
			defs, err := c.get()
			if err != nil {
				t.Fatal(err)
			}
			pod, ok := defs["io.k8s.api.core.v1.Pod"]
			if !ok || pod.Schema.Description == "" {
				t.Fatalf("no Pod: %v", pod)
			}
			if !slices.Contains(pod.Dependencies, "io.k8s.api.core.v1.PodSpec") {
				t.Fatalf("Pod's dependencies %v", pod.Dependencies)
			}
			b, _ := pod.Schema.MarshalJSON()
			if !regexp.MustCompile(regexp.QuoteMeta(c.ref)).Match(b) {
				t.Fatalf("Pod refers to %s", b)
			}
			// every dependency is defined
			for name, d := range defs {
				for _, dep := range d.Dependencies {
					if _, ok := defs[dep]; !ok {
						t.Errorf("%s refers to %s, which is missing", name, dep)
					}
				}
			}
		})
	}
}

func TestRefs(t *testing.T) {
	got := refs([]byte(`{"a":{"$ref":"#/definitions/B"},"c":{"$ref":"#/definitions/A"},"d":{"$ref":"#/definitions/B"}}`), v2Ref)
	if !slices.Equal(got, []string{"A", "B"}) {
		t.Fatal(got)
	}
}

func TestDecompressRefusesGarbage(t *testing.T) {
	if _, err := decompress([]byte("not gzip")); err == nil {
		t.Fatal("no error")
	}
	if _, err := parse(map[string]json.RawMessage{"x": []byte(`[1]`)}, v2Ref); err == nil {
		t.Fatal("no error for a schema that is no object")
	}
}
