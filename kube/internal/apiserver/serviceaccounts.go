package apiserver

import (
	"strconv"

	corev1 "k8s.io/api/core/v1"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func init() { register(serviceAccounts) }

// serviceAccounts are identities for pods (every namespace gets
// "default", from the controllers), with a token subresource that issues
// their tokens (see EnableServiceAccountTokens).
func serviceAccounts() *resource {
	return &resource{
		gvk:    corev1.SchemeGroupVersion.WithKind("ServiceAccount"),
		plural: "serviceaccounts", singular: "serviceaccount", namespaced: true, shortNames: []string{"sa"},
		newObj:    func() runtime.Object { return &corev1.ServiceAccount{} },
		validName: apivalidation.NameIsDNSSubdomain,
		prepare:   func(runtime.Object, runtime.Object) {},
		validate:  func(runtime.Object, runtime.Object) field.ErrorList { return nil },
		handlers:  map[string]handler{"token": serveTokenRequest},
		subKinds:  map[string]metav1.APIResource{"token": tokenRequestKind},
		columns:   []metav1.TableColumnDefinition{{Name: "Secrets", Type: "string", Description: "The number of secrets."}},
		cells: func(obj runtime.Object) []any {
			return []any{strconv.Itoa(len(obj.(*corev1.ServiceAccount).Secrets))}
		},
	}
}
