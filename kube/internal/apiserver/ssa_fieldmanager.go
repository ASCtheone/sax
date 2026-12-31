package apiserver

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"unicode"

	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/defaulting"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/managedfields"
	"sigs.k8s.io/structured-merge-diff/v6/fieldpath"
)

// serverManager is the manager of writes the server makes itself.
const serverManager = "sax-k"

// managerFromAgent is the manager of a request without a fieldManager:
// its User-Agent's program name, as Kubernetes takes it.
func managerFromAgent(r *http.Request) string {
	name, _, _ := strings.Cut(r.UserAgent(), "/")
	name = strings.Map(func(c rune) rune {
		if unicode.IsPrint(c) {
			return c
		}
		return -1
	}, name)
	if len(name) > 128 {
		name = name[:128]
	}
	return name
}

// objConverter converts one kind's objects between their served
// versions for the field manager: a built-in kind has one (typed), a
// CRD's versions differ only in apiVersion (conversion None).
type objConverter struct{ res *resource }

func (c objConverter) target(gv runtime.GroupVersioner) (schema.GroupVersion, error) {
	g, ok := gv.(schema.GroupVersion)
	if !ok || g.Group != c.res.gvk.Group {
		return schema.GroupVersion{}, runtime.NewNotRegisteredGVKErrForTarget("sax-k", c.res.gvk, gv)
	}
	if g.Version != c.res.gvk.Version && (c.res.custom == nil || c.res.custom.convertible(g.Version) != nil) {
		return schema.GroupVersion{}, runtime.NewNotRegisteredGVKErrForTarget("sax-k", c.res.gvk, gv)
	}
	return g, nil
}

func (c objConverter) ConvertToVersion(in runtime.Object, gv runtime.GroupVersioner) (runtime.Object, error) {
	g, err := c.target(gv)
	if err != nil {
		return nil, err
	}
	gvk := g.WithKind(c.res.gvk.Kind)
	u, isU := in.(*unstructured.Unstructured)
	switch {
	case c.res.custom != nil && isU:
		out := u.DeepCopy()
		out.SetGroupVersionKind(gvk)
		return out, nil
	case c.res.custom != nil:
		return nil, fmt.Errorf("a %s is a %T, not unstructured", c.res.gvk.Kind, in)
	case isU:
		out := c.res.newObj()
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, out); err != nil {
			return nil, err
		}
		out.GetObjectKind().SetGroupVersionKind(gvk)
		return out, nil
	}
	in.GetObjectKind().SetGroupVersionKind(gvk)
	return in, nil
}

func (c objConverter) UnsafeConvertToVersion(in runtime.Object, gv runtime.GroupVersioner) (runtime.Object, error) {
	return c.ConvertToVersion(in, gv)
}

func (c objConverter) Convert(in, out, _ any) error {
	return errors.New("sax-k converts objects only between versions")
}

func (c objConverter) ConvertFieldLabel(_ schema.GroupVersionKind, label, value string) (string, string, error) {
	return label, value, nil
}

// New is an empty object of the kind: the live object of a create.
func (c objConverter) New(gvk schema.GroupVersionKind) (runtime.Object, error) {
	obj := c.res.newObj()
	obj.GetObjectKind().SetGroupVersionKind(gvk)
	return obj, nil
}

// Default fills in a custom resource's defaults after an apply, so the
// applier doesn't own them; built-in kinds get theirs in prepare.
func (c objConverter) Default(obj runtime.Object) {
	if c.res.custom == nil || c.res.custom.schema == nil {
		return
	}
	if u, ok := obj.(*unstructured.Unstructured); ok {
		defaulting.Default(u.Object, c.res.custom.schema.structural)
	}
}

// statusOnly keeps the status alone: what a write to /status may own.
type statusOnly struct{}

func (statusOnly) Filter(s *fieldpath.Set) *fieldpath.Set {
	out := fieldpath.NewSet()
	s.Iterate(func(p fieldpath.Path) {
		if len(p) > 0 && p[0].FieldName != nil && *p[0].FieldName == "status" {
			out.Insert(p)
		}
	})
	return out
}

// resetFields are what a write to r (or its subresource sub) may not
// own: the status for the object, all but it for /status; in each of the
// kind's versions, as managers of other versions are compared too.
func resetFields(r *resource, sub string) map[fieldpath.APIVersion]fieldpath.Filter {
	var f fieldpath.Filter
	switch {
	case sub == "status":
		f = statusOnly{}
	case sub == "" && r.status:
		f = fieldpath.NewExcludeSetFilter(fieldpath.NewSet(fieldpath.MakePathOrDie("status")))
	default:
		return nil
	}
	out := map[fieldpath.APIVersion]fieldpath.Filter{fieldpath.APIVersion(r.gvk.GroupVersion().String()): f}
	if r.custom != nil {
		if k, ok := r.custom.types.(*kindTypes); ok {
			for gvk := range k.types {
				out[fieldpath.APIVersion(gvk.GroupVersion().String())] = f
			}
		}
	}
	return out
}

type fmKey struct {
	res *resource
	sub string
}

// fieldManagers are the field managers made so far, by kind and
// subresource.
var fieldManagers sync.Map

// fieldManager is r's field manager for writes to subresource sub ("" for
// the object): Kubernetes' own, which also caps the entries and upgrades
// client-side apply's.
func (r *resource) fieldManager(sub string) (*managedfields.FieldManager, error) {
	key := fmKey{r, sub}
	if fm, ok := fieldManagers.Load(key); ok {
		return fm.(*managedfields.FieldManager), nil
	}
	c := objConverter{res: r}
	var fm *managedfields.FieldManager
	var err error
	if r.custom != nil {
		tc := r.custom.types
		if tc == nil {
			tc = managedfields.NewDeducedTypeConverter()
		}
		fm, err = managedfields.NewDefaultCRDFieldManager(tc, c, c, c, r.gvk, r.gvk.GroupVersion(), sub, resetFields(r, sub))
	} else {
		fm, err = managedfields.NewDefaultFieldManager(builtinTypeConverter(r), c, c, c, r.gvk, r.gvk.GroupVersion(), sub, resetFields(r, sub))
	}
	if err != nil {
		return nil, err
	}
	actual, _ := fieldManagers.LoadOrStore(key, fm)
	return actual.(*managedfields.FieldManager), nil
}

// trackUpdate records in obj's managedFields what o's manager changed
// from live (empty on a create); on failure obj keeps live's.
func trackUpdate(t target, o writeOptions, live, obj runtime.Object) runtime.Object {
	sub := t.sub
	if o.managerSub != "" {
		sub = o.managerSub
	}
	fm, err := t.res.fieldManager(sub)
	if err != nil {
		lm, _ := meta.Accessor(live)
		m, _ := meta.Accessor(obj)
		m.SetManagedFields(lm.GetManagedFields())
		return obj
	}
	manager := o.manager
	if manager == "" {
		manager = serverManager
	}
	return fm.UpdateNoErrors(live, obj, manager)
}

// emptyObject is a new, empty object of r's kind: the live object a
// create starts from.
func emptyObject(r *resource) runtime.Object {
	obj, _ := objConverter{res: r}.New(r.gvk)
	return obj
}

// optionsGK is what a write's invalid options are reported as.
func optionsGK(method string) schema.GroupKind {
	switch method {
	case http.MethodPost:
		return schema.GroupKind{Group: metav1.GroupName, Kind: "CreateOptions"}
	case http.MethodPut:
		return schema.GroupKind{Group: metav1.GroupName, Kind: "UpdateOptions"}
	}
	return patchOptionsGK
}
