package apiserver

import (
	"fmt"
	"slices"
	"time"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/asc/sax/kube/internal/store"
)

func init() { register(customResourceDefinitions) }

// crdCleanup is the finalizer of a CRD whose objects are yet to be
// deleted.
const crdCleanup = "customresourcecleanup.apiextensions.k8s.io"

// crdGV is the CRDs' group version.
var crdGV = apiextensionsv1.SchemeGroupVersion

// crdPrefix is where CRDs are stored.
const crdPrefix = "/registry/apiextensions.k8s.io/customresourcedefinitions/"

// customResourceDefinitions are apiextensions.k8s.io/v1 CRDs: each, once
// its names are accepted, serves a kind without a Go type.
func customResourceDefinitions() *resource {
	return &resource{
		gvk:    crdGV.WithKind("CustomResourceDefinition"),
		plural: "customresourcedefinitions", singular: "customresourcedefinition", shortNames: []string{"crd", "crds"},
		categories: []string{"api-extensions"},
		newObj:     func() runtime.Object { return &apiextensionsv1.CustomResourceDefinition{} },
		validName:  apivalidation.NameIsDNSSubdomain,
		status:     true,
		hasSpec:    true,
		prepare:    prepareCRD,
		admit: func(s *Server, obj, _ runtime.Object) error {
			return s.acceptNames(obj.(*apiextensionsv1.CustomResourceDefinition))
		},
		validate: validateCRD,
		columns: []metav1.TableColumnDefinition{
			{Name: "Created At", Type: "date", Description: metav1.ObjectMeta{}.SwaggerDoc()["creationTimestamp"]}},
		cells: func(obj runtime.Object) []any {
			return []any{obj.(*apiextensionsv1.CustomResourceDefinition).CreationTimestamp.UTC().Format(time.RFC3339)}
		},
	}
}

// prepareCRD defaults a CRD, adds the cleanup finalizer to a new one, and
// records its storage version among those objects may be stored at.
func prepareCRD(obj, old runtime.Object) {
	crd := obj.(*apiextensionsv1.CustomResourceDefinition)
	apiextensionsv1.SetObjectDefaults_CustomResourceDefinition(crd)
	if old == nil && !slices.Contains(crd.Finalizers, crdCleanup) {
		crd.Finalizers = append(crd.Finalizers, crdCleanup)
	}
	if v := storageVersion(crd); v != "" && !slices.Contains(crd.Status.StoredVersions, v) {
		crd.Status.StoredVersions = append(crd.Status.StoredVersions, v)
	}
}

// acceptNames sets a CRD's conditions: its names are accepted unless
// another kind in its group has one of them; once accepted, it is
// established (served) and stays so, under the names last accepted.
func (s *Server) acceptNames(crd *apiextensionsv1.CustomResourceDefinition) error {
	now := metav1.NewTime(s.now().Truncate(time.Second))
	conflict, err := s.nameConflict(crd)
	if err != nil {
		return err
	}
	if conflict == "" {
		crd.Status.AcceptedNames = crd.Spec.Names
		setCRDCondition(crd, apiextensionsv1.NamesAccepted, apiextensionsv1.ConditionTrue, "NoConflicts", "no conflicts found", now)
		setCRDCondition(crd, apiextensionsv1.Established, apiextensionsv1.ConditionTrue, "InitialNamesAccepted", "the initial names have been accepted", now)
	} else {
		setCRDCondition(crd, apiextensionsv1.NamesAccepted, apiextensionsv1.ConditionFalse, "NameConflict", conflict, now)
		if !crdCondition(crd, apiextensionsv1.Established) {
			setCRDCondition(crd, apiextensionsv1.Established, apiextensionsv1.ConditionFalse, "NotAccepted", "not all names are accepted", now)
		}
	}
	if crd.DeletionTimestamp != nil {
		setCRDCondition(crd, apiextensionsv1.Terminating, apiextensionsv1.ConditionTrue, "InstanceDeletionInProgress", "CustomResource deletion is in progress", now)
	}
	return nil
}

// setCRDCondition sets a condition, its transition time only when its
// status changes.
func setCRDCondition(crd *apiextensionsv1.CustomResourceDefinition, typ apiextensionsv1.CustomResourceDefinitionConditionType,
	status apiextensionsv1.ConditionStatus, reason, msg string, now metav1.Time) {
	c := apiextensionsv1.CustomResourceDefinitionCondition{Type: typ, Status: status, Reason: reason, Message: msg, LastTransitionTime: now}
	for i, old := range crd.Status.Conditions {
		if old.Type == typ {
			if old.Status == status {
				c.LastTransitionTime = old.LastTransitionTime
			}
			crd.Status.Conditions[i] = c
			return
		}
	}
	crd.Status.Conditions = append(crd.Status.Conditions, c)
}

// nameConflict is why a CRD's names clash with another kind's in its
// group (a built-in one's, or another CRD's accepted names); "" if not.
func (s *Server) nameConflict(crd *apiextensionsv1.CustomResourceDefinition) (string, error) {
	n := crd.Spec.Names
	for _, r := range s.order {
		if r.gvk.Group == crd.Spec.Group && (r.plural == n.Plural || r.gvk.Kind == n.Kind) {
			return fmt.Sprintf("%q or %q is already in use by a built-in kind", n.Plural, n.Kind), nil
		}
	}
	others, err := s.listCRDs()
	if err != nil {
		return "", err
	}
	mine := crdNames(n)
	for _, o := range others {
		if o.Name == crd.Name || o.Spec.Group != crd.Spec.Group {
			continue
		}
		theirs := crdNames(o.Status.AcceptedNames)
		for typ, names := range mine {
			for _, name := range names {
				if name != "" && slices.Contains(theirs[typ], name) {
					return fmt.Sprintf("%s %q is already in use by %s", typ, name, o.Name), nil
				}
			}
		}
	}
	return "", nil
}

// crdNames is a kind's names by what they name: two kinds of a group
// may share none of each, as in Kubernetes.
func crdNames(n apiextensionsv1.CustomResourceDefinitionNames) map[string][]string {
	return map[string][]string{
		"plural": {n.Plural}, "singular": {n.Singular}, "kind": {n.Kind}, "listKind": {n.ListKind},
		"shortName": n.ShortNames,
	}
}

// listCRDs is every CRD in the store.
func (s *Server) listCRDs() ([]*apiextensionsv1.CustomResourceDefinition, error) {
	res := s.crdResource()
	var out []*apiextensionsv1.CustomResourceDefinition
	after := ""
	for {
		page, err := s.st.List(crdPrefix, store.ListOptions{Limit: 500, After: after})
		if err != nil {
			return nil, apierrors.NewInternalError(err)
		}
		for _, kv := range page.Items {
			after = kv.Key
			obj, err := res.decodeStored(kv)
			if err != nil {
				continue // unreadable: it holds no names (SyncCRDs logs it)
			}
			out = append(out, obj.(*apiextensionsv1.CustomResourceDefinition))
		}
		if !page.More {
			return out, nil
		}
	}
}

func (s *Server) crdResource() *resource { return s.byGV[crdGV]["customresourcedefinitions"] }
