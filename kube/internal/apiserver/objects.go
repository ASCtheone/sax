package apiserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"reflect"
	"strconv"
	"strings"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	eventsv1 "k8s.io/api/events/v1"
	networkingv1 "k8s.io/api/networking/v1"
	nodev1 "k8s.io/api/node/v1"
	policyv1 "k8s.io/api/policy/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	storagev1 "k8s.io/api/storage/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	sigsjson "sigs.k8s.io/json"
	sigsyaml "sigs.k8s.io/yaml"

	"github.com/asc/sax/kube/internal/store"
)

// maxBody is the largest request body read (Kubernetes' is 3 MiB).
const maxBody = 3 << 20

// decodeStored is a stored object, at revision rev.
func (r *resource) decodeStored(kv store.KeyValue) (runtime.Object, error) {
	decode := r.fromJSON
	if r.fromStorage != nil { // stored in another version
		decode = r.fromStorage
	}
	obj, err := decode(kv.Value)
	if err != nil {
		return nil, fmt.Errorf("stored %s: %w", kv.Key, err)
	}
	if r.custom != nil {
		if err := r.custom.fromStorage(obj.(*unstructured.Unstructured), r.gvk.Version); err != nil {
			return nil, err
		}
	}
	m, err := meta.Accessor(obj)
	if err != nil {
		return nil, err
	}
	m.SetResourceVersion(strconv.FormatInt(kv.ModRevision, 10))
	obj.GetObjectKind().SetGroupVersionKind(r.gvk)
	return obj, nil
}

// encodeStored is obj as stored: without its resourceVersion, which is the
// store's revision.
func encodeStored(obj runtime.Object) ([]byte, error) {
	obj = obj.DeepCopyObject()
	if conv := storageConverters[reflect.TypeOf(obj)]; conv != nil {
		obj = conv(obj)
	}
	m, err := meta.Accessor(obj)
	if err != nil {
		return nil, err
	}
	m.SetResourceVersion("")
	return json.Marshal(obj)
}

// storageConverters convert an object served in one version to the one
// it is stored in, by its Go type (registered from init).
var storageConverters = map[reflect.Type]func(runtime.Object) runtime.Object{}

// fieldValidation is how unknown and duplicate fields are handled:
// Kubernetes' fieldValidation parameter (default Warn).
type fieldValidation string

const (
	validateIgnore fieldValidation = "Ignore"
	validateWarn   fieldValidation = "Warn"
	validateStrict fieldValidation = "Strict"
)

func parseFieldValidation(s string) (fieldValidation, error) {
	switch fieldValidation(s) {
	case "", validateWarn:
		return validateWarn, nil
	case validateIgnore, validateStrict:
		return fieldValidation(s), nil
	}
	return "", apierrors.NewBadRequest(fmt.Sprintf("fieldValidation must be Ignore, Warn or Strict, not %q", s))
}

// codecs decode protobuf bodies (kubectl's typed clients send them).
var codecs = func() serializer.CodecFactory {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, batchv1.AddToScheme, policyv1.AddToScheme, storagev1.AddToScheme, networkingv1.AddToScheme, autoscalingv1.AddToScheme, autoscalingv2.AddToScheme, coordinationv1.AddToScheme, nodev1.AddToScheme, discoveryv1.AddToScheme, eventsv1.AddToScheme, rbacv1.AddToScheme, admissionregistrationv1.AddToScheme, authorizationv1.AddToScheme, authenticationv1.AddToScheme, apiextensionsv1.AddToScheme} {
		if err := add(scheme); err != nil {
			panic(err)
		}
	}
	for _, add := range surfaceSchemes {
		if err := add(scheme); err != nil {
			panic(err)
		}
	}
	return serializer.NewCodecFactory(scheme)
}()

const (
	mediaJSON     = "application/json"
	mediaYAML     = "application/yaml"
	mediaProtobuf = "application/vnd.kubernetes.protobuf"
)

// bodyJSON is a request body (JSON, YAML or protobuf) as JSON.
func bodyJSON(r *http.Request) ([]byte, error) {
	body, err := readBody(r)
	if err != nil {
		return nil, err
	}
	ct := r.Header.Get("Content-Type")
	mt := mediaJSON
	if ct != "" {
		if mt, _, err = mime.ParseMediaType(ct); err != nil {
			return nil, unsupportedMedia(ct)
		}
	}
	switch mt {
	case mediaJSON:
		return body, nil
	case mediaYAML:
		b, err := sigsyaml.YAMLToJSON(body)
		if err != nil {
			return nil, apierrors.NewBadRequest("decode the YAML body: " + err.Error())
		}
		return b, nil
	case mediaProtobuf:
		info, ok := runtime.SerializerInfoForMediaType(codecs.SupportedMediaTypes(), mediaProtobuf)
		if !ok {
			return nil, unsupportedMedia(ct)
		}
		obj, _, err := info.Serializer.Decode(body, nil, nil)
		if err != nil {
			return nil, apierrors.NewBadRequest("decode the protobuf body: " + err.Error())
		}
		b, err := json.Marshal(obj)
		if err != nil {
			return nil, apierrors.NewInternalError(err)
		}
		return b, nil
	}
	return nil, unsupportedMedia(ct)
}

// decodeObject decodes JSON into a new r object, checking its kind, and
// reports unknown or duplicate fields as fv says: an error, or warnings.
func (r *resource) decodeObject(data []byte, fv fieldValidation) (runtime.Object, []string, error) {
	var tm metav1.TypeMeta
	if err := json.Unmarshal(data, &tm); err != nil {
		return nil, nil, apierrors.NewBadRequest("the body is not a JSON object: " + err.Error())
	}
	if tm.APIVersion != "" && tm.APIVersion != r.gvk.GroupVersion().String() || tm.Kind != "" && tm.Kind != r.gvk.Kind {
		return nil, nil, apierrors.NewBadRequest(fmt.Sprintf("the body is %s %s, not %s", tm.APIVersion, tm.Kind, r.gvk.GroupVersion().WithKind(r.gvk.Kind)))
	}
	if r.custom != nil {
		u, warnings, err := r.custom.decode(data, fv)
		if err != nil {
			return nil, nil, err
		}
		u.SetGroupVersionKind(r.gvk)
		return u, warnings, nil
	}
	obj := r.newObj()
	strict, err := sigsjson.UnmarshalStrict(data, obj)
	if err != nil {
		return nil, nil, apierrors.NewBadRequest("decode the body: " + err.Error())
	}
	var warnings []string
	if len(strict) > 0 && fv != validateIgnore {
		msgs := make([]string, len(strict))
		for i, e := range strict {
			msgs[i] = e.Error()
		}
		if fv == validateStrict {
			return nil, nil, apierrors.NewBadRequest("strict decoding error: " + strings.Join(msgs, ", "))
		}
		warnings = msgs
	}
	obj.GetObjectKind().SetGroupVersionKind(r.gvk)
	return obj, warnings, nil
}

// statusOf is err as a Kubernetes Status, for the response.
func statusOf(err error) *metav1.Status {
	var s apierrors.APIStatus
	if !errors.As(err, &s) {
		s = apierrors.NewInternalError(err)
	}
	st := s.Status()
	st.Kind, st.APIVersion = "Status", "v1"
	if st.Code == 0 {
		st.Code = http.StatusInternalServerError
	}
	return &st
}

// writeStatus answers with err as a Status.
func writeStatus(w http.ResponseWriter, err error) {
	st := statusOf(err)
	writeJSON(w, int(st.Code), st)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		code, b = http.StatusInternalServerError, []byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"encode the response","code":500}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(append(b, '\n'))
}

// warn adds Kubernetes warning headers.
func warn(w http.ResponseWriter, msgs []string) {
	for _, m := range msgs {
		w.Header().Add("Warning", `299 - `+strconv.Quote(m))
	}
}

// mustJSON is v as JSON, for values that always encode.
func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// unsupportedMedia is a 415 for a body of content type ct.
func unsupportedMedia(ct string) error {
	return apierrors.NewGenericServerResponse(http.StatusUnsupportedMediaType, "", schemaGR(), "",
		fmt.Sprintf("the body's content type %q is not supported: send JSON, YAML or protobuf", ct), 0, false)
}
