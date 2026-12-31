package apiserver

import (
	"encoding/json"
	"fmt"
	"mime"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/duration"
)

// splitAccept parses an Accept header into its media types' parameters
// (with "type" for the media type itself).
func splitAccept(accept string) []map[string]string {
	var out []map[string]string
	for _, part := range strings.Split(accept, ",") {
		mt, params, err := mime.ParseMediaType(strings.TrimSpace(part))
		if err != nil {
			continue
		}
		params["type"] = mt
		out = append(out, params)
	}
	return out
}

// table is objs as a meta.k8s.io/v1 Table, as kubectl get prints it:
// Name, the resource's columns, Age. includeObject (None, Metadata,
// Object) says what each row carries.
func (s *Server) table(res *resource, objs []runtime.Object, includeObject string, columns bool) (*metav1.Table, error) {
	tbl := &metav1.Table{TypeMeta: metav1.TypeMeta{Kind: "Table", APIVersion: "meta.k8s.io/v1"}, Rows: []metav1.TableRow{}}
	if columns {
		if !res.noName {
			tbl.ColumnDefinitions = []metav1.TableColumnDefinition{
				{Name: "Name", Type: "string", Format: "name", Description: metav1.ObjectMeta{}.SwaggerDoc()["name"]}}
		}
		tbl.ColumnDefinitions = append(tbl.ColumnDefinitions, res.columns...)
		if !res.noAge {
			tbl.ColumnDefinitions = append(tbl.ColumnDefinitions,
				metav1.TableColumnDefinition{Name: "Age", Type: "string", Description: metav1.ObjectMeta{}.SwaggerDoc()["creationTimestamp"]})
		}
	}
	for _, obj := range objs {
		m, err := meta.Accessor(obj)
		if err != nil {
			return nil, apierrors.NewInternalError(err)
		}
		var cells []any
		if res.cellsAt != nil {
			cells = res.cellsAt(obj, s.now())
		} else {
			cells = res.cells(obj)
		}
		if !res.noName {
			cells = append([]any{m.GetName()}, cells...)
		}
		if !res.noAge {
			cells = append(cells, s.age(m.GetCreationTimestamp()))
		}
		row := metav1.TableRow{Cells: cells}
		var embed any
		switch includeObject {
		case "", string(metav1.IncludeMetadata):
			pom := &metav1.PartialObjectMetadata{TypeMeta: metav1.TypeMeta{Kind: "PartialObjectMetadata", APIVersion: "meta.k8s.io/v1"}}
			if a, ok := obj.(metav1.ObjectMetaAccessor); ok {
				if om, ok := a.GetObjectMeta().(*metav1.ObjectMeta); ok {
					om.DeepCopyInto(&pom.ObjectMeta)
				}
			} else { // unstructured
				pom.ObjectMeta = meta.AsPartialObjectMetadata(m).ObjectMeta
			}
			embed = pom
		case string(metav1.IncludeObject):
			embed = obj
		case string(metav1.IncludeNone):
		default:
			return nil, apierrors.NewBadRequest(fmt.Sprintf("includeObject must be None, Metadata or Object, not %q", includeObject))
		}
		if embed != nil {
			if row.Object.Raw, err = json.Marshal(embed); err != nil {
				return nil, apierrors.NewInternalError(err)
			}
		}
		tbl.Rows = append(tbl.Rows, row)
	}
	return tbl, nil
}

func (s *Server) age(t metav1.Time) string {
	if t.IsZero() {
		return "<unknown>"
	}
	return duration.HumanDuration(s.now().Sub(t.Time).Round(time.Second))
}
