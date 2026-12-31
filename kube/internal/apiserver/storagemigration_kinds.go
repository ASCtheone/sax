package apiserver

import (
	storagemigrationv1 "k8s.io/api/storagemigration/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	metav1validation "k8s.io/apimachinery/pkg/apis/meta/v1/validation"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func init() { register(storageVersionMigrations) }

// storageVersionMigrations are requests to rewrite a resource's objects
// in its storage version. sax k stores every object in the version it
// serves it in, so nothing migrates them: they are kept, with the status
// their writers give them.
func storageVersionMigrations() *resource {
	return &resource{
		gvk:    storagemigrationv1.SchemeGroupVersion.WithKind("StorageVersionMigration"),
		plural: "storageversionmigrations", singular: "storageversionmigration",
		newObj:    func() runtime.Object { return &storagemigrationv1.StorageVersionMigration{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true,
		prepare:   func(_, _ runtime.Object) {},
		validate: func(obj, old runtime.Object) field.ErrorList {
			o, _ := old.(*storagemigrationv1.StorageVersionMigration)
			return validateStorageVersionMigration(obj.(*storagemigrationv1.StorageVersionMigration), o)
		},
		columns: []metav1.TableColumnDefinition{{Name: "Resource", Type: "string", Description: "The resource migrated."}},
		cells: func(obj runtime.Object) []any {
			r := obj.(*storagemigrationv1.StorageVersionMigration).Spec.Resource
			return []any{r.String()}
		},
	}
}

func validateStorageVersionMigration(m, old *storagemigrationv1.StorageVersionMigration) field.ErrorList {
	var errs field.ErrorList
	sp := field.NewPath("spec", "resource")
	if m.Spec.Resource.Resource == "" {
		errs = append(errs, field.Required(sp.Child("resource"), "resource is required"))
	}
	if old != nil && !apiequality.Semantic.DeepEqual(m.Spec, old.Spec) {
		errs = append(errs, field.Invalid(field.NewPath("spec"), m.Spec, "field is immutable"))
	}
	errs = append(errs, metav1validation.ValidateConditions(m.Status.Conditions, field.NewPath("status", "conditions"))...)
	return errs
}
