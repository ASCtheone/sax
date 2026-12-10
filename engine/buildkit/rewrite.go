// Package buildkit serves the Docker API's BuildKit endpoints (/grpc and
// /session) from the machine's buildkitd, so docker build and docker
// buildx build use it as dockerd's built-in builder.
package buildkit

import (
	"fmt"
	"strings"

	"github.com/distribution/reference"

	controlapi "github.com/moby/buildkit/api/services/control"
	"google.golang.org/protobuf/proto"
)

// DanglingPrefix names untagged results as dockerd does.
const DanglingPrefix = "moby-dangling"

// solveMethod is the one call whose request is rewritten.
const solveMethod = "/moby.buildkit.v1.Control/Solve"

// rewriteSolve turns the "moby" exporter, which only dockerd's embedded
// BuildKit has, into BuildKit's image exporter as dockerd's containerd
// image store runs it: unpacked, and named moby-dangling@<digest> when
// untagged, so the engine lists and runs the result.
func rewriteSolve(b []byte) ([]byte, *built, error) {
	var req controlapi.SolveRequest
	if err := proto.Unmarshal(b, &req); err != nil {
		return nil, nil, fmt.Errorf("decode solve request: %w", err)
	}
	changed := false
	for _, e := range req.Exporters {
		if e == nil {
			continue
		}
		var c bool
		e.Type, e.Attrs, c = rewriteExporter(e.Type, e.Attrs)
		changed = changed || c
	}
	if req.ExporterDeprecated != "" { // clients before BuildKit 0.13
		var c bool
		req.ExporterDeprecated, req.ExporterAttrsDeprecated, c = rewriteExporter(req.ExporterDeprecated, req.ExporterAttrsDeprecated)
		changed = changed || c
	}
	img := imageExport(&req)
	if !changed {
		return b, img, nil
	}
	out, err := proto.Marshal(&req)
	if err != nil {
		return nil, nil, fmt.Errorf("encode solve request: %w", err)
	}
	return out, img, nil
}

// built is an image a build stores in the engine's namespace.
type built struct {
	names []string // full names; none for an untagged build
}

// imageExport is what req's image exporter stores locally, or nil when
// it has none (a local or tar output, a push-only build).
func imageExport(req *controlapi.SolveRequest) *built {
	for _, e := range req.Exporters {
		if e != nil && e.Type == "image" && e.Attrs["unpack"] == "true" {
			return &built{names: splitNames(e.Attrs["name"])}
		}
	}
	if req.ExporterDeprecated == "image" && req.ExporterAttrsDeprecated["unpack"] == "true" {
		return &built{names: splitNames(req.ExporterAttrsDeprecated["name"])}
	}
	return nil
}

func splitNames(list string) []string {
	var out []string
	for _, n := range strings.Split(list, ",") {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, n)
		}
	}
	return out
}

// rewriteExporter maps one exporter; other types pass through unchanged.
// It returns new attrs and leaves the given map alone.
func rewriteExporter(typ string, attrs map[string]string) (string, map[string]string, bool) {
	if typ != "moby" {
		return typ, attrs, false
	}
	out := make(map[string]string, len(attrs)+2)
	for k, v := range attrs {
		out[k] = v
	}
	delete(out, "prefer-image-digest") // dockerd's own option
	if _, ok := out["unpack"]; !ok {
		out["unpack"] = "true"
	}
	if out["name"] == "" {
		out["dangling-name-prefix"] = DanglingPrefix
	} else {
		out["name"] = normalizeNames(out["name"])
	}
	return "image", out, true
}

// normalizeNames writes -t values (app, o/app:v1) out in full
// (docker.io/library/app:latest), as dockerd stores them. A name that does
// not parse is left for BuildKit to refuse.
func normalizeNames(list string) string {
	names := strings.Split(list, ",")
	for i, n := range names {
		named, err := reference.ParseNormalizedNamed(strings.TrimSpace(n))
		if err != nil {
			continue
		}
		names[i] = reference.TagNameOnly(named).String()
	}
	return strings.Join(names, ",")
}
