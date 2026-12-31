package apiserver

import (
	"net/http"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	kptr "k8s.io/utils/ptr"
)

func projectedPod(name string, sources ...any) map[string]any {
	p := pod(name)
	p["spec"].(map[string]any)["volumes"] = []any{map[string]any{"name": "v", "projected": map[string]any{"sources": sources}}}
	return p
}

// TestPodCertificateExpiry is the API side of "should reject pod
// creation when MaxExpirationSeconds" is out of range.
func TestPodCertificateExpiry(t *testing.T) {
	_, h := testServer(t)
	src := func(secs int) map[string]any {
		return map[string]any{"podCertificate": map[string]any{"signerName": "e2e.example.com/x", "keyType": "ECDSAP256",
			"credentialBundlePath": "b.pem", "maxExpirationSeconds": secs}}
	}
	for secs, msg := range map[int]string{91*86400 + 1: "if provided, maxExpirationSeconds must be <= 7862400", 3599: "if provided, maxExpirationSeconds must be >= 3600"} {
		rec := do(t, h, http.MethodPost, podsPath, projectedPod("p", src(secs)))
		if m := expect(t, rec, 422, metav1.StatusReasonInvalid); !strings.Contains(m["message"].(string), msg) {
			t.Errorf("%d: %d %s", secs, rec.Code, rec.Body)
		}
	}
	expect(t, do(t, h, http.MethodPost, podsPath, projectedPod("ok", src(3600),
		map[string]any{"clusterTrustBundle": map[string]any{"signerName": "e2e.example.com/x", "labelSelector": map[string]any{}, "path": "t.pem"}})), 201, "")
	expect(t, do(t, h, http.MethodPost, podsPath, projectedPod("bad",
		map[string]any{"clusterTrustBundle": map[string]any{"path": "t.pem"}})), 422, metav1.StatusReasonInvalid)
}

func TestTrustProjectionValidation(t *testing.T) {
	ctb := func(f func(*corev1.ClusterTrustBundleProjection)) corev1.VolumeProjection {
		c := &corev1.ClusterTrustBundleProjection{Name: kptr.To("b"), Path: "t.pem"}
		f(c)
		return corev1.VolumeProjection{ClusterTrustBundle: c}
	}
	pc := func(f func(*corev1.PodCertificateProjection)) corev1.VolumeProjection {
		c := &corev1.PodCertificateProjection{SignerName: "e.example.com/s", KeyType: "ED25519", CredentialBundlePath: "c.pem"}
		f(c)
		return corev1.VolumeProjection{PodCertificate: c}
	}
	for name, tc := range map[string]struct {
		src  corev1.VolumeProjection
		want string // "": valid
	}{
		"by name":         {ctb(func(*corev1.ClusterTrustBundleProjection) {}), ""},
		"by signer":       {ctb(func(c *corev1.ClusterTrustBundleProjection) { c.Name, c.SignerName = nil, kptr.To("e.example.com/s") }), ""},
		"name and signer": {ctb(func(c *corev1.ClusterTrustBundleProjection) { c.SignerName = kptr.To("e.example.com/s") }), "only one of name and signerName"},
		"empty name":      {ctb(func(c *corev1.ClusterTrustBundleProjection) { c.Name = kptr.To("") }), "must be a valid object name"},
		"name selector": {ctb(func(c *corev1.ClusterTrustBundleProjection) { c.LabelSelector = &metav1.LabelSelector{} }),
			"labelSelector must be unset"},
		"bad signer":     {ctb(func(c *corev1.ClusterTrustBundleProjection) { c.Name, c.SignerName = nil, kptr.To("nope") }), "signerName"},
		"neither":        {ctb(func(c *corev1.ClusterTrustBundleProjection) { c.Name = nil }), "either name or signerName"},
		"no path":        {ctb(func(c *corev1.ClusterTrustBundleProjection) { c.Path = "" }), "path"},
		"absolute":       {ctb(func(c *corev1.ClusterTrustBundleProjection) { c.Path = "/etc/x" }), "relative path"},
		"dotdot":         {ctb(func(c *corev1.ClusterTrustBundleProjection) { c.Path = "a/../../x" }), "'..'"},
		"leading dotdot": {ctb(func(c *corev1.ClusterTrustBundleProjection) { c.Path = "..x" }), "start with '..'"},
		"pod cert":       {pc(func(*corev1.PodCertificateProjection) {}), ""},
		"key type":       {pc(func(c *corev1.PodCertificateProjection) { c.KeyType = "DSA" }), "keyType"},
		"no paths":       {pc(func(c *corev1.PodCertificateProjection) { c.CredentialBundlePath = "" }), "at least one of credentialBundlePath"},
		"key path":       {pc(func(c *corev1.PodCertificateProjection) { c.KeyPath = "/k" }), "relative path"},
		"kubernetes signer": {pc(func(c *corev1.PodCertificateProjection) {
			c.SignerName, c.MaxExpirationSeconds = "kubernetes.io/x", kptr.To[int32](86401)
		}), "must be <= 86400"},
	} {
		errs := validateTrustProjections([]corev1.Volume{{Name: "v", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
			Sources: []corev1.VolumeProjection{tc.src}}}}}, field.NewPath("spec", "volumes"))
		switch {
		case tc.want == "" && len(errs) > 0:
			t.Errorf("%s: %v", name, errs)
		case tc.want != "" && !strings.Contains(errs.ToAggregate().Error(), tc.want):
			t.Errorf("%s: %v, want %q", name, errs, tc.want)
		}
	}
}
