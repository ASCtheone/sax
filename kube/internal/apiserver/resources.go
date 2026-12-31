package apiserver

import (
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// resource is a kind the server stores: its names, its Go type (for strict
// decoding, strategic merge patches and validation), and its rules.
type resource struct {
	gvk        schema.GroupVersionKind
	plural     string
	singular   string
	namespaced bool
	shortNames []string
	newObj     func() runtime.Object
	// validName checks metadata.name.
	validName apivalidation.ValidateNameFunc
	// prepare sets defaults and server-owned fields on create (old nil)
	// and update.
	prepare func(obj, old runtime.Object)
	// admit checks and completes an object with what else the server has
	// (a pod's RuntimeClass, a service's IPs), after prepare; on create
	// (old nil) and update.
	admit func(s *Server, obj, old runtime.Object) error
	// validate checks the object, on create (old nil) and update.
	validate func(obj, old runtime.Object) field.ErrorList
	// columns and cells are kubectl get's table, after the name.
	columns []metav1.TableColumnDefinition
	cells   func(obj runtime.Object) []any
	// noName: the table's columns don't start with the name (events'
	// have it last, as Kubernetes' do)
	noName bool
	// cellsAt, if set, is cells for a table that shows times since
	// (events'): now is the server's clock
	cellsAt func(obj runtime.Object, now time.Time) []any
	// storagePrefix is where the kind is stored, if not where its group
	// and plural say: one kind served in two groups (events) is stored
	// once
	storagePrefix string
	// status: a status subresource; writes to the object keep its status,
	// and writes to /status change only that.
	status bool
	// statusOnCreate: a create keeps the status it is given (nodes').
	statusOnCreate bool
	// binding: a pods/binding subresource, for the scheduler.
	binding bool
	// hasSpec: metadata.generation counts the spec's changes.
	hasSpec bool
	// scale is the scale subresource, if there is one.
	scale *scaler
	// categories group resources for kubectl get (all).
	categories []string
	// fields are the object's fields a fieldSelector can use, beyond
	// metadata.name and metadata.namespace.
	fields func(obj runtime.Object) fields.Set
	// serve answers every request for a kind that isn't stored (the
	// metrics API's), and verbs are its verbs for discovery.
	serve func(s *Server, w http.ResponseWriter, r *http.Request, t target)
	// fromStorage decodes a kind stored in another version (an
	// autoscaling/v1 HPA is stored as v2; see storageConverters).
	fromStorage func(data []byte) (runtime.Object, error)
	// handlers serve the kind's own subresources, by name (a service
	// account's token); "" serves a kind that is never stored (the
	// access reviews) whole.
	handlers map[string]handler
	// subKinds are those subresources' discovery entries; verbs the
	// kind's, if not every one.
	subKinds map[string]metav1.APIResource
	verbs    metav1.Verbs
	// custom is set for a kind without a Go type (a CRD's): its objects
	// are unstructured
	custom *customKind
	// noAge: the table's columns are only these (a CRD's printer
	// columns), without the Age column that ends the others
	noAge bool
	// subWrites are subresources written like status (GET, PUT, PATCH),
	// by name: each makes the object to store from the current one and
	// the one written (a CSR's /approval takes only its conditions). One
	// named status replaces status's own rule.
	subWrites map[string]func(cur, obj runtime.Object) (runtime.Object, error)
	// finalSubs are the subWrites whose result is final: prepare, which
	// keeps the server's fields, doesn't run after them (a namespace's
	// finalize subresource writes the spec prepare otherwise keeps)
	finalSubs map[string]bool
	// subValidate checks a write to a subresource instead of validate (a
	// pod's resize may change what its other writes may not)
	subValidate map[string]func(obj, old runtime.Object) field.ErrorList
	// admitDelete refuses to delete an object (a system priority class).
	admitDelete func(obj runtime.Object) error
	// creator records who creates an object (a CSR's requestor).
	creator func(u User, obj runtime.Object)
}

// handler serves a request for a kind or subresource of its own.
type handler func(s *Server, w http.ResponseWriter, r *http.Request, t target)

// scaler reads and sets an object's replica counts, for /scale.
type scaler struct {
	get func(obj runtime.Object) (spec, status int32, selector string)
	set func(obj runtime.Object, replicas int32)
}

// subresources is the resource's subresource names.
func (r *resource) subresources() []string {
	var subs []string
	if r.status {
		subs = append(subs, "status")
	}
	if r.scale != nil {
		subs = append(subs, "scale")
	}
	if r.binding {
		subs = append(subs, "attach", "binding", "eviction", "exec", "log", "portforward")
	}
	for _, sub := range slices.Sorted(maps.Keys(r.handlers)) {
		if sub != "" {
			subs = append(subs, sub)
		}
	}
	for _, sub := range slices.Sorted(maps.Keys(r.subWrites)) {
		if !slices.Contains(subs, sub) {
			subs = append(subs, sub)
		}
	}
	return subs
}

func (r *resource) groupResource() schema.GroupResource {
	return schema.GroupResource{Group: r.gvk.Group, Resource: r.plural}
}

// key is where an object is stored; prefix is where a list looks.
func (r *resource) key(ns, name string) string {
	return r.prefix(ns) + name
}

func (r *resource) prefix(ns string) string {
	base := "/registry/" + r.plural + "/" // core/v1's, as k0.2 stored them
	if r.storagePrefix != "" {
		base = r.storagePrefix
	} else if r.gvk.Group != "" {
		base = "/registry/" + r.gvk.Group + "/" + r.plural + "/"
	}
	if r.namespaced && ns != "" {
		return base + ns + "/"
	}
	return base
}

// verbs every resource supports, for discovery.
var verbs = metav1.Verbs{"create", "delete", "get", "list", "patch", "update", "watch"}

// registered are the kinds other files add with register (from init),
// served after the built-in ones, so that a new kind needs no change here.
var registered []func() *resource

// register adds a kind to the server's; call it from init.
func register(r func() *resource) { registered = append(registered, r) }

// resources is what the server serves, in discovery's order.
func resources() []*resource {
	rs := builtinResources()
	for _, r := range registered {
		rs = append(rs, r())
	}
	return rs
}

func builtinResources() []*resource {
	return []*resource{namespaces(), configMaps(), pods(), nodes(), secrets(), persistentVolumes(), persistentVolumeClaims(), deployments(), replicaSets(), statefulSets(), daemonSets(), controllerRevisions(), jobs(), cronJobs(), podDisruptionBudgets(), leases(), runtimeClasses(), storageClasses(), ingressClasses(), services(), ingresses(), endpointSlices()}
}

func namespaces() *resource {
	return &resource{
		gvk:    corev1.SchemeGroupVersion.WithKind("Namespace"),
		plural: "namespaces", singular: "namespace", shortNames: []string{"ns"},
		newObj:    func() runtime.Object { return &corev1.Namespace{} },
		validName: apivalidation.ValidateNamespaceName,
		status:    true,
		prepare: func(obj, old runtime.Object) {
			ns := obj.(*corev1.Namespace)
			if ns.Labels == nil {
				ns.Labels = map[string]string{}
			}
			ns.Labels[corev1.LabelMetadataName] = ns.Name
			if old == nil {
				ns.Spec.Finalizers = []corev1.FinalizerName{corev1.FinalizerKubernetes}
				ns.Status = corev1.NamespaceStatus{Phase: corev1.NamespaceActive}
				return
			}
			// the spec (finalizers) is the server's: the finalize subresource
			ns.Spec = old.(*corev1.Namespace).Spec
		},
		subWrites: map[string]func(cur, obj runtime.Object) (runtime.Object, error){"finalize": finalizeNamespace},
		finalSubs: map[string]bool{"finalize": true},
		validate:  func(runtime.Object, runtime.Object) field.ErrorList { return nil },
		columns:   []metav1.TableColumnDefinition{{Name: "Status", Type: "string", Description: "The phase of the namespace."}},
		cells:     func(obj runtime.Object) []any { return []any{string(obj.(*corev1.Namespace).Status.Phase)} },
	}
}

// maxConfigMapSize is Kubernetes' limit on a ConfigMap's data.
const maxConfigMapSize = 1 << 20

func configMaps() *resource {
	return &resource{
		gvk:    corev1.SchemeGroupVersion.WithKind("ConfigMap"),
		plural: "configmaps", singular: "configmap", namespaced: true, shortNames: []string{"cm"},
		newObj:    func() runtime.Object { return &corev1.ConfigMap{} },
		validName: apivalidation.NameIsDNSSubdomain,
		prepare:   func(runtime.Object, runtime.Object) {},
		validate:  validateConfigMap,
		columns:   []metav1.TableColumnDefinition{{Name: "Data", Type: "string", Description: "The number of keys."}},
		cells: func(obj runtime.Object) []any {
			cm := obj.(*corev1.ConfigMap)
			return []any{strconv.Itoa(len(cm.Data) + len(cm.BinaryData))}
		},
	}
}

// secrets are like ConfigMaps, for what is secret: their data is bytes
// (base64 in JSON), and stringData is merged into it on write.
func secrets() *resource {
	return &resource{
		gvk:    corev1.SchemeGroupVersion.WithKind("Secret"),
		plural: "secrets", singular: "secret", namespaced: true,
		newObj:    func() runtime.Object { return &corev1.Secret{} },
		validName: apivalidation.NameIsDNSSubdomain,
		prepare: func(obj, _ runtime.Object) {
			sec := obj.(*corev1.Secret)
			if sec.Type == "" {
				sec.Type = corev1.SecretTypeOpaque
			}
			if len(sec.StringData) > 0 && sec.Data == nil {
				sec.Data = map[string][]byte{}
			}
			for k, v := range sec.StringData {
				sec.Data[k] = []byte(v)
			}
			sec.StringData = nil
		},
		validate: func(obj, old runtime.Object) field.ErrorList {
			sec := obj.(*corev1.Secret)
			var errs field.ErrorList
			size := 0
			for k, v := range sec.Data {
				for _, msg := range validation.IsConfigMapKey(k) {
					errs = append(errs, field.Invalid(field.NewPath("data").Key(k), k, msg))
				}
				size += len(v)
			}
			if size > maxConfigMapSize {
				errs = append(errs, field.TooLong(field.NewPath("data"), "", maxConfigMapSize))
			}
			if o, ok := old.(*corev1.Secret); ok && o.Type != sec.Type {
				errs = append(errs, field.Invalid(field.NewPath("type"), sec.Type, "field is immutable"))
			}
			return append(errs, immutableSecret(sec, old)...)
		},
		fields: func(obj runtime.Object) fields.Set {
			return fields.Set{"type": string(obj.(*corev1.Secret).Type)}
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Type", Type: "string", Description: "The secret's type."},
			{Name: "Data", Type: "string", Description: "The number of keys."},
		},
		cells: func(obj runtime.Object) []any {
			sec := obj.(*corev1.Secret)
			return []any{string(sec.Type), strconv.Itoa(len(sec.Data))}
		},
	}
}

func validateConfigMap(obj, old runtime.Object) field.ErrorList {
	cm := obj.(*corev1.ConfigMap)
	var errs field.ErrorList
	size := 0
	for k, v := range cm.Data {
		p := field.NewPath("data").Key(k)
		for _, msg := range validation.IsConfigMapKey(k) {
			errs = append(errs, field.Invalid(p, k, msg))
		}
		if _, dup := cm.BinaryData[k]; dup {
			errs = append(errs, field.Invalid(p, k, "duplicate of key present in binaryData"))
		}
		size += len(k) + len(v)
	}
	for k, v := range cm.BinaryData {
		for _, msg := range validation.IsConfigMapKey(k) {
			errs = append(errs, field.Invalid(field.NewPath("binaryData").Key(k), k, msg))
		}
		size += len(k) + len(v)
	}
	if size > maxConfigMapSize {
		errs = append(errs, field.TooLong(field.NewPath(""), "", maxConfigMapSize))
	}
	if o, ok := old.(*corev1.ConfigMap); ok && o.Immutable != nil && *o.Immutable {
		if cm.Immutable == nil || !*cm.Immutable {
			errs = append(errs, field.Forbidden(field.NewPath("immutable"), "field is immutable when `immutable` is set"))
		}
		if !equalStrings(cm.Data, o.Data) || !equalBytes(cm.BinaryData, o.BinaryData) {
			errs = append(errs, field.Forbidden(field.NewPath("data"), "field is immutable when `immutable` is set"))
		}
	}
	return errs
}

// immutableSecret refuses changing an immutable Secret's data, or making
// it mutable again.
func immutableSecret(sec *corev1.Secret, old runtime.Object) field.ErrorList {
	o, ok := old.(*corev1.Secret)
	if !ok || o.Immutable == nil || !*o.Immutable {
		return nil
	}
	var errs field.ErrorList
	if sec.Immutable == nil || !*sec.Immutable {
		errs = append(errs, field.Forbidden(field.NewPath("immutable"), "field is immutable when `immutable` is set"))
	}
	if !equalBytes(sec.Data, o.Data) {
		errs = append(errs, field.Forbidden(field.NewPath("data"), "field is immutable when `immutable` is set"))
	}
	return errs
}

func equalStrings(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func equalBytes(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || string(w) != string(v) {
			return false
		}
	}
	return true
}
