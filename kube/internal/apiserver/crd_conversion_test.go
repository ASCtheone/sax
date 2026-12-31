package apiserver

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

// fakeConverter is a conversion webhook: it sets each object's
// apiVersion and labels it with the version it made; it fails objects
// named "bad", and changes the name of those named "rename" (which
// Kubernetes undoes).
func fakeConverter(t *testing.T, calls *atomic.Int32) (url string, ca []byte) {
	t.Helper()
	ca, cert := testCert(t)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var review apiextensionsv1.ConversionReview
		if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp := &apiextensionsv1.ConversionResponse{UID: review.Request.UID, Result: metav1.Status{Status: metav1.StatusSuccess}}
		for _, raw := range review.Request.Objects {
			var u unstructured.Unstructured
			_ = json.Unmarshal(raw.Raw, &u.Object)
			if u.GetName() == "bad" {
				resp.Result = metav1.Status{Status: metav1.StatusFailure, Message: "cannot convert bad"}
			}
			if u.GetName() == "rename" {
				u.SetName("renamed")
			}
			u.SetAPIVersion(review.Request.DesiredAPIVersion)
			u.SetLabels(map[string]string{"converted-to": strings.TrimPrefix(review.Request.DesiredAPIVersion, "example.com/")})
			b, _ := json.Marshal(u.Object)
			resp.ConvertedObjects = append(resp.ConvertedObjects, runtime.RawExtension{Raw: b})
		}
		review.Response, review.Request = resp, nil
		_ = json.NewEncoder(w).Encode(review)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.URL + "/convert", ca
}

func TestCRDConversionWebhook(t *testing.T) {
	s, h := testServer(t)
	syncing(t, s)
	var calls atomic.Int32
	url, ca := fakeConverter(t, &calls)
	crd := editCRD(func(spec map[string]any) {
		spec["conversion"] = map[string]any{"strategy": "Webhook", "webhook": map[string]any{"conversionReviewVersions": []any{"v1"},
			"clientConfig": map[string]any{"url": url, "caBundle": ca}}}
	})
	expect(t, do(t, h, http.MethodPost, crdsPath, crd), 201, "")
	eventually(t, func() bool { return do(t, h, http.MethodGet, "/apis/example.com/v1beta1", nil).Code == 200 })

	// written at v1beta1, stored at v1 through the webhook
	b := widget("a", map[string]any{"size": "large"})
	b["apiVersion"] = "example.com/v1beta1"
	got := expect(t, do(t, h, http.MethodPost, "/apis/example.com/v1beta1/namespaces/default/widgets", b), 201, "")
	if got["apiVersion"] != "example.com/v1beta1" || dig(got, "metadata", "labels", "converted-to") != "v1beta1" {
		t.Fatalf("created: %v", got)
	}
	kv, err := s.st.Get("/registry/example.com/widgets/default/a")
	if err != nil || !strings.Contains(string(kv.Value), `"apiVersion":"example.com/v1"`) || !strings.Contains(string(kv.Value), `"converted-to":"v1"`) {
		t.Fatalf("stored: %s %v", kv.Value, err)
	}
	// read back at each version: only v1beta1 goes through the webhook
	before := calls.Load()
	v1 := expect(t, do(t, h, http.MethodGet, "/apis/example.com/v1/namespaces/default/widgets/a", nil), 200, "")
	if calls.Load() != before || dig(v1, "spec", "size") != "large" {
		t.Fatalf("v1 read: %d calls, %v", calls.Load()-before, v1)
	}
	beta := expect(t, do(t, h, http.MethodGet, "/apis/example.com/v1beta1/namespaces/default/widgets/a", nil), 200, "")
	if calls.Load() != before+1 || beta["apiVersion"] != "example.com/v1beta1" || dig(beta, "spec", "size") != "large" {
		t.Fatalf("v1beta1 read: %d calls, %v", calls.Load()-before, beta)
	}
	list := expect(t, do(t, h, http.MethodGet, "/apis/example.com/v1beta1/namespaces/default/widgets", nil), 200, "")
	if items := list["items"].([]any); len(items) != 1 || items[0].(map[string]any)["apiVersion"] != "example.com/v1beta1" {
		t.Fatalf("list: %v", list)
	}

	// the webhook may change labels, not the name
	r := widget("rename", nil)
	r["apiVersion"] = "example.com/v1beta1"
	if got := expect(t, do(t, h, http.MethodPost, "/apis/example.com/v1beta1/namespaces/default/widgets", r), 201, ""); dig(got, "metadata", "name") != "rename" {
		t.Fatalf("renamed: %v", got["metadata"])
	}
	// a failed conversion fails the request
	bad := widget("bad", nil)
	bad["apiVersion"] = "example.com/v1beta1"
	m := expect(t, do(t, h, http.MethodPost, "/apis/example.com/v1beta1/namespaces/default/widgets", bad), 500, metav1.StatusReasonInternalError)
	if msg := fmt.Sprint(m["message"]); !strings.Contains(msg, "conversion webhook for") || !strings.Contains(msg, "cannot convert bad") {
		t.Fatalf("failed conversion: %s", msg)
	}
}

func TestCRDConversionErrors(t *testing.T) {
	s, _ := testServer(t)
	var calls atomic.Int32
	url, ca := fakeConverter(t, &calls)
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "example.com/v1", "kind": "Widget",
		"metadata": map[string]any{"name": "a"}}}
	c := &crdConverter{s: s, crd: "widgets.example.com", versions: []string{"v1beta1"}}
	if _, err := c.convert(u, "example.com/v1beta1"); err == nil || !strings.Contains(err.Error(), "does not accept") {
		t.Fatalf("review versions: %v", err)
	}
	c.versions = []string{"v1"}
	if _, err := c.convert(u, "example.com/v1beta1"); err == nil {
		t.Fatal("no client config")
	}
	c.cc.URL, c.cc.CABundle = &url, []byte("not a certificate")
	if _, err := c.convert(u, "example.com/v1beta1"); err == nil || !strings.Contains(err.Error(), "caBundle") {
		t.Fatalf("caBundle: %v", err)
	}
	c.cc.CABundle = ca
	out, err := c.convert(u, "example.com/v1beta1")
	if err != nil || out.GetAPIVersion() != "example.com/v1beta1" || out.GetLabels()["converted-to"] != "v1beta1" {
		t.Fatalf("converted: %v %v", out, err)
	}
	// a CRD without a usable webhook gets no converter: its other
	// versions answer 501, as before
	crd := &apiextensionsv1.CustomResourceDefinition{Spec: apiextensionsv1.CustomResourceDefinitionSpec{
		Conversion: &apiextensionsv1.CustomResourceConversion{Strategy: apiextensionsv1.WebhookConverter}}}
	ck := &customKind{webhook: true, storage: "v1"}
	s.wireConversion(crd, []*resource{{custom: ck}})
	if ck.convert != nil || ck.convertible("v1beta1") == nil {
		t.Fatal("converter without a webhook")
	}
}
