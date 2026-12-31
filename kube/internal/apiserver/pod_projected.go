package apiserver

import (
	"fmt"
	"path"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1validation "k8s.io/apimachinery/pkg/apis/meta/v1/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// A pod certificate's longest life: 91 days, a day for Kubernetes' own
// signers (Kubernetes' MaxMaxExpirationSeconds and
// KubernetesMaxMaxExpirationSeconds).
const (
	maxPodCertificateSeconds           = 91 * 86400
	maxKubernetesPodCertificateSeconds = 86400
	minPodCertificateSeconds           = 3600
)

// podCertificateKeyTypes are the keys the node can make for a pod
// certificate.
var podCertificateKeyTypes = []string{"RSA3072", "RSA4096", "ECDSAP256", "ECDSAP384", "ECDSAP521", "ED25519"}

// validateTrustProjections checks the pod's projected clusterTrustBundle
// and podCertificate sources as Kubernetes does, with its messages.
func validateTrustProjections(vols []corev1.Volume, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	for i, v := range vols {
		if v.Projected == nil {
			continue
		}
		for j, s := range v.Projected.Sources {
			sp := p.Index(i).Child("projected", "sources").Index(j)
			if s.ClusterTrustBundle != nil {
				errs = append(errs, validateCTBProjection(s.ClusterTrustBundle, sp.Child("clusterTrustBundle"))...)
			}
			if s.PodCertificate != nil {
				errs = append(errs, validatePodCertificateProjection(s.PodCertificate, sp.Child("podCertificate"))...)
			}
		}
	}
	return errs
}

func validateCTBProjection(c *corev1.ClusterTrustBundleProjection, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	switch {
	case c.Name != nil && c.SignerName != nil:
		errs = append(errs, field.Invalid(p, "", "only one of name and signerName may be used"))
	case c.Name != nil:
		if *c.Name == "" {
			errs = append(errs, field.Required(p.Child("name"), "must be a valid object name"))
		}
		if c.LabelSelector != nil {
			errs = append(errs, field.Invalid(p.Child("labelSelector"), c.LabelSelector, "labelSelector must be unset if name is specified"))
		}
	case c.SignerName != nil:
		errs = append(errs, signerName(*c.SignerName, p.Child("signerName"))...)
		errs = append(errs, metav1validation.ValidateLabelSelector(c.LabelSelector, metav1validation.LabelSelectorValidationOptions{}, p.Child("labelSelector"))...)
	default:
		errs = append(errs, field.Required(p, "either name or signerName must be specified"))
	}
	if c.Path == "" {
		errs = append(errs, field.Required(p.Child("path"), ""))
	}
	return append(errs, localPath(c.Path, p.Child("path"))...)
}

func validatePodCertificateProjection(c *corev1.PodCertificateProjection, p *field.Path) field.ErrorList {
	errs := signerName(c.SignerName, p.Child("signerName"))
	known := false
	for _, k := range podCertificateKeyTypes {
		known = known || c.KeyType == k
	}
	if !known {
		errs = append(errs, field.NotSupported(p.Child("keyType"), c.KeyType, podCertificateKeyTypes))
	}
	if e := c.MaxExpirationSeconds; e != nil {
		if *e < minPodCertificateSeconds {
			errs = append(errs, field.Invalid(p.Child("maxExpirationSeconds"), *e, "if provided, maxExpirationSeconds must be >= 3600"))
		}
		limit := int32(maxPodCertificateSeconds)
		if strings.HasPrefix(c.SignerName, "kubernetes.io/") {
			limit = maxKubernetesPodCertificateSeconds
		}
		if *e > limit {
			errs = append(errs, field.Invalid(p.Child("maxExpirationSeconds"), *e, fmt.Sprintf("if provided, maxExpirationSeconds must be <= %d", limit)))
		}
	}
	paths := 0
	for name, v := range map[string]string{"credentialBundlePath": c.CredentialBundlePath, "keyPath": c.KeyPath, "certificateChainPath": c.CertificateChainPath} {
		if v != "" {
			paths++
			errs = append(errs, localPath(v, p.Child(name))...)
		}
	}
	if paths == 0 {
		errs = append(errs, field.Required(p, "specify at least one of credentialBundlePath, keyPath, and certificateChainPath"))
	}
	return errs
}

// localPath checks a file's path stays in its volume: relative, without
// "..", not starting with "..".
func localPath(v string, p *field.Path) field.ErrorList {
	switch {
	case v == "":
		return nil
	case path.IsAbs(v):
		return field.ErrorList{field.Invalid(p, v, "must be a relative path")}
	case strings.HasPrefix(v, ".."):
		return field.ErrorList{field.Invalid(p, v, "must not start with '..'")}
	}
	for _, part := range strings.Split(v, "/") {
		if part == ".." {
			return field.ErrorList{field.Invalid(p, v, "must not contain '..'")}
		}
	}
	return nil
}
