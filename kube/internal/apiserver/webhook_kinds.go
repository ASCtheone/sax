package apiserver

import (
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func init() {
	register(mutatingWebhookConfigurations)
	register(validatingWebhookConfigurations)
}

// Kubernetes' defaults for a webhook, which the API leaves out.
const (
	webhookDefaultTimeout = int32(10)
	webhookDefaultPort    = int32(443)
)

var webhookColumns = []metav1.TableColumnDefinition{{Name: "Webhooks", Type: "integer", Description: "How many webhooks it has."}}

func mutatingWebhookConfigurations() *resource {
	return &resource{
		gvk:    admissionregistrationv1.SchemeGroupVersion.WithKind("MutatingWebhookConfiguration"),
		plural: "mutatingwebhookconfigurations", singular: "mutatingwebhookconfiguration",
		categories: []string{"api-extensions"},
		newObj:     func() runtime.Object { return &admissionregistrationv1.MutatingWebhookConfiguration{} },
		validName:  apivalidation.NameIsDNSSubdomain,
		prepare: func(obj, _ runtime.Object) {
			for i := range obj.(*admissionregistrationv1.MutatingWebhookConfiguration).Webhooks {
				defaultMutatingWebhook(&obj.(*admissionregistrationv1.MutatingWebhookConfiguration).Webhooks[i])
			}
		},
		validate: func(obj, _ runtime.Object) field.ErrorList {
			hooks := obj.(*admissionregistrationv1.MutatingWebhookConfiguration).Webhooks
			specs := make([]webhookSpec, len(hooks))
			for i := range hooks {
				specs[i] = mutatingSpec(&hooks[i])
			}
			return validateWebhooks(specs)
		},
		columns: webhookColumns,
		cells: func(obj runtime.Object) []any {
			return []any{int64(len(obj.(*admissionregistrationv1.MutatingWebhookConfiguration).Webhooks))}
		},
	}
}

func validatingWebhookConfigurations() *resource {
	return &resource{
		gvk:    admissionregistrationv1.SchemeGroupVersion.WithKind("ValidatingWebhookConfiguration"),
		plural: "validatingwebhookconfigurations", singular: "validatingwebhookconfiguration",
		categories: []string{"api-extensions"},
		newObj:     func() runtime.Object { return &admissionregistrationv1.ValidatingWebhookConfiguration{} },
		validName:  apivalidation.NameIsDNSSubdomain,
		prepare: func(obj, _ runtime.Object) {
			for i := range obj.(*admissionregistrationv1.ValidatingWebhookConfiguration).Webhooks {
				defaultValidatingWebhook(&obj.(*admissionregistrationv1.ValidatingWebhookConfiguration).Webhooks[i])
			}
		},
		validate: func(obj, _ runtime.Object) field.ErrorList {
			hooks := obj.(*admissionregistrationv1.ValidatingWebhookConfiguration).Webhooks
			specs := make([]webhookSpec, len(hooks))
			for i := range hooks {
				specs[i] = validatingSpec(&hooks[i])
			}
			return validateWebhooks(specs)
		},
		columns: webhookColumns,
		cells: func(obj runtime.Object) []any {
			return []any{int64(len(obj.(*admissionregistrationv1.ValidatingWebhookConfiguration).Webhooks))}
		},
	}
}

// webhookSpec is what a mutating and a validating webhook share, so
// that one validation, matcher and caller serve both.
type webhookSpec struct {
	Name                    string
	ClientConfig            admissionregistrationv1.WebhookClientConfig
	Rules                   []admissionregistrationv1.RuleWithOperations
	FailurePolicy           *admissionregistrationv1.FailurePolicyType
	MatchPolicy             *admissionregistrationv1.MatchPolicyType
	NamespaceSelector       *metav1.LabelSelector
	ObjectSelector          *metav1.LabelSelector
	SideEffects             *admissionregistrationv1.SideEffectClass
	TimeoutSeconds          *int32
	AdmissionReviewVersions []string
	MatchConditions         []admissionregistrationv1.MatchCondition
	// ReinvocationPolicy is nil for a validating webhook
	ReinvocationPolicy *admissionregistrationv1.ReinvocationPolicyType
}

func mutatingSpec(h *admissionregistrationv1.MutatingWebhook) webhookSpec {
	reinvoke := h.ReinvocationPolicy
	if reinvoke == nil {
		never := admissionregistrationv1.NeverReinvocationPolicy
		reinvoke = &never
	}
	return webhookSpec{Name: h.Name, ClientConfig: h.ClientConfig, Rules: h.Rules, FailurePolicy: h.FailurePolicy,
		MatchPolicy: h.MatchPolicy, NamespaceSelector: h.NamespaceSelector, ObjectSelector: h.ObjectSelector,
		SideEffects: h.SideEffects, TimeoutSeconds: h.TimeoutSeconds, AdmissionReviewVersions: h.AdmissionReviewVersions,
		MatchConditions: h.MatchConditions, ReinvocationPolicy: reinvoke}
}

func validatingSpec(h *admissionregistrationv1.ValidatingWebhook) webhookSpec {
	return webhookSpec{Name: h.Name, ClientConfig: h.ClientConfig, Rules: h.Rules, FailurePolicy: h.FailurePolicy,
		MatchPolicy: h.MatchPolicy, NamespaceSelector: h.NamespaceSelector, ObjectSelector: h.ObjectSelector,
		SideEffects: h.SideEffects, TimeoutSeconds: h.TimeoutSeconds, AdmissionReviewVersions: h.AdmissionReviewVersions,
		MatchConditions: h.MatchConditions}
}

// defaultMutatingWebhook is Kubernetes' defaulting of a mutating webhook.
func defaultMutatingWebhook(h *admissionregistrationv1.MutatingWebhook) {
	defaultWebhookCommon(&h.FailurePolicy, &h.MatchPolicy, &h.NamespaceSelector, &h.ObjectSelector, &h.TimeoutSeconds, h.Rules, &h.ClientConfig)
	if h.ReinvocationPolicy == nil {
		never := admissionregistrationv1.NeverReinvocationPolicy
		h.ReinvocationPolicy = &never
	}
}

// defaultValidatingWebhook is Kubernetes' defaulting of a validating one.
func defaultValidatingWebhook(h *admissionregistrationv1.ValidatingWebhook) {
	defaultWebhookCommon(&h.FailurePolicy, &h.MatchPolicy, &h.NamespaceSelector, &h.ObjectSelector, &h.TimeoutSeconds, h.Rules, &h.ClientConfig)
}

func defaultWebhookCommon(fp **admissionregistrationv1.FailurePolicyType, mp **admissionregistrationv1.MatchPolicyType,
	nsSel, objSel **metav1.LabelSelector, timeout **int32, rules []admissionregistrationv1.RuleWithOperations,
	cc *admissionregistrationv1.WebhookClientConfig) {
	if *fp == nil {
		fail := admissionregistrationv1.Fail
		*fp = &fail
	}
	if *mp == nil {
		eq := admissionregistrationv1.Equivalent
		*mp = &eq
	}
	if *nsSel == nil {
		*nsSel = &metav1.LabelSelector{}
	}
	if *objSel == nil {
		*objSel = &metav1.LabelSelector{}
	}
	if *timeout == nil {
		t := webhookDefaultTimeout
		*timeout = &t
	}
	for i := range rules {
		if rules[i].Scope == nil {
			all := admissionregistrationv1.AllScopes
			rules[i].Scope = &all
		}
	}
	if cc.Service != nil && cc.Service.Port == nil {
		p := webhookDefaultPort
		cc.Service.Port = &p
	}
}
