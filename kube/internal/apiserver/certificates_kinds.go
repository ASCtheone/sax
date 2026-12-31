package apiserver

import (
	"crypto/x509"
	"encoding/pem"
	"strings"
	"time"

	certificatesv1 "k8s.io/api/certificates/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	"k8s.io/apimachinery/pkg/api/validation/path"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/duration"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// certificates.k8s.io/v1: CertificateSigningRequests (with /approval and
// /status), ClusterTrustBundles and PodCertificateRequests, stored and
// validated as Kubernetes does. sax k signs no CSR itself yet: a signer
// controller (or kubectl certificate approve and a signer of one's own)
// does.
func init() {
	register(certificateSigningRequests)
	register(clusterTrustBundles)
	register(podCertificateRequests)
}

var keyUsages = sets.New(
	certificatesv1.UsageSigning, certificatesv1.UsageDigitalSignature, certificatesv1.UsageContentCommitment,
	certificatesv1.UsageKeyEncipherment, certificatesv1.UsageKeyAgreement, certificatesv1.UsageDataEncipherment,
	certificatesv1.UsageCertSign, certificatesv1.UsageCRLSign, certificatesv1.UsageEncipherOnly,
	certificatesv1.UsageDecipherOnly, certificatesv1.UsageAny, certificatesv1.UsageServerAuth,
	certificatesv1.UsageClientAuth, certificatesv1.UsageCodeSigning, certificatesv1.UsageEmailProtection,
	certificatesv1.UsageSMIME, certificatesv1.UsageIPsecEndSystem, certificatesv1.UsageIPsecTunnel,
	certificatesv1.UsageIPsecUser, certificatesv1.UsageTimestamping, certificatesv1.UsageOCSPSigning,
	certificatesv1.UsageMicrosoftSGC, certificatesv1.UsageNetscapeSGC)

// minCertificateSeconds is the shortest certificate a CSR may ask for.
const minCertificateSeconds = 600

func certificateSigningRequests() *resource {
	return &resource{
		gvk:    certificatesv1.SchemeGroupVersion.WithKind("CertificateSigningRequest"),
		plural: "certificatesigningrequests", singular: "certificatesigningrequest", shortNames: []string{"csr"},
		newObj:    func() runtime.Object { return &certificatesv1.CertificateSigningRequest{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true,
		prepare: func(obj, old runtime.Object) {
			csr := obj.(*certificatesv1.CertificateSigningRequest)
			if o, ok := old.(*certificatesv1.CertificateSigningRequest); ok {
				csr.Spec = o.Spec // the request can't change
			}
			stampConditions(csr)
		},
		creator: func(u User, obj runtime.Object) {
			sp := &obj.(*certificatesv1.CertificateSigningRequest).Spec
			sp.Username, sp.UID, sp.Groups, sp.Extra = u.Name, u.UID, u.Groups, nil
			for k, v := range u.Extra {
				if sp.Extra == nil {
					sp.Extra = map[string]certificatesv1.ExtraValue{}
				}
				sp.Extra[k] = v
			}
		},
		validate: validateCSR,
		subWrites: map[string]func(cur, obj runtime.Object) (runtime.Object, error){
			"approval": csrApproval,
			"status":   csrStatus,
		},
		fields: func(obj runtime.Object) fields.Set {
			return fields.Set{"spec.signerName": obj.(*certificatesv1.CertificateSigningRequest).Spec.SignerName}
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "SignerName", Type: "string", Description: "Who is asked to sign it."},
			{Name: "Requestor", Type: "string", Description: "Who asked."},
			{Name: "RequestedDuration", Type: "string", Description: "How long the certificate should last."},
			{Name: "Condition", Type: "string", Description: "Whether it is approved, denied, issued or failed."},
		},
		cells: func(obj runtime.Object) []any {
			csr := obj.(*certificatesv1.CertificateSigningRequest)
			dur := "<none>"
			if s := csr.Spec.ExpirationSeconds; s != nil {
				dur = duration.HumanDuration(time.Duration(*s) * time.Second)
			}
			return []any{csr.Spec.SignerName, csr.Spec.Username, dur, csrCondition(csr)}
		},
	}
}

// csrCondition is kubectl's Condition column.
func csrCondition(csr *certificatesv1.CertificateSigningRequest) string {
	var s []string
	decided := false
	for _, c := range csr.Status.Conditions {
		switch c.Type {
		case certificatesv1.CertificateApproved, certificatesv1.CertificateDenied:
			decided = true
			s = append(s, string(c.Type))
		case certificatesv1.CertificateFailed:
			s = append(s, string(c.Type))
		}
	}
	if !decided {
		s = append([]string{"Pending"}, s...)
	}
	if len(csr.Status.Certificate) > 0 {
		s = append(s, "Issued")
	}
	return strings.Join(s, ",")
}

// stampConditions sets the times a condition was written that its
// writer left out.
func stampConditions(csr *certificatesv1.CertificateSigningRequest) {
	now := metav1.NewTime(time.Now().Truncate(time.Second))
	for i := range csr.Status.Conditions {
		c := &csr.Status.Conditions[i]
		if c.LastUpdateTime.IsZero() {
			c.LastUpdateTime = now
		}
		if c.LastTransitionTime.IsZero() {
			c.LastTransitionTime = now
		}
	}
}

func isApproval(t certificatesv1.RequestConditionType) bool {
	return t == certificatesv1.CertificateApproved || t == certificatesv1.CertificateDenied
}

// csrApproval is a write to /approval: it changes the conditions only.
func csrApproval(cur, obj runtime.Object) (runtime.Object, error) {
	out := cur.DeepCopyObject().(*certificatesv1.CertificateSigningRequest)
	out.ObjectMeta = obj.(*certificatesv1.CertificateSigningRequest).ObjectMeta
	out.Status.Conditions = obj.(*certificatesv1.CertificateSigningRequest).Status.Conditions
	return out, nil
}

// csrStatus is a write to /status: the status, but for the approval
// conditions, which only /approval changes.
func csrStatus(cur, obj runtime.Object) (runtime.Object, error) {
	c, n := cur.(*certificatesv1.CertificateSigningRequest), obj.(*certificatesv1.CertificateSigningRequest)
	out := c.DeepCopy()
	out.ObjectMeta = n.ObjectMeta
	out.Status = *n.Status.DeepCopy()
	out.Status.Conditions = nil
	for _, cond := range c.Status.Conditions {
		if isApproval(cond.Type) {
			out.Status.Conditions = append(out.Status.Conditions, cond)
		}
	}
	for _, cond := range n.Status.Conditions {
		if !isApproval(cond.Type) {
			out.Status.Conditions = append(out.Status.Conditions, cond)
		}
	}
	return out, nil
}

func validateCSR(obj, old runtime.Object) field.ErrorList {
	csr := obj.(*certificatesv1.CertificateSigningRequest)
	sp := csr.Spec
	var errs field.ErrorList
	if block, _ := pem.Decode(sp.Request); block == nil || block.Type != "CERTIFICATE REQUEST" {
		errs = append(errs, field.Invalid(specPath.Child("request"), "", "PEM block type must be CERTIFICATE REQUEST"))
	} else if _, err := x509.ParseCertificateRequest(block.Bytes); err != nil {
		errs = append(errs, field.Invalid(specPath.Child("request"), "", err.Error()))
	}
	errs = append(errs, signerName(sp.SignerName, specPath.Child("signerName"))...)
	if len(sp.Usages) == 0 {
		errs = append(errs, field.Required(specPath.Child("usages"), ""))
	}
	for i, u := range sp.Usages {
		if !keyUsages.Has(u) {
			errs = append(errs, field.NotSupported(specPath.Child("usages").Index(i), u, sets.List(keyUsages)))
		}
	}
	if e := sp.ExpirationSeconds; e != nil && *e < minCertificateSeconds {
		errs = append(errs, field.Invalid(specPath.Child("expirationSeconds"), *e, "may not specify a duration less than 600 seconds (10 minutes)"))
	}
	errs = append(errs, validateCSRStatus(csr)...)
	if o, ok := old.(*certificatesv1.CertificateSigningRequest); ok {
		errs = append(errs, validateCSRStatusUpdate(csr, o)...)
	}
	return errs
}

func validateCSRStatus(csr *certificatesv1.CertificateSigningRequest) field.ErrorList {
	var errs field.ErrorList
	cp := field.NewPath("status", "conditions")
	seen := map[certificatesv1.RequestConditionType]bool{}
	for i, c := range csr.Status.Conditions {
		p := cp.Index(i)
		if c.Type == "" {
			errs = append(errs, field.Required(p.Child("type"), ""))
		}
		if seen[c.Type] && (isApproval(c.Type) || c.Type == certificatesv1.CertificateFailed) {
			errs = append(errs, field.Duplicate(p.Child("type"), c.Type))
		}
		seen[c.Type] = true
		if isApproval(c.Type) && c.Status != "True" {
			errs = append(errs, field.NotSupported(p.Child("status"), c.Status, []string{"True"}))
		}
	}
	if seen[certificatesv1.CertificateApproved] && seen[certificatesv1.CertificateDenied] {
		errs = append(errs, field.Invalid(cp, "", "Approved and Denied conditions are mutually exclusive"))
	}
	if cert := csr.Status.Certificate; len(cert) > 0 {
		if !seen[certificatesv1.CertificateApproved] || seen[certificatesv1.CertificateFailed] {
			errs = append(errs, field.Invalid(field.NewPath("status", "certificate"), "", "may only be set when the request is approved and not failed"))
		}
		errs = append(errs, pemCertificates(cert, field.NewPath("status", "certificate"))...)
	}
	return errs
}

// validateCSRStatusUpdate keeps decisions: an approval or denial can't
// be taken back, and an issued certificate can't change.
func validateCSRStatusUpdate(csr, old *certificatesv1.CertificateSigningRequest) field.ErrorList {
	var errs field.ErrorList
	has := map[certificatesv1.RequestConditionType]bool{}
	for _, c := range csr.Status.Conditions {
		has[c.Type] = true
	}
	for _, c := range old.Status.Conditions {
		if (isApproval(c.Type) || c.Type == certificatesv1.CertificateFailed) && !has[c.Type] {
			errs = append(errs, field.Forbidden(field.NewPath("status", "conditions"), "updates may not remove a condition of type "+string(c.Type)))
		}
	}
	if len(old.Status.Certificate) > 0 && !apiequality.Semantic.DeepEqual(old.Status.Certificate, csr.Status.Certificate) {
		errs = append(errs, field.Forbidden(field.NewPath("status", "certificate"), "updates may not modify existing certificate content"))
	}
	return errs
}

// pemCertificates checks data is PEM CERTIFICATE blocks, at least one,
// each a parseable certificate.
func pemCertificates(data []byte, p *field.Path) field.ErrorList {
	n := 0
	for rest := data; len(strings.TrimSpace(string(rest))) > 0; n++ {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil || block.Type != "CERTIFICATE" {
			return field.ErrorList{field.Invalid(p, "<value omitted>", "must contain only PEM CERTIFICATE blocks")}
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return field.ErrorList{field.Invalid(p, "<value omitted>", "a certificate: "+err.Error())}
		}
	}
	if n == 0 {
		return field.ErrorList{field.Required(p, "must contain at least one certificate")}
	}
	return nil
}

func clusterTrustBundles() *resource {
	return &resource{
		gvk:    certificatesv1.SchemeGroupVersion.WithKind("ClusterTrustBundle"),
		plural: "clustertrustbundles", singular: "clustertrustbundle",
		newObj:    func() runtime.Object { return &certificatesv1.ClusterTrustBundle{} },
		validName: path.ValidatePathSegmentName,
		prepare:   noPrepare,
		validate: func(obj, old runtime.Object) field.ErrorList {
			b := obj.(*certificatesv1.ClusterTrustBundle)
			var errs field.ErrorList
			if s := b.Spec.SignerName; s != "" {
				errs = append(errs, signerName(s, specPath.Child("signerName"))...)
				if prefix := strings.ReplaceAll(s, "/", ":") + ":"; !strings.HasPrefix(b.Name, prefix) {
					errs = append(errs, field.Invalid(field.NewPath("metadata", "name"), b.Name, "must begin with "+prefix))
				}
			} else if strings.Contains(b.Name, ":") {
				errs = append(errs, field.Invalid(field.NewPath("metadata", "name"), b.Name, "a ClusterTrustBundle without a signer may not have ':' in its name"))
			}
			errs = append(errs, pemCertificates([]byte(b.Spec.TrustBundle), specPath.Child("trustBundle"))...)
			if o, ok := old.(*certificatesv1.ClusterTrustBundle); ok {
				errs = append(errs, immutable(o.Spec.SignerName != b.Spec.SignerName, specPath.Child("signerName"), b.Spec.SignerName)...)
			}
			return errs
		},
		fields: func(obj runtime.Object) fields.Set {
			return fields.Set{"spec.signerName": obj.(*certificatesv1.ClusterTrustBundle).Spec.SignerName}
		},
		columns: []metav1.TableColumnDefinition{{Name: "SignerName", Type: "string", Description: "The signer whose roots it holds."}},
		cells: func(obj runtime.Object) []any {
			return []any{orNone(obj.(*certificatesv1.ClusterTrustBundle).Spec.SignerName)}
		},
	}
}

// defaultPodCertificateSeconds is a PodCertificateRequest's longest
// certificate, unless it asks for less.
const defaultPodCertificateSeconds = 86400

func podCertificateRequests() *resource {
	return &resource{
		gvk:    certificatesv1.SchemeGroupVersion.WithKind("PodCertificateRequest"),
		plural: "podcertificaterequests", singular: "podcertificaterequest", namespaced: true,
		newObj:    func() runtime.Object { return &certificatesv1.PodCertificateRequest{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true,
		prepare: func(obj, _ runtime.Object) {
			if sp := &obj.(*certificatesv1.PodCertificateRequest).Spec; sp.MaxExpirationSeconds == nil {
				s := int32(defaultPodCertificateSeconds)
				sp.MaxExpirationSeconds = &s
			}
		},
		validate: validatePodCertificateRequest,
		fields: func(obj runtime.Object) fields.Set {
			sp := obj.(*certificatesv1.PodCertificateRequest).Spec
			return fields.Set{"spec.signerName": sp.SignerName, "spec.podName": sp.PodName, "spec.nodeName": string(sp.NodeName)}
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "SignerName", Type: "string", Description: "Who is asked to sign it."},
			{Name: "PodName", Type: "string", Description: "The pod it is for."},
			{Name: "ServiceAccountName", Type: "string", Description: "The pod's service account."},
			{Name: "NodeName", Type: "string", Description: "The pod's node."},
		},
		cells: func(obj runtime.Object) []any {
			sp := obj.(*certificatesv1.PodCertificateRequest).Spec
			return []any{sp.SignerName, sp.PodName, sp.ServiceAccountName, string(sp.NodeName)}
		},
	}
}

func validatePodCertificateRequest(obj, old runtime.Object) field.ErrorList {
	sp := obj.(*certificatesv1.PodCertificateRequest).Spec
	errs := signerName(sp.SignerName, specPath.Child("signerName"))
	for name, v := range map[string]string{"podName": sp.PodName, "podUID": string(sp.PodUID), "serviceAccountName": sp.ServiceAccountName,
		"serviceAccountUID": string(sp.ServiceAccountUID), "nodeName": string(sp.NodeName), "nodeUID": string(sp.NodeUID)} {
		errs = append(errs, required(v, specPath.Child(name))...)
	}
	if e := sp.MaxExpirationSeconds; e != nil && (*e < 3600 || *e > 91*86400) {
		errs = append(errs, field.Invalid(specPath.Child("maxExpirationSeconds"), *e, "must be in the range [3600, 7862400]"))
	}
	if len(sp.StubPKCS10Request) == 0 {
		errs = append(errs, field.Required(specPath.Child("stubPKCS10Request"), ""))
	} else if _, err := x509.ParseCertificateRequest(sp.StubPKCS10Request); err != nil {
		errs = append(errs, field.Invalid(specPath.Child("stubPKCS10Request"), "", err.Error()))
	}
	if o, ok := old.(*certificatesv1.PodCertificateRequest); ok {
		errs = append(errs, immutable(!apiequality.Semantic.DeepEqual(o.Spec, sp), specPath, "")...)
	}
	return errs
}
