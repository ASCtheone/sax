package apiserver

import (
	"context"
	"fmt"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/admission"
	webhookrules "k8s.io/apiserver/pkg/admission/plugin/webhook/predicates/rules"
	authnuser "k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/authorization/authorizer"

	"github.com/asc/sax/kube/internal/store"
)

// webhookInvocation is a webhook that matched a request, and the version
// it sees the objects in: the request's, or (matchPolicy Equivalent)
// another version of the same resource that its rules name.
type webhookInvocation struct {
	hook *webhook
	// from is the request's resource, res the webhook's
	from, res *resource
	obj, old  runtime.Object // in res's version
}

// matchWebhook is h's invocation for req, or nil when h doesn't apply:
// its rules (then other versions, for Equivalent), its namespace and
// object selectors, then its matchConditions, as Kubernetes checks them.
func (s *Server) matchWebhook(ctx context.Context, h *webhook, req AdmissionRequest) (*webhookInvocation, error) {
	from := s.lookup(req.Resource.GroupVersion(), req.Resource.Resource)
	if from == nil {
		return nil, nil
	}
	res := s.webhookVersion(h, req, from)
	if res == nil {
		return nil, nil
	}
	if ok, err := s.matchNamespace(h, req); !ok || err != nil {
		return nil, err
	}
	if !matchObject(h.objSel, req.Object) && !matchObject(h.objSel, req.OldObject) {
		return nil, nil
	}
	inv := &webhookInvocation{hook: h, from: from, res: res}
	var err error
	if inv.obj, err = convertForWebhook(req.Object, from, res); err != nil {
		return nil, apierrors.NewInternalError(err)
	}
	if inv.old, err = convertForWebhook(req.OldObject, from, res); err != nil {
		return nil, apierrors.NewInternalError(err)
	}
	if h.conditions == nil {
		return inv, nil
	}
	va := &admission.VersionedAttributes{Attributes: webhookAttributes(req, from.gvk, req.Resource, req.Object, req.OldObject),
		VersionedKind: res.gvk, VersionedObject: admission.NewLazyObject(inv.obj), VersionedOldObject: admission.NewLazyObject(inv.old)}
	r := h.conditions.Match(ctx, va, nil, webhookAuthorizer{s})
	if r.Error != nil {
		return nil, apierrors.NewForbidden(req.Resource.GroupResource(), req.Name,
			fmt.Errorf("webhook %q: matchConditions: %w", h.spec.Name, r.Error))
	}
	if !r.Matches {
		return nil, nil
	}
	return inv, nil
}

// webhookVersion is the version of req's resource that h's rules name:
// the request's own, else, for Equivalent, another served version of it.
func (s *Server) webhookVersion(h *webhook, req AdmissionRequest, from *resource) *resource {
	if matchRules(h.spec.Rules, webhookAttributes(req, req.Kind, req.Resource, nil, nil)) {
		return from
	}
	if h.spec.MatchPolicy != nil && *h.spec.MatchPolicy == admissionregistrationv1.Exact {
		return nil
	}
	for _, r := range s.allResources() {
		if r == from || r.gvk.Group != from.gvk.Group || r.plural != from.plural || r.gvk.Version == from.gvk.Version {
			continue
		}
		gvr := r.gvk.GroupVersion().WithResource(r.plural)
		if matchRules(h.spec.Rules, webhookAttributes(req, r.gvk, gvr, nil, nil)) {
			return r
		}
	}
	return nil
}

func matchRules(rs []admissionregistrationv1.RuleWithOperations, attr admission.Attributes) bool {
	for _, r := range rs {
		m := webhookrules.Matcher{Rule: r, Attr: attr}
		if m.Matches() {
			return true
		}
	}
	return false
}

var namespacesResource = corev1.SchemeGroupVersion.WithResource("namespaces")

// matchNamespace: a namespaced object's namespace's labels (a namespace's
// own) must match; cluster-scoped objects always do.
func (s *Server) matchNamespace(h *webhook, req AdmissionRequest) (bool, error) {
	if h.nsSel.Empty() {
		return true, nil
	}
	if req.Resource == namespacesResource {
		return matchObject(h.nsSel, req.Object) || matchObject(h.nsSel, req.OldObject), nil
	}
	if req.Namespace == "" {
		return true, nil
	}
	obj, err := s.getStored(s.namespaces, "", req.Namespace)
	if err != nil {
		return false, err
	}
	return h.nsSel.Matches(labels.Set(obj.(*corev1.Namespace).Labels)), nil
}

func matchObject(sel labels.Selector, obj runtime.Object) bool {
	if obj == nil {
		return false
	}
	if sel.Empty() {
		return true
	}
	m, err := meta.Accessor(obj)
	return err == nil && sel.Matches(labels.Set(m.GetLabels()))
}

// webhookAttributes is req as Kubernetes' admission attributes, at kind
// and resource. A namespace's own requests carry its name as namespace.
func webhookAttributes(req AdmissionRequest, kind schema.GroupVersionKind, gvr schema.GroupVersionResource, obj, old runtime.Object) admission.Attributes {
	ns := req.Namespace
	if req.Resource == namespacesResource {
		ns = req.Name
	}
	return admission.NewAttributesRecord(obj, old, kind, ns, req.Name, gvr, req.Subresource,
		admission.Operation(req.Operation), req.Options, req.DryRun, webhookUserInfo(req.User))
}

func webhookUserInfo(u User) *authnuser.DefaultInfo {
	return &authnuser.DefaultInfo{Name: u.Name, UID: u.UID, Groups: u.Groups, Extra: u.Extra}
}

// convertForWebhook is obj (of resource from) as resource to's version,
// through storage: what reading it at that version would give.
func convertForWebhook(obj runtime.Object, from, to *resource) (runtime.Object, error) {
	if obj == nil || from == to {
		return obj, nil
	}
	m, err := meta.Accessor(obj)
	if err != nil {
		return nil, err
	}
	rv := m.GetResourceVersion()
	data, err := from.encode(obj)
	if err != nil {
		return nil, fmt.Errorf("convert to %s: %w", to.gvk.GroupVersion(), err)
	}
	out, err := to.decodeStored(store.KeyValue{Key: from.key(m.GetNamespace(), m.GetName()), Value: data})
	if err != nil {
		return nil, fmt.Errorf("convert to %s: %w", to.gvk.GroupVersion(), err)
	}
	om, _ := meta.Accessor(out)
	om.SetResourceVersion(rv)
	return out, nil
}

// webhookAuthorizer is the server's authorizer as matchConditions' CEL
// sees it (authorizer.group(...).check(...)); without one, all is
// allowed, as the server allows it.
type webhookAuthorizer struct{ s *Server }

func (a webhookAuthorizer) Authorize(ctx context.Context, at authorizer.Attributes) (authorizer.Decision, string, error) {
	if a.s.authorizer == nil {
		return authorizer.DecisionAllow, "", nil
	}
	u := User{}
	if ui := at.GetUser(); ui != nil {
		u = User{Name: ui.GetName(), UID: ui.GetUID(), Groups: ui.GetGroups(), Extra: ui.GetExtra()}
	}
	d, reason, err := a.s.authorizer.Authorize(ctx, Attributes{User: u, Verb: at.GetVerb(), APIGroup: at.GetAPIGroup(),
		APIVersion: at.GetAPIVersion(), Resource: at.GetResource(), Subres: at.GetSubresource(), Namespace: at.GetNamespace(),
		Name: at.GetName(), ResourceRequest: at.IsResourceRequest(), Path: at.GetPath()})
	switch d {
	case DecisionAllow:
		return authorizer.DecisionAllow, reason, err
	case DecisionDeny:
		return authorizer.DecisionDeny, reason, err
	}
	return authorizer.DecisionNoOpinion, reason, err
}
