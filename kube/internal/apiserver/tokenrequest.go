package apiserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/asc/sax/kube/internal/pki"
	"github.com/asc/sax/kube/internal/satoken"
)

// Token lifetimes, as Kubernetes': the default, and the shortest and
// longest asked for.
const (
	defaultTokenSeconds = 3600
	minTokenSeconds     = 600
	maxTokenSeconds     = 365 * 24 * 3600
)

// tokenRequestKind is serviceaccounts/token's discovery entry.
var tokenRequestKind = metav1.APIResource{Group: authenticationv1.GroupName, Version: "v1", Kind: "TokenRequest", Verbs: metav1.Verbs{"create"}}

// serveTokenRequest is POST serviceaccounts/NAME/token: a token for the
// account, bound to a pod or secret if asked.
func serveTokenRequest(s *Server, w http.ResponseWriter, r *http.Request, t target) {
	gr := schema.GroupResource{Resource: "serviceaccounts/token"}
	if r.Method != http.MethodPost {
		writeStatus(w, apierrors.NewMethodNotSupported(gr, strings.ToLower(r.Method)))
		return
	}
	if s.saTokens == nil {
		writeStatus(w, apierrors.NewServiceUnavailable("service account tokens are not enabled"))
		return
	}
	body, err := bodyJSON(r)
	var req authenticationv1.TokenRequest
	if err == nil && json.Unmarshal(body, &req) != nil {
		err = apierrors.NewBadRequest("the body is not a TokenRequest")
	}
	if err == nil {
		err = s.issueToken(r, t, &req)
	}
	if err != nil {
		writeStatus(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, &req)
}

// issueToken fills req's status with a token for t's account.
func (s *Server) issueToken(r *http.Request, t target, req *authenticationv1.TokenRequest) error {
	if err := defaultTokenSpec(&req.Spec); err != nil {
		return err
	}
	if len(req.Spec.Audiences) == 0 {
		req.Spec.Audiences = slices.Clone(s.saTokens.Audiences)
	}
	obj, err := s.getStored(t.res, t.ns, t.name)
	if err != nil {
		return err
	}
	sa := obj.(*corev1.ServiceAccount)
	now := s.now()
	c := satoken.Claims{Issuer: s.saTokens.Issuer, Subject: serviceAccountPrefix + sa.Namespace + ":" + sa.Name,
		Audience: req.Spec.Audiences, IssuedAt: now.Unix(), NotBefore: now.Unix(),
		Expiry: now.Add(time.Duration(*req.Spec.ExpirationSeconds) * time.Second).Unix(), ID: string(uuid.NewUUID()),
		Kubernetes: satoken.Kubernetes{Namespace: sa.Namespace, ServiceAccount: satoken.Ref{Name: sa.Name, UID: string(sa.UID)}}}
	pod, err := s.bindToken(&c, req.Spec.BoundObjectRef)
	if err != nil {
		return err
	}
	u, _ := UserFrom(r.Context())
	if err := nodeMayAsk(u, sa, pod); err != nil {
		return err
	}
	tok, err := satoken.Sign(s.saTokens.Key, c)
	if err != nil {
		return apierrors.NewInternalError(err)
	}
	req.TypeMeta = metav1.TypeMeta{APIVersion: authenticationv1.SchemeGroupVersion.String(), Kind: "TokenRequest"}
	req.Name, req.Namespace, req.CreationTimestamp = sa.Name, sa.Namespace, metav1.NewTime(now.Truncate(time.Second))
	req.Status = authenticationv1.TokenRequestStatus{Token: tok, ExpirationTimestamp: metav1.NewTime(time.Unix(c.Expiry, 0))}
	return nil
}

func defaultTokenSpec(spec *authenticationv1.TokenRequestSpec) error {
	if spec.ExpirationSeconds == nil {
		n := int64(defaultTokenSeconds)
		spec.ExpirationSeconds = &n
	}
	p := field.NewPath("spec", "expirationSeconds")
	switch n := *spec.ExpirationSeconds; {
	case n < minTokenSeconds:
		return apierrors.NewInvalid(schema.GroupKind{Group: authenticationv1.GroupName, Kind: "TokenRequest"}, "",
			field.ErrorList{field.Invalid(p, n, "may not specify a duration less than 10 minutes")})
	case n > maxTokenSeconds:
		*spec.ExpirationSeconds = maxTokenSeconds
	}
	return nil
}

// bindToken binds c to the object ref names (a pod or a secret in the
// account's namespace), checked to exist; it is the pod, if one.
func (s *Server) bindToken(c *satoken.Claims, ref *authenticationv1.BoundObjectReference) (*corev1.Pod, error) {
	if ref == nil {
		return nil, nil
	}
	plural := map[string]string{"Pod": "pods", "Secret": "secrets"}[ref.Kind]
	if plural == "" || (ref.APIVersion != "" && ref.APIVersion != "v1") {
		return nil, apierrors.NewBadRequest(fmt.Sprintf("a token can be bound to a v1 Pod or Secret, not a %s %s", ref.APIVersion, ref.Kind))
	}
	obj, err := s.getStored(s.byGV[corev1.SchemeGroupVersion][plural], c.Kubernetes.Namespace, ref.Name)
	if err != nil {
		return nil, err
	}
	m, _ := meta.Accessor(obj)
	if ref.UID != "" && ref.UID != m.GetUID() {
		return nil, apierrors.NewConflict(schema.GroupResource{Resource: plural}, ref.Name, errors.New("the uid in the bound object reference is not the object's"))
	}
	bound := &satoken.Ref{Name: ref.Name, UID: string(m.GetUID())}
	pod, _ := obj.(*corev1.Pod)
	if pod == nil {
		c.Kubernetes.Secret = bound
		return nil, nil
	}
	c.Kubernetes.Pod = bound
	if pod.Spec.NodeName != "" {
		c.Kubernetes.Node = &satoken.Ref{Name: pod.Spec.NodeName}
		if n, err := s.getStored(s.byGV[corev1.SchemeGroupVersion]["nodes"], "", pod.Spec.NodeName); err == nil {
			c.Kubernetes.Node.UID = string(n.(*corev1.Node).UID)
		}
	}
	return pod, nil
}

// nodeMayAsk lets a node ask only for its own pods' tokens, bound to
// them, as Kubernetes' Node authorizer does: the node role grants every
// node serviceaccounts/token in every namespace.
func nodeMayAsk(u User, sa *corev1.ServiceAccount, pod *corev1.Pod) error {
	node, isNode := strings.CutPrefix(u.Name, pki.NodeUserPrefix)
	if !isNode || !slices.Contains(u.Groups, pki.NodesGroup) || slices.Contains(u.Groups, GroupMasters) {
		return nil
	}
	gr := schema.GroupResource{Resource: "serviceaccounts/token"}
	switch {
	case pod == nil:
		return apierrors.NewForbidden(gr, sa.Name, errors.New("a node may ask only for tokens bound to its pods"))
	case pod.Spec.NodeName != node:
		return apierrors.NewForbidden(gr, sa.Name, fmt.Errorf("pod %s is not on node %s", pod.Name, node))
	case pod.Spec.ServiceAccountName != sa.Name:
		return apierrors.NewForbidden(gr, sa.Name, fmt.Errorf("pod %s runs as service account %q", pod.Name, pod.Spec.ServiceAccountName))
	}
	return nil
}
