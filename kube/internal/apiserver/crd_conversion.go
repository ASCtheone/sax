package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/uuid"
	sigsjson "sigs.k8s.io/json"
)

// conversionTimeout is Kubernetes' for conversion webhooks, which have
// no setting of their own.
const conversionTimeout = 30 * time.Second

// wireConversion gives a CRD's kinds its conversion webhook, if it
// converts through one.
func (s *Server) wireConversion(crd *apiextensionsv1.CustomResourceDefinition, rs []*resource) {
	c := crd.Spec.Conversion
	if c == nil || c.Strategy != apiextensionsv1.WebhookConverter || c.Webhook == nil || c.Webhook.ClientConfig == nil {
		return
	}
	cc := c.Webhook.ClientConfig
	conv := &crdConverter{s: s, crd: crd.Name, versions: c.Webhook.ConversionReviewVersions,
		cc: admissionregistrationv1.WebhookClientConfig{URL: cc.URL, CABundle: cc.CABundle}}
	if svc := cc.Service; svc != nil {
		conv.cc.Service = &admissionregistrationv1.ServiceReference{Namespace: svc.Namespace, Name: svc.Name, Path: svc.Path, Port: svc.Port}
	}
	for _, r := range rs {
		r.custom.convert = conv.convert
	}
}

// toVersion makes u, of the CRD's group, an object of version v: through
// the webhook, or (conversion None) by its apiVersion alone.
func (c *customKind) toVersion(u *unstructured.Unstructured, group, v string) (*unstructured.Unstructured, error) {
	want := schema.GroupVersion{Group: group, Version: v}.String()
	if u.GetAPIVersion() == want {
		return u, nil
	}
	if !c.webhook || c.convert == nil {
		u.SetAPIVersion(want)
		return u, nil
	}
	return c.convert(u, want)
}

// crdConverter calls a CRD's conversion webhook.
type crdConverter struct {
	s        *Server
	crd      string
	versions []string
	cc       admissionregistrationv1.WebhookClientConfig
}

// convert sends u to the webhook in a ConversionReview v1 and returns
// what it made of it, as Kubernetes checks it: of the desired version
// and the same kind, its metadata unchanged but labels and annotations.
func (c *crdConverter) convert(u *unstructured.Unstructured, apiVersion string) (*unstructured.Unstructured, error) {
	out, err := c.call(u, apiVersion)
	if err != nil {
		return nil, apierrors.NewInternalError(fmt.Errorf("conversion webhook for %s failed: %w", u.GroupVersionKind(), err))
	}
	return out, nil
}

func (c *crdConverter) call(u *unstructured.Unstructured, apiVersion string) (*unstructured.Unstructured, error) {
	if !slices.Contains(c.versions, "v1") {
		return nil, fmt.Errorf("the webhook does not accept apiextensions.k8s.io/v1 ConversionReview (only %v)", c.versions)
	}
	target, err := c.s.webhookTarget(c.cc)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(u)
	if err != nil {
		return nil, err
	}
	review := &apiextensionsv1.ConversionReview{
		TypeMeta: metav1.TypeMeta{APIVersion: apiextensionsv1.SchemeGroupVersion.String(), Kind: "ConversionReview"},
		Request: &apiextensionsv1.ConversionRequest{UID: uuid.NewUUID(), DesiredAPIVersion: apiVersion,
			Objects: []runtime.RawExtension{{Raw: raw}}},
	}
	var got apiextensionsv1.ConversionReview
	if err := postWebhook(context.Background(), target, conversionTimeout, review, &got); err != nil {
		return nil, err
	}
	r := got.Response
	switch {
	case r == nil:
		return nil, fmt.Errorf("no response")
	case r.UID != review.Request.UID:
		return nil, fmt.Errorf("expected response.uid=%q, got %q", review.Request.UID, r.UID)
	case r.Result.Status != metav1.StatusSuccess:
		return nil, fmt.Errorf("%s", r.Result.Message)
	case len(r.ConvertedObjects) != 1:
		return nil, fmt.Errorf("expected 1 converted object, got %d", len(r.ConvertedObjects))
	}
	var m map[string]any
	if err := sigsjson.UnmarshalCaseSensitivePreserveInts(r.ConvertedObjects[0].Raw, &m); err != nil {
		return nil, fmt.Errorf("decode the converted object: %w", err)
	}
	out := &unstructured.Unstructured{Object: m}
	if out.GetAPIVersion() != apiVersion || out.GetKind() != u.GetKind() {
		return nil, fmt.Errorf("converted object is %s, Kind=%s, want %s, Kind=%s", out.GetAPIVersion(), out.GetKind(), apiVersion, u.GetKind())
	}
	return restoreMeta(u, out), nil
}

// restoreMeta keeps in's metadata in out, but for the labels and
// annotations the webhook may change.
func restoreMeta(in, out *unstructured.Unstructured) *unstructured.Unstructured {
	labels, annotations := out.GetLabels(), out.GetAnnotations()
	meta, _, _ := unstructured.NestedFieldCopy(in.Object, "metadata")
	if meta == nil {
		delete(out.Object, "metadata")
	} else {
		out.Object["metadata"] = meta
	}
	out.SetLabels(labels)
	out.SetAnnotations(annotations)
	return out
}
