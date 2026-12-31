package agent

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// tokenRequester issues service account tokens: the API server's
// TokenRequest (apiObjects is one).
type tokenRequester interface {
	ServiceAccountToken(ctx context.Context, ns, sa string, req *authenticationv1.TokenRequest) (*authenticationv1.TokenRequest, error)
}

// ServiceAccountToken asks the API server for a token of account sa.
func (o apiObjects) ServiceAccountToken(ctx context.Context, ns, sa string, req *authenticationv1.TokenRequest) (*authenticationv1.TokenRequest, error) {
	return o.client.CoreV1().ServiceAccounts(ns).CreateToken(ctx, sa, req, metav1.CreateOptions{})
}

// Token refresh, as the kubelet's: once 80% of its life is gone, or it
// is a day old.
const (
	tokenRefreshShare = 0.8
	tokenMaxAge       = 24 * time.Hour
)

type cachedToken struct {
	token           string
	issued, expires time.Time
}

// podTokens are a pod's tokens, by what they were asked for.
type podTokens struct {
	now func() time.Time
	mu  sync.Mutex
	by  map[string]cachedToken
}

func newPodTokens(now func() time.Time) *podTokens {
	return &podTokens{now: now, by: map[string]cachedToken{}}
}

func (t *podTokens) fresh(key string) (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	c, ok := t.by[key]
	if !ok {
		return "", false
	}
	life := c.expires.Sub(c.issued)
	now := t.now()
	if now.Sub(c.issued) > time.Duration(float64(life)*tokenRefreshShare) || now.Sub(c.issued) > tokenMaxAge {
		return "", false
	}
	return c.token, true
}

func (t *podTokens) keep(key string, c cachedToken) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.by[key] = c
}

// projectedFiles is projected volume vol's files: its tokens, ConfigMaps,
// Secrets, downward API fields, cluster trust bundles and pod
// certificates, together.
func (v *volumes) projectedFiles(ctx context.Context, p *corev1.Pod, vol string, src *corev1.ProjectedVolumeSource) (map[string]file, error) {
	out := map[string]file{}
	for i, s := range src.Sources {
		files, err := v.projection(ctx, p, vol, i, s, src.DefaultMode)
		if err != nil {
			return nil, err
		}
		for k, f := range files {
			out[k] = f
		}
	}
	return out, nil
}

func (v *volumes) projection(ctx context.Context, p *corev1.Pod, vol string, idx int, s corev1.VolumeProjection, mode *int32) (map[string]file, error) {
	switch {
	case s.ConfigMap != nil:
		return v.configMapFiles(ctx, p.Namespace, &corev1.ConfigMapVolumeSource{LocalObjectReference: s.ConfigMap.LocalObjectReference,
			Items: s.ConfigMap.Items, DefaultMode: mode, Optional: s.ConfigMap.Optional})
	case s.Secret != nil:
		return v.secretFiles(ctx, p.Namespace, &corev1.SecretVolumeSource{SecretName: s.Secret.Name,
			Items: s.Secret.Items, DefaultMode: mode, Optional: s.Secret.Optional})
	case s.DownwardAPI != nil:
		return downwardFiles(p, s.DownwardAPI.Items, mode, v.allocatable())
	case s.ServiceAccountToken != nil:
		tok, err := v.token(ctx, p, s.ServiceAccountToken)
		if err != nil {
			return nil, err
		}
		return volumeFiles(map[string][]byte{"token": []byte(tok)}, []corev1.KeyToPath{{Key: "token", Path: s.ServiceAccountToken.Path}}, mode, false)
	case s.ClusterTrustBundle != nil:
		return v.trustBundleFiles(s.ClusterTrustBundle, mode)
	case s.PodCertificate != nil:
		return v.podCertificateFiles(ctx, p, vol, idx, s.PodCertificate, mode)
	}
	return nil, nil
}

// trustBundleFiles is a clusterTrustBundle source's file.
func (v *volumes) trustBundleFiles(src *corev1.ClusterTrustBundleProjection, mode *int32) (map[string]file, error) {
	ts, ok := v.objs.(trustBundleSource)
	if !ok {
		return nil, errors.New("ClusterTrustBundles: no source")
	}
	l, err := ts.TrustBundles()
	if err != nil {
		return nil, err
	}
	data, err := trustAnchors(l, src)
	if err != nil {
		return nil, err
	}
	return volumeFiles(map[string][]byte{"bundle": data}, []corev1.KeyToPath{{Key: "bundle", Path: src.Path}}, mode, false)
}

// token is a token of p's account, bound to p, as src asks: the one
// kept, unless it is due for renewal.
func (v *volumes) token(ctx context.Context, p *corev1.Pod, src *corev1.ServiceAccountTokenProjection) (string, error) {
	issuer, ok := v.objs.(tokenRequester)
	if !ok {
		return "", errors.New("service account tokens: no issuer")
	}
	exp := int64(3600)
	if src.ExpirationSeconds != nil {
		exp = *src.ExpirationSeconds
	}
	key := fmt.Sprintf("%s|%s|%d", p.Spec.ServiceAccountName, src.Audience, exp)
	if v.tokens == nil {
		v.tokens = newPodTokens(time.Now)
	}
	if tok, ok := v.tokens.fresh(key); ok {
		return tok, nil
	}
	req := &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{ExpirationSeconds: &exp,
		BoundObjectRef: &authenticationv1.BoundObjectReference{Kind: "Pod", APIVersion: "v1", Name: p.Name, UID: p.UID}}}
	if src.Audience != "" {
		req.Spec.Audiences = []string{src.Audience}
	}
	got, err := issuer.ServiceAccountToken(ctx, p.Namespace, p.Spec.ServiceAccountName, req)
	if err != nil {
		return "", fmt.Errorf("service account %s's token: %w", p.Spec.ServiceAccountName, err)
	}
	v.tokens.keep(key, cachedToken{token: got.Status.Token, issued: v.tokens.now(), expires: got.Status.ExpirationTimestamp.Time})
	return got.Status.Token, nil
}

// downwardFiles is a downward API volume's files: fields of the pod and
// its containers' resources (alloc: the node's allocatable ones).
func downwardFiles(p *corev1.Pod, items []corev1.DownwardAPIVolumeFile, defaultMode *int32, alloc corev1.ResourceList) (map[string]file, error) {
	mode := int64(0o644)
	if defaultMode != nil {
		mode = int64(*defaultMode)
	}
	out := map[string]file{}
	for _, it := range items {
		var val string
		var err error
		switch {
		case it.FieldRef != nil:
			val, err = volumeField(p, it.FieldRef.FieldPath)
		case it.ResourceFieldRef != nil:
			val, err = resourceField(p, nil, it.ResourceFieldRef, alloc)
		default:
			err = errors.New("neither a fieldRef nor a resourceFieldRef")
		}
		if err != nil {
			return nil, fmt.Errorf("downward API %s: %w", it.Path, err)
		}
		pth := path.Clean(it.Path)
		if path.IsAbs(pth) || pth == ".." || strings.HasPrefix(pth, "../") {
			return nil, fmt.Errorf("downward API path %q leaves the volume", it.Path)
		}
		m := mode
		if it.Mode != nil {
			m = int64(*it.Mode)
		}
		out[pth] = file{data: []byte(val), mode: m}
	}
	return out, nil
}

// volumeField is a downward API volume's field: a pod field, or all its
// labels or annotations, which only volumes have.
func volumeField(p *corev1.Pod, field string) (string, error) {
	switch field {
	case "metadata.labels":
		return formatMap(p.Labels), nil
	case "metadata.annotations":
		return formatMap(p.Annotations), nil
	}
	return podField(p, field, p.Status.PodIP)
}

// formatMap is kubelet's form of a map in a downward API file: a
// key="value" line each, by key, values quoted as Go strings.
func formatMap(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, fmt.Sprintf("%v=%q", k, m[k]))
	}
	return strings.Join(lines, "\n")
}
