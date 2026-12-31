package apiserver

import (
	"slices"
	"strings"
	"time"

	rbacv1 "k8s.io/api/rbac/v1"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	"k8s.io/apimachinery/pkg/api/validation/path"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func init() {
	register(roles)
	register(clusterRoles)
	register(roleBindings)
	register(clusterRoleBindings)
}

// validRBACName is Kubernetes' rule for RBAC names: any path segment
// name, so "system:node" is one.
func validRBACName(name string, _ bool) []string { return path.IsValidPathSegmentName(name) }

var createdAt = []metav1.TableColumnDefinition{{Name: "Created At", Type: "date", Description: "When it was created."}}

func createdAtCell(obj runtime.Object) []any {
	m := obj.(metav1.ObjectMetaAccessor).GetObjectMeta()
	return []any{m.GetCreationTimestamp().UTC().Format(time.RFC3339)}
}

func roles() *resource {
	return &resource{
		gvk: rbacv1.SchemeGroupVersion.WithKind("Role"), plural: "roles", singular: "role", namespaced: true,
		newObj: func() runtime.Object { return &rbacv1.Role{} }, validName: validRBACName,
		prepare: func(runtime.Object, runtime.Object) {},
		validate: func(obj, _ runtime.Object) field.ErrorList {
			return validateRules(obj.(*rbacv1.Role).Rules, true)
		},
		columns: createdAt, cells: createdAtCell,
	}
}

func clusterRoles() *resource {
	return &resource{
		gvk: rbacv1.SchemeGroupVersion.WithKind("ClusterRole"), plural: "clusterroles", singular: "clusterrole",
		newObj: func() runtime.Object { return &rbacv1.ClusterRole{} }, validName: validRBACName,
		prepare: func(runtime.Object, runtime.Object) {},
		validate: func(obj, _ runtime.Object) field.ErrorList {
			cr := obj.(*rbacv1.ClusterRole)
			errs := validateRules(cr.Rules, false)
			if cr.AggregationRule != nil && len(cr.AggregationRule.ClusterRoleSelectors) == 0 {
				errs = append(errs, field.Required(field.NewPath("aggregationRule", "clusterRoleSelectors"), ""))
			}
			return errs
		},
		columns: createdAt, cells: createdAtCell,
	}
}

func roleBindings() *resource {
	return &resource{
		gvk: rbacv1.SchemeGroupVersion.WithKind("RoleBinding"), plural: "rolebindings", singular: "rolebinding", namespaced: true,
		newObj: func() runtime.Object { return &rbacv1.RoleBinding{} }, validName: validRBACName,
		prepare: func(obj, _ runtime.Object) { rb := obj.(*rbacv1.RoleBinding); defaultBinding(&rb.RoleRef, rb.Subjects) },
		validate: func(obj, old runtime.Object) field.ErrorList {
			rb := obj.(*rbacv1.RoleBinding)
			var oldRef *rbacv1.RoleRef
			if o, ok := old.(*rbacv1.RoleBinding); ok {
				oldRef = &o.RoleRef
			}
			return validateBinding(rb.RoleRef, oldRef, rb.Subjects, true)
		},
		columns: bindingColumns, cells: func(obj runtime.Object) []any {
			rb := obj.(*rbacv1.RoleBinding)
			return bindingCells(rb.RoleRef, rb.Subjects)
		},
	}
}

func clusterRoleBindings() *resource {
	return &resource{
		gvk: rbacv1.SchemeGroupVersion.WithKind("ClusterRoleBinding"), plural: "clusterrolebindings", singular: "clusterrolebinding",
		newObj: func() runtime.Object { return &rbacv1.ClusterRoleBinding{} }, validName: validRBACName,
		prepare: func(obj, _ runtime.Object) {
			crb := obj.(*rbacv1.ClusterRoleBinding)
			defaultBinding(&crb.RoleRef, crb.Subjects)
		},
		validate: func(obj, old runtime.Object) field.ErrorList {
			crb := obj.(*rbacv1.ClusterRoleBinding)
			var oldRef *rbacv1.RoleRef
			if o, ok := old.(*rbacv1.ClusterRoleBinding); ok {
				oldRef = &o.RoleRef
			}
			return validateBinding(crb.RoleRef, oldRef, crb.Subjects, false)
		},
		columns: bindingColumns, cells: func(obj runtime.Object) []any {
			crb := obj.(*rbacv1.ClusterRoleBinding)
			return bindingCells(crb.RoleRef, crb.Subjects)
		},
	}
}

// defaultSubjects gives users and groups the RBAC group, as Kubernetes'
// defaulting does (kubectl leaves it out).
// defaultBinding is Kubernetes' v1 defaulting of a binding: an empty
// roleRef.apiGroup is RBAC's, and so is a User or Group subject's.
func defaultBinding(ref *rbacv1.RoleRef, subjects []rbacv1.Subject) {
	if ref.APIGroup == "" {
		ref.APIGroup = rbacv1.GroupName
	}
	defaultSubjects(subjects)
}

func defaultSubjects(subjects []rbacv1.Subject) {
	for i := range subjects {
		if subjects[i].APIGroup == "" && (subjects[i].Kind == rbacv1.UserKind || subjects[i].Kind == rbacv1.GroupKind) {
			subjects[i].APIGroup = rbacv1.GroupName
		}
	}
}

// validateRules is Kubernetes' ValidatePolicyRule, for each rule.
func validateRules(rules []rbacv1.PolicyRule, namespaced bool) field.ErrorList {
	var errs field.ErrorList
	for i, r := range rules {
		p := field.NewPath("rules").Index(i)
		if len(r.Verbs) == 0 {
			errs = append(errs, field.Required(p.Child("verbs"), "verbs must contain at least one value"))
		}
		if len(r.NonResourceURLs) > 0 {
			if namespaced {
				errs = append(errs, field.Invalid(p.Child("nonResourceURLs"), r.NonResourceURLs, "namespaced rules cannot apply to non-resource URLs"))
			}
			if len(r.APIGroups) > 0 || len(r.Resources) > 0 || len(r.ResourceNames) > 0 {
				errs = append(errs, field.Invalid(p.Child("nonResourceURLs"), r.NonResourceURLs, "rules cannot apply to both regular resources and non-resource URLs"))
			}
			continue
		}
		if len(r.APIGroups) == 0 {
			errs = append(errs, field.Required(p.Child("apiGroups"), "resource rules must supply at least one api group"))
		}
		if len(r.Resources) == 0 {
			errs = append(errs, field.Required(p.Child("resources"), "resource rules must supply at least one resource"))
		}
	}
	return errs
}

// validateBinding is Kubernetes' role binding validation: a role of
// the RBAC group (only a ClusterRole for a ClusterRoleBinding), fixed
// once made, and well-formed subjects.
func validateBinding(ref rbacv1.RoleRef, old *rbacv1.RoleRef, subjects []rbacv1.Subject, namespaced bool) field.ErrorList {
	var errs field.ErrorList
	p := field.NewPath("roleRef")
	if ref.APIGroup != rbacv1.GroupName {
		errs = append(errs, field.NotSupported(p.Child("apiGroup"), ref.APIGroup, []string{rbacv1.GroupName}))
	}
	kinds := []string{"ClusterRole"}
	if namespaced {
		kinds = append(kinds, "Role")
	}
	if !slices.Contains(kinds, ref.Kind) {
		errs = append(errs, field.NotSupported(p.Child("kind"), ref.Kind, kinds))
	}
	if ref.Name == "" {
		errs = append(errs, field.Required(p.Child("name"), ""))
	} else {
		for _, msg := range path.IsValidPathSegmentName(ref.Name) {
			errs = append(errs, field.Invalid(p.Child("name"), ref.Name, msg))
		}
	}
	if old != nil && *old != ref {
		errs = append(errs, field.Invalid(p, ref, "cannot change roleRef"))
	}
	for i, s := range subjects {
		errs = append(errs, validateSubject(s, namespaced, field.NewPath("subjects").Index(i))...)
	}
	return errs
}

func validateSubject(s rbacv1.Subject, namespaced bool, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	if s.Name == "" {
		errs = append(errs, field.Required(p.Child("name"), ""))
	}
	switch s.Kind {
	case rbacv1.ServiceAccountKind:
		if s.APIGroup != "" {
			errs = append(errs, field.NotSupported(p.Child("apiGroup"), s.APIGroup, []string{""}))
		}
		if !namespaced && s.Namespace == "" {
			errs = append(errs, field.Required(p.Child("namespace"), ""))
		}
		if s.Name != "" {
			for _, msg := range apivalidation.ValidateServiceAccountName(s.Name, false) {
				errs = append(errs, field.Invalid(p.Child("name"), s.Name, msg))
			}
		}
	case rbacv1.UserKind, rbacv1.GroupKind:
		if s.APIGroup != rbacv1.GroupName {
			errs = append(errs, field.NotSupported(p.Child("apiGroup"), s.APIGroup, []string{rbacv1.GroupName}))
		}
	default:
		errs = append(errs, field.NotSupported(p.Child("kind"), s.Kind, []string{rbacv1.ServiceAccountKind, rbacv1.UserKind, rbacv1.GroupKind}))
	}
	return errs
}

var bindingColumns = []metav1.TableColumnDefinition{
	{Name: "Role", Type: "string", Description: "The role it grants."},
	{Name: "Users", Type: "string", Priority: 1, Description: "The users it grants it to."},
	{Name: "Groups", Type: "string", Priority: 1, Description: "The groups it grants it to."},
	{Name: "ServiceAccounts", Type: "string", Priority: 1, Description: "The service accounts it grants it to."},
}

func bindingCells(ref rbacv1.RoleRef, subjects []rbacv1.Subject) []any {
	var users, groups, sas []string
	for _, s := range subjects {
		switch s.Kind {
		case rbacv1.UserKind:
			users = append(users, s.Name)
		case rbacv1.GroupKind:
			groups = append(groups, s.Name)
		case rbacv1.ServiceAccountKind:
			sas = append(sas, s.Namespace+"/"+s.Name)
		}
	}
	return []any{ref.Kind + "/" + ref.Name, strings.Join(users, ", "), strings.Join(groups, ", "), strings.Join(sas, ", ")}
}
