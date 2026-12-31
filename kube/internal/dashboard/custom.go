package dashboard

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/util/jsonpath"
	"sigs.k8s.io/yaml"
)

type crdRow struct {
	Name       string    `json:"name"`
	Group      string    `json:"group"`
	Kind       string    `json:"kind"`
	Resource   string    `json:"resource"`
	Version    string    `json:"version"`
	Namespaced bool      `json:"namespaced"`
	Created    time.Time `json:"created"`
}

func (s *Server) crds(w http.ResponseWriter, r *http.Request) {
	list, err := s.c.Dynamic.Resource(gvrCRDs).List(r.Context(), metav1.ListOptions{})
	if err != nil {
		writeErr(w, err)
		return
	}
	out := make([]crdRow, 0, len(list.Items))
	for _, u := range list.Items {
		crd, err := toCRD(&u)
		if err != nil {
			writeErr(w, err)
			return
		}
		v, _ := servedVersion(crd, "")
		out = append(out, crdRow{Name: crd.Name, Group: crd.Spec.Group, Kind: crd.Spec.Names.Kind,
			Resource: crd.Spec.Names.Plural, Version: v.Name, Namespaced: crd.Spec.Scope == apiextv1.NamespaceScoped,
			Created: crd.CreationTimestamp.Time})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, out)
}

func toCRD(u *unstructured.Unstructured) (*apiextv1.CustomResourceDefinition, error) {
	var crd apiextv1.CustomResourceDefinition
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &crd); err != nil {
		return nil, fmt.Errorf("CRD %s: %w", u.GetName(), err)
	}
	return &crd, nil
}

// servedVersion is want if served, else the storage version, else the
// first served.
func servedVersion(crd *apiextv1.CustomResourceDefinition, want string) (apiextv1.CustomResourceDefinitionVersion, bool) {
	var first, storage *apiextv1.CustomResourceDefinitionVersion
	for i := range crd.Spec.Versions {
		v := &crd.Spec.Versions[i]
		if !v.Served {
			continue
		}
		if v.Name == want {
			return *v, true
		}
		if first == nil {
			first = v
		}
		if v.Storage {
			storage = v
		}
	}
	if want != "" {
		return apiextv1.CustomResourceDefinitionVersion{}, false
	}
	if storage != nil {
		return *storage, true
	}
	if first != nil {
		return *first, true
	}
	return apiextv1.CustomResourceDefinitionVersion{}, false
}

type column struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type customRow struct {
	Ref     Ref       `json:"ref"`
	Cells   []string  `json:"cells"`
	Created time.Time `json:"created"`
}

type customTable struct {
	Kind    string      `json:"kind"`
	Columns []column    `json:"columns"`
	Rows    []customRow `json:"rows"`
}

// custom lists a CRD's objects with its printer columns.
func (s *Server) custom(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	group, resource := q.Get("group"), q.Get("resource")
	if group == "" || resource == "" {
		writeErr(w, badf("group and resource are required"))
		return
	}
	u, err := s.c.Dynamic.Resource(gvrCRDs).Get(r.Context(), resource+"."+group, metav1.GetOptions{})
	if err != nil {
		writeErr(w, err)
		return
	}
	crd, err := toCRD(u)
	if err != nil {
		writeErr(w, err)
		return
	}
	v, ok := servedVersion(crd, q.Get("version"))
	if !ok {
		writeErr(w, badf("%s serves no version %q", crd.Name, q.Get("version")))
		return
	}
	table, err := s.customTable(r.Context(), crd, v, q.Get("ns"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, table)
}

func (s *Server) customTable(ctx context.Context, crd *apiextv1.CustomResourceDefinition, v apiextv1.CustomResourceDefinitionVersion, ns string) (customTable, error) {
	gvr := schema.GroupVersionResource{Group: crd.Spec.Group, Version: v.Name, Resource: crd.Spec.Names.Plural}
	ri := s.c.Dynamic.Resource(gvr)
	var list *unstructured.UnstructuredList
	var err error
	if crd.Spec.Scope == apiextv1.NamespaceScoped {
		list, err = ri.Namespace(ns).List(ctx, metav1.ListOptions{})
	} else {
		list, err = ri.List(ctx, metav1.ListOptions{})
	}
	if err != nil {
		return customTable{}, err
	}
	t := customTable{Kind: crd.Spec.Names.Kind, Columns: []column{}, Rows: []customRow{}}
	var paths []*jsonpath.JSONPath
	for _, c := range v.AdditionalPrinterColumns {
		if c.Priority > 0 { // kubectl shows these only with -o wide
			continue
		}
		jp := jsonpath.New(c.Name).AllowMissingKeys(true)
		if err := jp.Parse("{" + c.JSONPath + "}"); err != nil {
			continue // a bad column is left out, as kubectl does
		}
		t.Columns = append(t.Columns, column{Name: c.Name, Type: c.Type})
		paths = append(paths, jp)
	}
	for _, it := range list.Items {
		row := customRow{Ref: Ref{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource,
			Namespace: it.GetNamespace(), Name: it.GetName()}, Cells: []string{}, Created: it.GetCreationTimestamp().Time}
		for _, jp := range paths {
			var b bytes.Buffer
			if err := jp.Execute(&b, it.Object); err != nil {
				b.Reset()
			}
			row.Cells = append(row.Cells, b.String())
		}
		t.Rows = append(t.Rows, row)
	}
	sortRefs(t.Rows, func(c customRow) Ref { return c.Ref })
	return t, nil
}

// refFrom reads an object's reference from a query or a body, checked so
// that it names one object.
func refFrom(q url.Values) (Ref, error) {
	ref := Ref{Group: q.Get("group"), Version: q.Get("version"), Resource: q.Get("resource"),
		Namespace: q.Get("namespace"), Name: q.Get("name")}
	return ref, ref.check()
}

func (r Ref) check() error {
	if r.Version == "" || r.Resource == "" || r.Name == "" {
		return badf("version, resource and name are required")
	}
	for _, part := range []string{r.Group, r.Version, r.Resource, r.Namespace, r.Name} {
		if strings.ContainsAny(part, "/?#%") || part == "." || part == ".." {
			return badf("bad object reference %q", part)
		}
	}
	if r.Namespace != "" {
		if errs := validation.IsDNS1123Label(r.Namespace); len(errs) > 0 {
			return badf("bad namespace %q: %s", r.Namespace, strings.Join(errs, "; "))
		}
	}
	return nil
}

// object is any object as YAML, without its managed fields.
func (s *Server) object(w http.ResponseWriter, r *http.Request) {
	ref, err := refFrom(r.URL.Query())
	if err != nil {
		writeErr(w, err)
		return
	}
	u, err := s.c.Dynamic.Resource(ref.gvr()).Namespace(ref.Namespace).Get(r.Context(), ref.Name, metav1.GetOptions{})
	if err != nil {
		writeErr(w, err)
		return
	}
	u.SetManagedFields(nil)
	b, err := yaml.Marshal(u.Object)
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write(b)
}
