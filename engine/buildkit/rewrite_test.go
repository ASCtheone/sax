package buildkit

import (
	"strings"
	"testing"

	controlapi "github.com/moby/buildkit/api/services/control"
	"google.golang.org/protobuf/proto"
)

func TestRewriteSolve(t *testing.T) {
	for _, c := range []struct {
		name  string
		in    *controlapi.SolveRequest
		check func(*controlapi.SolveRequest) bool
	}{
		{"tagged moby", &controlapi.SolveRequest{Ref: "r", Exporters: []*controlapi.Exporter{{Type: "moby", Attrs: map[string]string{"name": "app", "prefer-image-digest": "true"}}}},
			func(r *controlapi.SolveRequest) bool {
				a := r.Exporters[0].Attrs
				_, pref := a["prefer-image-digest"]
				_, dg := a["dangling-name-prefix"]
				return r.Ref == "r" && r.Exporters[0].Type == "image" && a["name"] == "docker.io/library/app:latest" && a["unpack"] == "true" && !pref && !dg
			}},
		{"untagged moby", &controlapi.SolveRequest{Exporters: []*controlapi.Exporter{{Type: "moby"}}},
			func(r *controlapi.SolveRequest) bool {
				return r.Exporters[0].Attrs["dangling-name-prefix"] == DanglingPrefix && r.Exporters[0].Attrs["unpack"] == "true"
			}},
		{"unpack kept", &controlapi.SolveRequest{Exporters: []*controlapi.Exporter{{Type: "moby", Attrs: map[string]string{"name": "a", "unpack": "false"}}}},
			func(r *controlapi.SolveRequest) bool { return r.Exporters[0].Attrs["unpack"] == "false" }},
		{"deprecated field", &controlapi.SolveRequest{ExporterDeprecated: "moby", ExporterAttrsDeprecated: map[string]string{"name": "x"}},
			func(r *controlapi.SolveRequest) bool {
				return r.ExporterDeprecated == "image" && r.ExporterAttrsDeprecated["unpack"] == "true"
			}},
		{"others untouched", &controlapi.SolveRequest{Exporters: []*controlapi.Exporter{{Type: "local", Attrs: map[string]string{"dest": "/x"}}, {Type: "moby", Attrs: map[string]string{"name": "n"}}}},
			func(r *controlapi.SolveRequest) bool {
				return r.Exporters[0].Type == "local" && len(r.Exporters[0].Attrs) == 1 && r.Exporters[1].Type == "image"
			}},
	} {
		b, _ := proto.Marshal(c.in)
		out, _, err := rewriteSolve(b)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var got controlapi.SolveRequest
		if err := proto.Unmarshal(out, &got); err != nil || !c.check(&got) {
			t.Errorf("%s: %v %v", c.name, &got, err)
		}
	}
	if got := normalizeNames("app,ghcr.io/o/r:v1,app@sha256:" + strings.Repeat("a", 64) + ",Bad Name"); got !=
		"docker.io/library/app:latest,ghcr.io/o/r:v1,docker.io/library/app@sha256:"+strings.Repeat("a", 64)+",Bad Name" {
		t.Fatalf("normalizeNames = %q", got)
	}
	plain, _ := proto.Marshal(&controlapi.SolveRequest{Ref: "keep", Exporters: []*controlapi.Exporter{{Type: "oci"}}})
	if out, _, _ := rewriteSolve(plain); string(out) != string(plain) {
		t.Fatal("unchanged request was re-encoded")
	}
	if _, _, err := rewriteSolve([]byte{0xff, 0xff}); err == nil {
		t.Fatal("garbage decoded")
	}
}

func TestImageExport(t *testing.T) {
	b, _ := proto.Marshal(&controlapi.SolveRequest{Exporters: []*controlapi.Exporter{{Type: "moby", Attrs: map[string]string{"name": "a, b:v2"}}}})
	if _, img, _ := rewriteSolve(b); img == nil || strings.Join(img.names, " ") != "docker.io/library/a:latest docker.io/library/b:v2" {
		t.Fatalf("tagged = %+v", img)
	}
	b, _ = proto.Marshal(&controlapi.SolveRequest{Exporters: []*controlapi.Exporter{{Type: "moby"}}})
	if _, img, _ := rewriteSolve(b); img == nil || len(img.names) != 0 {
		t.Fatalf("untagged = %+v", img)
	}
	b, _ = proto.Marshal(&controlapi.SolveRequest{Exporters: []*controlapi.Exporter{{Type: "local"}}})
	if _, img, _ := rewriteSolve(b); img != nil {
		t.Fatalf("local = %+v", img)
	}
	b, _ = proto.Marshal(&controlapi.SolveRequest{ExporterDeprecated: "moby", ExporterAttrsDeprecated: map[string]string{"name": "x"}})
	if _, img, _ := rewriteSolve(b); img == nil || img.names[0] != "docker.io/library/x:latest" {
		t.Fatalf("deprecated = %+v", img)
	}
}
