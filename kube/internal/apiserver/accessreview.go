package apiserver

import (
	"context"
	"net/http"
	"slices"
	"strings"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func init() {
	authz := authorizationv1.SchemeGroupVersion
	register(func() *resource {
		return review(authz.WithKind("SelfSubjectAccessReview"), false,
			func() runtime.Object { return &authorizationv1.SelfSubjectAccessReview{} }, selfAccessReview)
	})
	register(func() *resource {
		return review(authz.WithKind("SubjectAccessReview"), false,
			func() runtime.Object { return &authorizationv1.SubjectAccessReview{} }, accessReview)
	})
	register(func() *resource {
		return review(authz.WithKind("LocalSubjectAccessReview"), true,
			func() runtime.Object { return &authorizationv1.LocalSubjectAccessReview{} }, localAccessReview)
	})
	register(func() *resource {
		return review(authz.WithKind("SelfSubjectRulesReview"), false,
			func() runtime.Object { return &authorizationv1.SelfSubjectRulesReview{} }, rulesReview)
	})
	register(func() *resource {
		return review(authenticationv1.SchemeGroupVersion.WithKind("SelfSubjectReview"), false,
			func() runtime.Object { return &authenticationv1.SelfSubjectReview{} }, whoAmI)
	})
}

// reviewFunc fills in a review's status, for the request's user.
type reviewFunc func(ctx context.Context, s *Server, t target, obj runtime.Object) error

// review is a kind that is only ever created, never stored: the server
// answers it with its status (kubectl auth can-i, auth whoami).
func review(gvk schema.GroupVersionKind, namespaced bool, newObj func() runtime.Object, answer reviewFunc) *resource {
	plural := strings.ToLower(gvk.Kind) + "s"
	return &resource{
		gvk: gvk, plural: plural, singular: strings.ToLower(gvk.Kind), namespaced: namespaced,
		newObj: newObj, validName: apivalidation.NameIsDNSSubdomain,
		prepare:  func(runtime.Object, runtime.Object) {},
		validate: func(runtime.Object, runtime.Object) field.ErrorList { return nil },
		cells:    func(runtime.Object) []any { return nil },
		verbs:    metav1.Verbs{"create"},
		handlers: map[string]handler{"": func(s *Server, w http.ResponseWriter, r *http.Request, t target) {
			s.answerReview(w, r, t, answer)
		}},
	}
}

func (s *Server) answerReview(w http.ResponseWriter, r *http.Request, t target, answer reviewFunc) {
	if r.Method != http.MethodPost || t.name != "" {
		writeStatus(w, apierrors.NewMethodNotSupported(t.res.groupResource(), strings.ToLower(r.Method)))
		return
	}
	body, err := bodyJSON(r)
	if err != nil {
		writeStatus(w, err)
		return
	}
	if len(body) == 0 {
		body = []byte("{}") // a review may ask nothing (whoami)
	}
	obj, warns, err := t.res.decodeObject(body, validateWarn)
	if err == nil {
		err = answer(r.Context(), s, t, obj)
	}
	if err != nil {
		writeStatus(w, err)
		return
	}
	warn(w, warns)
	writeJSON(w, http.StatusCreated, obj)
}

func selfAccessReview(ctx context.Context, s *Server, t target, obj runtime.Object) error {
	r := obj.(*authorizationv1.SelfSubjectAccessReview)
	spec := authorizationv1.SubjectAccessReviewSpec{ResourceAttributes: r.Spec.ResourceAttributes, NonResourceAttributes: r.Spec.NonResourceAttributes}
	if err := validReviewSpec(t, spec, false); err != nil {
		return err
	}
	u, _ := UserFrom(ctx)
	r.Status = s.decide(ctx, u, spec)
	return nil
}

func accessReview(ctx context.Context, s *Server, t target, obj runtime.Object) error {
	r := obj.(*authorizationv1.SubjectAccessReview)
	if err := validReviewSpec(t, r.Spec, true); err != nil {
		return err
	}
	r.Status = s.decide(ctx, specUser(r.Spec), r.Spec)
	return nil
}

func localAccessReview(ctx context.Context, s *Server, t target, obj runtime.Object) error {
	r := obj.(*authorizationv1.LocalSubjectAccessReview)
	if err := validReviewSpec(t, r.Spec, true); err != nil {
		return err
	}
	if ra := r.Spec.ResourceAttributes; ra == nil || ra.Namespace != t.ns {
		return apierrors.NewInvalid(t.res.gvk.GroupKind(), "", field.ErrorList{
			field.Invalid(field.NewPath("spec", "resourceAttributes", "namespace"), ra, "must be the request's namespace")})
	}
	r.Namespace = t.ns
	r.Status = s.decide(ctx, specUser(r.Spec), r.Spec)
	return nil
}

func specUser(spec authorizationv1.SubjectAccessReviewSpec) User {
	u := User{Name: spec.User, UID: spec.UID, Groups: spec.Groups}
	if len(spec.Extra) > 0 {
		u.Extra = map[string][]string{}
		for k, v := range spec.Extra {
			u.Extra[k] = v
		}
	}
	return u
}

// validReviewSpec is Kubernetes' check: one of resource and
// non-resource attributes, and (when it names one) a user or groups.
func validReviewSpec(t target, spec authorizationv1.SubjectAccessReviewSpec, needUser bool) error {
	var errs field.ErrorList
	p := field.NewPath("spec")
	if (spec.ResourceAttributes == nil) == (spec.NonResourceAttributes == nil) {
		errs = append(errs, field.Invalid(p.Child("resourceAttributes"), spec.ResourceAttributes,
			"exactly one of nonResourceAttributes or resourceAttributes must be specified"))
	}
	if needUser && spec.User == "" && len(spec.Groups) == 0 {
		errs = append(errs, field.Invalid(p.Child("user"), spec.User, "at least one of user or group must be specified"))
	}
	if len(errs) > 0 {
		return apierrors.NewInvalid(t.res.gvk.GroupKind(), "", errs)
	}
	return nil
}

// decide asks the authorizer what spec asks, for u.
func (s *Server) decide(ctx context.Context, u User, spec authorizationv1.SubjectAccessReviewSpec) authorizationv1.SubjectAccessReviewStatus {
	if s.authorizer == nil {
		return authorizationv1.SubjectAccessReviewStatus{Allowed: true, Reason: "no authorizer: everyone may do anything"}
	}
	a := Attributes{User: u}
	if ra := spec.ResourceAttributes; ra != nil {
		a.ResourceRequest, a.Verb, a.APIGroup, a.APIVersion = true, ra.Verb, ra.Group, ra.Version
		a.Resource, a.Subres, a.Namespace, a.Name = ra.Resource, ra.Subresource, ra.Namespace, ra.Name
	} else {
		a.Verb, a.Path = spec.NonResourceAttributes.Verb, spec.NonResourceAttributes.Path
	}
	d, reason, err := s.authorizer.Authorize(ctx, a)
	st := authorizationv1.SubjectAccessReviewStatus{Allowed: d == DecisionAllow, Denied: d == DecisionDeny, Reason: reason}
	if err != nil {
		st.EvaluationError = err.Error()
	}
	return st
}

func rulesReview(ctx context.Context, s *Server, t target, obj runtime.Object) error {
	r := obj.(*authorizationv1.SelfSubjectRulesReview)
	if r.Spec.Namespace == "" {
		return apierrors.NewInvalid(t.res.gvk.GroupKind(), "", field.ErrorList{field.Required(field.NewPath("spec", "namespace"), "")})
	}
	authz, ok := s.authorizer.(*rbacAuthorizer)
	if !ok {
		r.Status = authorizationv1.SubjectRulesReviewStatus{Incomplete: true, EvaluationError: "the authorizer can't list rules",
			ResourceRules: []authorizationv1.ResourceRule{}, NonResourceRules: []authorizationv1.NonResourceRule{}}
		return nil
	}
	u, _ := UserFrom(ctx)
	st := authorizationv1.SubjectRulesReviewStatus{ResourceRules: []authorizationv1.ResourceRule{}, NonResourceRules: []authorizationv1.NonResourceRule{}}
	rules := authz.rulesFor(u, r.Spec.Namespace)
	if slices.Contains(u.Groups, GroupMasters) {
		st.ResourceRules = append(st.ResourceRules, authorizationv1.ResourceRule{Verbs: []string{"*"}, APIGroups: []string{"*"}, Resources: []string{"*"}})
		st.NonResourceRules = append(st.NonResourceRules, authorizationv1.NonResourceRule{Verbs: []string{"*"}, NonResourceURLs: []string{"*"}})
	}
	for _, rule := range rules {
		if len(rule.NonResourceURLs) > 0 {
			st.NonResourceRules = append(st.NonResourceRules, authorizationv1.NonResourceRule{Verbs: rule.Verbs, NonResourceURLs: rule.NonResourceURLs})
			continue
		}
		st.ResourceRules = append(st.ResourceRules, authorizationv1.ResourceRule{Verbs: rule.Verbs, APIGroups: rule.APIGroups,
			Resources: rule.Resources, ResourceNames: rule.ResourceNames})
	}
	r.Status = st
	return nil
}

func whoAmI(ctx context.Context, _ *Server, _ target, obj runtime.Object) error {
	u, _ := UserFrom(ctx)
	info := authenticationv1.UserInfo{Username: u.Name, UID: u.UID, Groups: u.Groups}
	if len(u.Extra) > 0 {
		info.Extra = map[string]authenticationv1.ExtraValue{}
		for k, v := range u.Extra {
			info.Extra[k] = v
		}
	}
	obj.(*authenticationv1.SelfSubjectReview).Status.UserInfo = info
	return nil
}
