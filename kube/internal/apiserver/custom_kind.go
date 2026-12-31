package apiserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/duration"
	"k8s.io/client-go/util/jsonpath"
)

// openAPIName is a kind's schema's name in OpenAPI: com.example.v1.Widget.
func openAPIName(gvk schema.GroupVersionKind) string {
	parts := strings.Split(gvk.Group, ".")
	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}
	return strings.Join(parts, ".") + "." + gvk.Version + "." + gvk.Kind
}

// openAPISchema is a version's schema as OpenAPI, tagged with its kind.
func openAPISchema(gvk schema.GroupVersionKind, s *apiextensionsv1.JSONSchemaProps) map[string]any {
	var m map[string]any
	if err := json.Unmarshal(mustJSON(s), &m); err != nil {
		return nil
	}
	m["x-kubernetes-group-version-kind"] = []map[string]string{{"group": gvk.Group, "version": gvk.Version, "kind": gvk.Kind}}
	return m
}

// setColumns makes r's table the CRD's printer columns (with priority 0
// in kubectl get, the others with -o wide), or Age without any.
func setColumns(r *resource, cols []apiextensionsv1.CustomResourceColumnDefinition) error {
	if len(cols) == 0 {
		cols = []apiextensionsv1.CustomResourceColumnDefinition{{Name: "Age", Type: "date", JSONPath: ".metadata.creationTimestamp",
			Description: metav1.ObjectMeta{}.SwaggerDoc()["creationTimestamp"]}}
	}
	paths := make([]*jsonpath.JSONPath, len(cols))
	for i, c := range cols {
		jp := jsonpath.New(c.Name).AllowMissingKeys(true)
		if err := jp.Parse("{" + c.JSONPath + "}"); err != nil {
			return fmt.Errorf("printer column %s: %w", c.Name, err)
		}
		paths[i] = jp
		r.columns = append(r.columns, metav1.TableColumnDefinition{Name: c.Name, Type: c.Type, Format: c.Format,
			Description: c.Description, Priority: c.Priority})
	}
	r.cells = func(obj runtime.Object) []any {
		u := obj.(*unstructured.Unstructured)
		cells := make([]any, len(cols))
		for i, c := range cols {
			cells[i] = columnCell(paths[i], c.Type, u.Object)
		}
		return cells
	}
	return nil
}

// columnCell is a printer column's value in obj, as Kubernetes shows it:
// nil when missing, a date as an age.
func columnCell(jp *jsonpath.JSONPath, typ string, obj map[string]any) any {
	results, err := jp.FindResults(obj)
	if err != nil || len(results) == 0 || len(results[0]) == 0 {
		return nil
	}
	if typ == "string" {
		var buf bytes.Buffer
		if err := jp.PrintResults(&buf, results[0][:1]); err != nil {
			return nil
		}
		return buf.String()
	}
	return jsonCell(typ, results[0][0].Interface())
}

// jsonCell is a JSON value as a cell of a column of type typ.
func jsonCell(typ string, v any) any {
	switch typ {
	case "integer":
		switch n := v.(type) {
		case int64:
			return n
		case float64:
			return int64(n)
		}
	case "number":
		switch n := v.(type) {
		case int64:
			return float64(n)
		case float64:
			return n
		}
	case "boolean":
		if b, ok := v.(bool); ok {
			return b
		}
	case "date":
		if s, ok := v.(string); ok {
			if t, err := time.Parse(time.RFC3339, s); err == nil {
				return duration.HumanDuration(time.Since(t))
			}
		}
	}
	return nil
}

// customScaler reads and sets replicas at a CRD's scale paths.
func customScaler(sc *apiextensionsv1.CustomResourceSubresourceScale) *scaler {
	specPath, statusPath := pathOf(sc.SpecReplicasPath), pathOf(sc.StatusReplicasPath)
	var selPath []string
	if sc.LabelSelectorPath != nil {
		selPath = pathOf(*sc.LabelSelectorPath)
	}
	return &scaler{
		get: func(obj runtime.Object) (int32, int32, string) {
			u := obj.(*unstructured.Unstructured)
			spec, _, _ := unstructured.NestedInt64(u.Object, specPath...)
			status, _, _ := unstructured.NestedInt64(u.Object, statusPath...)
			sel := ""
			if selPath != nil {
				sel, _, _ = unstructured.NestedString(u.Object, selPath...)
			}
			return int32(spec), int32(status), sel
		},
		set: func(obj runtime.Object, n int32) {
			_ = unstructured.SetNestedField(obj.(*unstructured.Unstructured).Object, int64(n), specPath...)
		},
	}
}

// pathOf is a simple JSON path (.spec.replicas) as fields.
func pathOf(p string) []string {
	return strings.Split(strings.TrimPrefix(p, "."), ".")
}

// selectableFields are the fields a CRD lets fieldSelector use.
func selectableFields(sf []apiextensionsv1.SelectableField) func(runtime.Object) fields.Set {
	if len(sf) == 0 {
		return nil
	}
	return func(obj runtime.Object) fields.Set {
		u := obj.(*unstructured.Unstructured)
		set := fields.Set{}
		for _, f := range sf {
			p := pathOf(f.JSONPath)
			v, found, _ := unstructured.NestedFieldNoCopy(u.Object, p...)
			set[strings.TrimPrefix(f.JSONPath, ".")] = ""
			if found && v != nil && reflect.TypeOf(v).Kind() != reflect.Map && reflect.TypeOf(v).Kind() != reflect.Slice {
				set[strings.TrimPrefix(f.JSONPath, ".")] = fmt.Sprint(v)
			}
		}
		return set
	}
}
