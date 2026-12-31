package apiserver

import (
	"encoding/json"
	"fmt"
	"net/http"

	jsonpatch "gopkg.in/evanphx/json-patch.v4"
	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/uuid"
)

// admissionOptions is a write's options as Kubernetes sends them to
// webhooks.
func admissionOptions(op Operation, o writeOptions) runtime.Object {
	var dry []string
	if o.dryRun {
		dry = []string{metav1.DryRunAll}
	}
	meta := func(kind string) metav1.TypeMeta {
		return metav1.TypeMeta{APIVersion: metav1.SchemeGroupVersion.String(), Kind: kind}
	}
	switch op {
	case OpCreate:
		return &metav1.CreateOptions{TypeMeta: meta("CreateOptions"), DryRun: dry, FieldValidation: string(o.fv)}
	case OpUpdate:
		return &metav1.UpdateOptions{TypeMeta: meta("UpdateOptions"), DryRun: dry, FieldValidation: string(o.fv)}
	case OpDelete:
		d := &metav1.DeleteOptions{TypeMeta: meta("DeleteOptions"), DryRun: dry}
		if o.orphan {
			orphan := metav1.DeletePropagationOrphan
			d.PropagationPolicy = &orphan
		}
		return d
	}
	return nil
}

// admissionReview is the AdmissionReview v1 a webhook gets for req.
func admissionReview(inv *webhookInvocation, req AdmissionRequest) (*admissionv1.AdmissionReview, error) {
	kind := inv.res.gvk
	if req.Operation == OpConnect { // the object is the connect's options
		kind = req.Kind
	}
	obj, err := rawObject(inv.obj, kind)
	if err != nil {
		return nil, err
	}
	old, err := rawObject(inv.old, kind)
	if err != nil {
		return nil, err
	}
	var opts runtime.RawExtension
	if req.Options != nil {
		if opts.Raw, err = json.Marshal(req.Options); err != nil {
			return nil, err
		}
	}
	ns := req.Namespace
	if req.Resource == namespacesResource {
		ns = req.Name
	}
	extra := map[string]authenticationv1.ExtraValue{}
	for k, v := range req.User.Extra {
		extra[k] = v
	}
	dry := req.DryRun
	rk, rr := metav1.GroupVersionKind(req.Kind), metav1.GroupVersionResource(req.Resource)
	return &admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{APIVersion: admissionv1.SchemeGroupVersion.String(), Kind: "AdmissionReview"},
		Request: &admissionv1.AdmissionRequest{
			UID:  uuid.NewUUID(),
			Kind: metav1.GroupVersionKind(kind), Resource: metav1.GroupVersionResource(inv.res.gvk.GroupVersion().WithResource(inv.res.plural)),
			SubResource: req.Subresource, RequestKind: &rk, RequestResource: &rr, RequestSubResource: req.Subresource,
			Name: req.Name, Namespace: ns, Operation: admissionv1.Operation(req.Operation),
			UserInfo: authenticationv1.UserInfo{Username: req.User.Name, UID: req.User.UID, Groups: req.User.Groups, Extra: extra},
			Object:   obj, OldObject: old, DryRun: &dry, Options: opts,
		},
	}, nil
}

// rawObject is obj's JSON, with its apiVersion and kind: a RawExtension
// marshals only its Raw.
func rawObject(obj runtime.Object, kind schema.GroupVersionKind) (runtime.RawExtension, error) {
	if obj == nil {
		return runtime.RawExtension{}, nil
	}
	o := obj.DeepCopyObject()
	o.GetObjectKind().SetGroupVersionKind(kind)
	b, err := json.Marshal(o)
	return runtime.RawExtension{Raw: b}, err
}

// checkReview is the webhook's answer, once it is known to answer the
// review sent: an AdmissionReview v1 with its uid.
func checkReview(sent, got *admissionv1.AdmissionReview, mutating bool) (*admissionv1.AdmissionResponse, error) {
	if got.APIVersion != admissionv1.SchemeGroupVersion.String() || got.Kind != "AdmissionReview" {
		return nil, fmt.Errorf("expected webhook response of admission.k8s.io/v1, Kind=AdmissionReview, got %s, Kind=%s", got.APIVersion, got.Kind)
	}
	r := got.Response
	if r == nil {
		return nil, fmt.Errorf("webhook response was absent")
	}
	if r.UID != sent.Request.UID {
		return nil, fmt.Errorf("expected response.uid=%q, got %q", sent.Request.UID, r.UID)
	}
	if !mutating && len(r.Patch) > 0 {
		return nil, fmt.Errorf("validating webhook may not return response.patch")
	}
	if len(r.Patch) > 0 && (r.PatchType == nil || *r.PatchType != admissionv1.PatchTypeJSONPatch) {
		return nil, fmt.Errorf("response.patchType must be JSONPatch with a patch")
	}
	return r, nil
}

// webhookDenied is a webhook's refusal as Kubernetes reports it: its
// status, at least a 400, its message prefixed with who denied it.
func webhookDenied(name string, result *metav1.Status) error {
	st := metav1.Status{Status: metav1.StatusFailure}
	if result != nil {
		st = *result.DeepCopy()
	}
	if st.Code < http.StatusBadRequest {
		st.Code = http.StatusBadRequest
	}
	if st.Status == "" || st.Status == metav1.StatusSuccess {
		st.Status = metav1.StatusFailure
	}
	denied := fmt.Sprintf("admission webhook %q denied the request", name)
	switch {
	case st.Message != "":
		st.Message = denied + ": " + st.Message
	case st.Reason != "":
		st.Message = denied + ": " + string(st.Reason)
	default:
		st.Message = denied + " without explanation"
	}
	return &apierrors.StatusError{ErrStatus: st}
}

// applyWebhookPatch applies a JSON patch to the invocation's object and
// returns it in the request's version.
func applyWebhookPatch(inv *webhookInvocation, patch []byte) (runtime.Object, error) {
	p, err := jsonpatch.DecodePatch(patch)
	if err != nil {
		return nil, fmt.Errorf("decode the patch: %w", err)
	}
	o := inv.obj.DeepCopyObject()
	o.GetObjectKind().SetGroupVersionKind(inv.res.gvk)
	doc, err := json.Marshal(o)
	if err != nil {
		return nil, err
	}
	if doc, err = p.Apply(doc); err != nil {
		return nil, fmt.Errorf("apply the patch: %w", err)
	}
	out, err := inv.res.fromJSON(doc)
	if err != nil {
		return nil, fmt.Errorf("the patched object: %w", err)
	}
	if c := inv.res.custom; c != nil {
		// a custom resource's unknown fields go, as for a request
		if _, err := c.prune(out.(*unstructured.Unstructured).Object); err != nil {
			return nil, err
		}
	}
	out.GetObjectKind().SetGroupVersionKind(inv.res.gvk)
	return convertForWebhook(out, inv.res, inv.from)
}
