// Package openapidefs is the OpenAPI definitions of Kubernetes' built-in
// types (io.k8s.api.core.v1.Pod and the rest), for sax k's /openapi/v2
// and /openapi/v3.
//
// definitions.json.gz is generated, not written: it is the definitions
// the Kubernetes project publishes in api/openapi-spec at the release
// tag below (Apache-2.0, Copyright The Kubernetes Authors), checked to be
// JSON and gzipped by ./gen. Kubernetes builds its own from Go code it
// generates (k8s.io/kubernetes/pkg/generated/openapi), which can't be
// imported; its published documents are what that code serves.
package openapidefs

//go:generate go run ./gen -tag v1.37.0 -out definitions.json.gz

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"sync"

	"k8s.io/kube-openapi/pkg/common"
	"k8s.io/kube-openapi/pkg/validation/spec"
)

//go:embed definitions.json.gz
var asset []byte

// Definitions are one OpenAPI version's definitions, by name, each with
// the names it refers to (as kube-openapi's builders take them).
type Definitions map[string]common.OpenAPIDefinition

var (
	v2Ref = regexp.MustCompile(`"#/definitions/([^"]+)"`)
	v3Ref = regexp.MustCompile(`"#/components/schemas/([^"]+)"`)
)

// load decodes the asset once; the definitions are shared, so callers
// must not change them.
var load = sync.OnceValues(func() ([2]Definitions, error) {
	var out [2]Definitions
	raw, err := decompress(asset)
	if err != nil {
		return out, err
	}
	var doc struct {
		V2 map[string]json.RawMessage `json:"v2"`
		V3 map[string]json.RawMessage `json:"v3"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return out, fmt.Errorf("the OpenAPI definitions: %w", err)
	}
	if out[0], err = parse(doc.V2, v2Ref); err != nil {
		return out, fmt.Errorf("the OpenAPI v2 definitions: %w", err)
	}
	if out[1], err = parse(doc.V3, v3Ref); err != nil {
		return out, fmt.Errorf("the OpenAPI v3 definitions: %w", err)
	}
	return out, nil
})

// V2 is the definitions as swagger.json has them (refs to #/definitions/).
func V2() (Definitions, error) {
	d, err := load()
	return d[0], err
}

// V3 is the component schemas as the v3 documents have them (refs to
// #/components/schemas/).
func V3() (Definitions, error) {
	d, err := load()
	return d[1], err
}

func decompress(b []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("the OpenAPI definitions: %w", err)
	}
	defer zr.Close()
	return io.ReadAll(zr)
}

func parse(raw map[string]json.RawMessage, ref *regexp.Regexp) (Definitions, error) {
	defs := make(Definitions, len(raw))
	for name, b := range raw {
		var s spec.Schema
		if err := json.Unmarshal(b, &s); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		defs[name] = common.OpenAPIDefinition{Schema: s, Dependencies: refs(b, ref)}
	}
	return defs, nil
}

// refs is the names a schema refers to, once each, sorted.
func refs(b []byte, ref *regexp.Regexp) []string {
	seen := map[string]bool{}
	var names []string
	for _, m := range ref.FindAllSubmatch(b, -1) {
		if n := string(m[1]); !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names
}
