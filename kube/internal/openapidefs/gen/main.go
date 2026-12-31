// Command gen makes definitions.json.gz: the OpenAPI definitions of
// Kubernetes' built-in types, as the Kubernetes project publishes them
// (api/openapi-spec in github.com/kubernetes/kubernetes, Apache-2.0,
// Copyright The Kubernetes Authors), at one release tag.
//
// It reads swagger.json's definitions (OpenAPI v2) and the component
// schemas of every group version's document in api/openapi-spec/v3
// (OpenAPI v3; the same type is in many, and the same in each), checks
// both are JSON, and writes them as one gzipped JSON object:
//
//	{"source": URL, "license": ..., "v2": {NAME: SCHEMA}, "v3": {NAME: SCHEMA}}
//
// Run by go generate in the parent package.
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	repo    = "kubernetes/kubernetes"
	specDir = "api/openapi-spec"
	license = "Apache-2.0, Copyright The Kubernetes Authors"
	maxBody = 64 << 20
)

// gvFile is a v3 group version's document: api__v1_openapi.json,
// apis__apps__v1_openapi.json (not a group's, apis__apps_openapi.json).
var gvFile = regexp.MustCompile(`^(api__v1|apis__[a-z0-9.-]+__v[0-9a-z]+)_openapi\.json$`)

func main() {
	tag := flag.String("tag", "", "the Kubernetes release tag, e.g. v1.37.0")
	out := flag.String("out", "definitions.json.gz", "the file to write")
	flag.Parse()
	if !regexp.MustCompile(`^v1\.[0-9]+\.[0-9]+$`).MatchString(*tag) {
		log.Fatalf("-tag %q: want a release tag such as v1.37.0", *tag)
	}
	if err := run(*tag, *out); err != nil {
		log.Fatal(err)
	}
}

func run(tag, out string) error {
	c := &http.Client{Timeout: 2 * time.Minute}
	v2, err := v2Definitions(c, tag)
	if err != nil {
		return err
	}
	v3, err := v3Schemas(c, tag)
	if err != nil {
		return err
	}
	doc := map[string]any{
		"source":  "https://github.com/" + repo + "/tree/" + tag + "/" + specDir,
		"license": license,
		"v2":      v2,
		"v3":      v3,
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return err
	}
	if _, err := zw.Write(b); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	log.Printf("%d v2 definitions, %d v3 schemas, %d bytes (%d gzipped)", len(v2), len(v3), len(b), buf.Len())
	return os.WriteFile(out, buf.Bytes(), 0o644)
}

// v2Definitions is swagger.json's definitions.
func v2Definitions(c *http.Client, tag string) (map[string]json.RawMessage, error) {
	var doc struct {
		Swagger     string                     `json:"swagger"`
		Definitions map[string]json.RawMessage `json:"definitions"`
	}
	if err := getJSON(c, rawURL(tag, specDir+"/swagger.json"), &doc); err != nil {
		return nil, err
	}
	if doc.Swagger != "2.0" || len(doc.Definitions) == 0 {
		return nil, errors.New("swagger.json: not a Swagger 2.0 document with definitions")
	}
	return compactAll(doc.Definitions)
}

// v3Schemas is every v3 group version document's component schemas.
func v3Schemas(c *http.Client, tag string) (map[string]json.RawMessage, error) {
	var listing []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	u := "https://api.github.com/repos/" + repo + "/contents/" + specDir + "/v3?ref=" + tag
	if err := getJSON(c, u, &listing); err != nil {
		return nil, err
	}
	var names []string
	for _, f := range listing {
		if f.Type == "file" && gvFile.MatchString(f.Name) {
			names = append(names, f.Name)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, errors.New("v3: no group version documents")
	}
	all := map[string]json.RawMessage{}
	for _, name := range names {
		var doc struct {
			OpenAPI    string `json:"openapi"`
			Components struct {
				Schemas map[string]json.RawMessage `json:"schemas"`
			} `json:"components"`
		}
		if err := getJSON(c, rawURL(tag, specDir+"/v3/"+name), &doc); err != nil {
			return nil, err
		}
		if !strings.HasPrefix(doc.OpenAPI, "3.") {
			return nil, fmt.Errorf("%s: not an OpenAPI 3 document", name)
		}
		schemas, err := compactAll(doc.Components.Schemas)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		for k, v := range schemas {
			if old, ok := all[k]; ok && !bytes.Equal(old, v) {
				merged, err := unionGVKs(old, v)
				if err != nil {
					return nil, fmt.Errorf("%s: %s: %w", name, k, err)
				}
				v = merged
			}
			all[k] = v
		}
	}
	return all, nil
}

// gvkExt lists the kinds a type is: a document lists only its own group
// version's for the types every group version uses (DeleteOptions,
// WatchEvent), so the documents' lists are joined.
const gvkExt = "x-kubernetes-group-version-kind"

// unionGVKs is a and b, the same but for their kinds, with both's kinds.
func unionGVKs(a, b json.RawMessage) (json.RawMessage, error) {
	var ma, mb map[string]any
	if err := json.Unmarshal(a, &ma); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &mb); err != nil {
		return nil, err
	}
	ka, _ := ma[gvkExt].([]any)
	kb, _ := mb[gvkExt].([]any)
	delete(ma, gvkExt)
	delete(mb, gvkExt)
	ja, _ := json.Marshal(ma)
	jb, _ := json.Marshal(mb)
	if !bytes.Equal(ja, jb) {
		return nil, errors.New("differs between documents beyond its kinds")
	}
	seen := map[string]bool{}
	var kinds []any
	for _, k := range append(ka, kb...) {
		key, _ := json.Marshal(k)
		if !seen[string(key)] {
			seen[string(key)] = true
			kinds = append(kinds, k)
		}
	}
	sort.Slice(kinds, func(i, j int) bool {
		ki, _ := json.Marshal(kinds[i])
		kj, _ := json.Marshal(kinds[j])
		return string(ki) < string(kj)
	})
	ma[gvkExt] = kinds
	return json.Marshal(ma)
}

func compactAll(in map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	out := make(map[string]json.RawMessage, len(in))
	for k, v := range in {
		var buf bytes.Buffer
		if err := json.Compact(&buf, v); err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		out[k] = buf.Bytes()
	}
	return out, nil
}

func rawURL(tag, path string) string {
	return "https://raw.githubusercontent.com/" + repo + "/" + tag + "/" + path
}

// getJSON fetches u and decodes it into v, refusing anything not JSON.
func getJSON(c *http.Client, u string, v any) error {
	resp, err := c.Get(u)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", u, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return err
	}
	if !json.Valid(b) {
		return fmt.Errorf("%s: not JSON", u)
	}
	return json.Unmarshal(b, v)
}
