package apiserver

import (
	"context"
	"fmt"
	"slices"
	"sync"

	admissionv1 "k8s.io/api/admission/v1"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
)

// EnableAdmissionWebhooks calls the Mutating- and
// ValidatingWebhookConfigurations' webhooks on every write (before the
// server serves; after the other admitters, as Kubernetes calls webhooks
// after its built-in admission), from configurations it follows until
// ctx ends.
func (s *Server) EnableAdmissionWebhooks(ctx context.Context, logf func(string, ...any)) error {
	c := newWebhookCache(s, logf)
	for _, plural := range webhookPlurals {
		rev, err := c.list(plural)
		if err != nil {
			return err
		}
		go c.follow(ctx, plural, rev)
	}
	s.AddAdmitter(&webhookAdmission{s: s, cache: c, logf: logf})
	return nil
}

// webhookAdmission is the Admitter calling webhooks: the mutating ones
// in turn, each IfNeeded one again once if a later one changed the
// object; then the validating ones, all at once.
type webhookAdmission struct {
	s     *Server
	cache *webhookCache
	logf  func(string, ...any)
}

// webhookExempt are the resources no webhook sees, as in Kubernetes: a
// broken webhook must not lock its own configuration.
var webhookExempt = []string{"mutatingwebhookconfigurations", "validatingwebhookconfigurations",
	"validatingadmissionpolicies", "validatingadmissionpolicybindings", "mutatingadmissionpolicies", "mutatingadmissionpolicybindings"}

func exemptFromWebhooks(req AdmissionRequest) bool {
	return req.Resource.Group == admissionregistrationv1.GroupName && slices.Contains(webhookExempt, req.Resource.Resource)
}

func (a *webhookAdmission) Mutate(ctx context.Context, req AdmissionRequest) (runtime.Object, error) {
	if req.Operation == OpDelete || exemptFromWebhooks(req) {
		return nil, nil
	}
	hooks, _ := a.cache.hooks()
	obj, lastChange := req.Object, -1
	called := make([]bool, len(hooks))
	for i, h := range hooks {
		r := req
		r.Object = obj
		out, ok, err := a.callMutating(ctx, h, r)
		if err != nil {
			return nil, err
		}
		called[i] = ok
		if out != nil {
			obj, lastChange = out, i
		}
	}
	// a webhook that ran before a later one changed the object sees it
	// again, once (reinvocationPolicy IfNeeded)
	for i, h := range hooks[:max(lastChange, 0)] {
		if !called[i] || !h.reinvocable() {
			continue
		}
		r := req
		r.Object = obj
		out, _, err := a.callMutating(ctx, h, r)
		if err != nil {
			return nil, err
		}
		if out != nil {
			obj = out
		}
	}
	if lastChange < 0 {
		return nil, nil
	}
	return obj, nil
}

func (a *webhookAdmission) Validate(ctx context.Context, req AdmissionRequest) error {
	if exemptFromWebhooks(req) {
		return nil
	}
	mutating, validating := a.cache.hooks()
	if req.Operation == OpDelete {
		// mutating webhooks see deletes too, with nothing to patch
		for _, h := range mutating {
			if _, _, err := a.callMutating(ctx, h, req); err != nil {
				return err
			}
		}
	}
	errs := make([]error, len(validating))
	var wg sync.WaitGroup
	for i, h := range validating {
		wg.Go(func() { errs[i] = a.callValidating(ctx, h, req) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// callMutating calls h if it matches req: the object it patched (nil if
// none), and whether it was called.
func (a *webhookAdmission) callMutating(ctx context.Context, h *webhook, req AdmissionRequest) (runtime.Object, bool, error) {
	inv, resp, err := a.call(ctx, h, req)
	if inv == nil || err != nil {
		return nil, inv != nil, err
	}
	if resp == nil { // failed, ignored
		return nil, true, nil
	}
	if !resp.Allowed {
		return nil, true, webhookDenied(h.spec.Name, resp.Result)
	}
	if len(resp.Patch) == 0 || req.Object == nil {
		return nil, true, nil
	}
	out, err := applyWebhookPatch(inv, resp.Patch)
	if err != nil {
		return nil, true, a.failed(h, err)
	}
	return out, true, nil
}

func (a *webhookAdmission) callValidating(ctx context.Context, h *webhook, req AdmissionRequest) error {
	_, resp, err := a.call(ctx, h, req)
	if err != nil || resp == nil {
		return err
	}
	if !resp.Allowed {
		return webhookDenied(h.spec.Name, resp.Result)
	}
	return nil
}

// call sends h req's review if h matches: the invocation (nil if h
// doesn't match) and the answer (nil if the call failed and h's
// failurePolicy ignores that).
func (a *webhookAdmission) call(ctx context.Context, h *webhook, req AdmissionRequest) (*webhookInvocation, *admissionv1.AdmissionResponse, error) {
	inv, err := a.s.matchWebhook(ctx, h, req)
	if inv == nil || err != nil {
		return nil, nil, err
	}
	if req.DryRun && !sideEffectFree(h) {
		return inv, nil, apierrors.NewBadRequest(fmt.Sprintf("admission webhook %q does not support dry run", h.spec.Name))
	}
	resp, err := a.post(ctx, inv, req)
	if err != nil {
		return inv, nil, a.failed(h, err)
	}
	return inv, resp, nil
}

func sideEffectFree(h *webhook) bool {
	se := h.spec.SideEffects
	return se != nil && (*se == admissionregistrationv1.SideEffectClassNone || *se == admissionregistrationv1.SideEffectClassNoneOnDryRun)
}

func (a *webhookAdmission) post(ctx context.Context, inv *webhookInvocation, req AdmissionRequest) (*admissionv1.AdmissionResponse, error) {
	h := inv.hook
	if !slices.Contains(h.spec.AdmissionReviewVersions, "v1") {
		return nil, fmt.Errorf("webhook does not accept admission.k8s.io/v1 AdmissionReview (only %v)", h.spec.AdmissionReviewVersions)
	}
	target, err := a.s.webhookTarget(h.spec.ClientConfig)
	if err != nil {
		return nil, err
	}
	review, err := admissionReview(inv, req)
	if err != nil {
		return nil, err
	}
	var got admissionv1.AdmissionReview
	if err := postWebhook(ctx, target, h.timeout(), review, &got); err != nil {
		return nil, fmt.Errorf("failed to call webhook: %w", err)
	}
	// warnings and audit annotations are not passed on (yet)
	return checkReview(review, &got, h.mutating)
}

// failed is a webhook's failure: nothing with failurePolicy Ignore
// (logged), else the request fails.
func (a *webhookAdmission) failed(h *webhook, err error) error {
	if h.failOpen() {
		a.logf("admission webhook %q failed, ignored: %v", h.spec.Name, err)
		return nil
	}
	return apierrors.NewInternalError(fmt.Errorf("failed calling webhook %q: %w", h.spec.Name, err))
}
