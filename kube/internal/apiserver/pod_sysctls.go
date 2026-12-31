package apiserver

import (
	"regexp"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// sysctlName is a sysctl's name, dotted or slashed, as Kubernetes'
// validation has it.
var sysctlName = regexp.MustCompile(`^([a-z0-9]([-_a-z0-9]*[a-z0-9])?[\./])*[a-z0-9]([-_a-z0-9]*[a-z0-9])?$`)

// maxSysctlName is the longest sysctl name Kubernetes takes.
const maxSysctlName = 253

// validateSysctls checks a pod's sysctls as kube-apiserver does: valid
// names, each once, none of the network's on the node's network.
func validateSysctls(sc *corev1.PodSecurityContext, hostNet bool, path *field.Path) field.ErrorList {
	if sc == nil {
		return nil
	}
	var errs field.ErrorList
	seen := sets.New[string]()
	for i, s := range sc.Sysctls {
		p := path.Index(i).Child("name")
		switch {
		case s.Name == "":
			errs = append(errs, field.Required(p, ""))
		case len(s.Name) > maxSysctlName:
			errs = append(errs, field.TooLong(p, "", maxSysctlName))
		case !sysctlName.MatchString(s.Name):
			errs = append(errs, field.Invalid(p, s.Name, "must have at most 253 characters and match regex "+sysctlName.String()))
		case seen.Has(s.Name):
			errs = append(errs, field.Duplicate(p, s.Name))
		case hostNet && (len(s.Name) > 4 && (s.Name[:4] == "net." || s.Name[:4] == "net/")):
			errs = append(errs, field.Invalid(p, s.Name, "may not be specified when 'hostNetwork' is true"))
		}
		seen.Insert(s.Name)
	}
	return errs
}
