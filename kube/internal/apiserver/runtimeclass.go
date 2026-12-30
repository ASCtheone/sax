package apiserver

import (
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apiresource "k8s.io/apimachinery/pkg/api/resource"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/asc/sax/kube/internal/store"
)

// The runtime classes every cluster has: runc, a container (the default),
// and saxvm, a micro-VM.
const (
	RuntimeRunc  = "runc"
	RuntimeSaxVM = "saxvm"
)

// MicroVMResource is a node's capacity for micro-VMs: each saxvm pod
// takes one, through its RuntimeClass's overhead.
const MicroVMResource corev1.ResourceName = "k.sax.dev/micro-vm"

// RuntimeLabelPrefix marks the runtime classes a node offers: a node
// with runtime.k.sax.dev/saxvm=true runs saxvm pods.
const RuntimeLabelPrefix = "runtime.k.sax.dev/"

// defaultRuntimeClasses are created with the cluster. A micro-VM costs
// about 64 MiB on its machine besides what its pod asks for.
func defaultRuntimeClasses() []*nodev1.RuntimeClass {
	return []*nodev1.RuntimeClass{
		{ObjectMeta: metav1.ObjectMeta{Name: RuntimeRunc}, Handler: RuntimeRunc},
		{ObjectMeta: metav1.ObjectMeta{Name: RuntimeSaxVM}, Handler: RuntimeSaxVM,
			Overhead: &nodev1.Overhead{PodFixed: corev1.ResourceList{
				corev1.ResourceCPU: apiresource.MustParse("50m"), corev1.ResourceMemory: apiresource.MustParse("64Mi"),
				MicroVMResource: apiresource.MustParse("1"),
			}},
			Scheduling: &nodev1.Scheduling{NodeSelector: map[string]string{RuntimeLabelPrefix + RuntimeSaxVM: "true"}}},
	}
}

func runtimeClasses() *resource {
	return &resource{
		gvk:    nodev1.SchemeGroupVersion.WithKind("RuntimeClass"),
		plural: "runtimeclasses", singular: "runtimeclass",
		newObj:    func() runtime.Object { return &nodev1.RuntimeClass{} },
		validName: apivalidation.NameIsDNSSubdomain,
		prepare:   func(_, _ runtime.Object) {},
		validate: func(obj, old runtime.Object) field.ErrorList {
			rc := obj.(*nodev1.RuntimeClass)
			var errs field.ErrorList
			for _, msg := range validation.IsDNS1123Label(rc.Handler) {
				errs = append(errs, field.Invalid(field.NewPath("handler"), rc.Handler, msg))
			}
			if o, ok := old.(*nodev1.RuntimeClass); ok && o.Handler != rc.Handler {
				errs = append(errs, field.Invalid(field.NewPath("handler"), rc.Handler, "field is immutable"))
			}
			return errs
		},
		columns: []metav1.TableColumnDefinition{{Name: "Handler", Type: "string", Description: "The runtime that runs its pods."}},
		cells:   func(obj runtime.Object) []any { return []any{obj.(*nodev1.RuntimeClass).Handler} },
	}
}

// initRuntimeClasses creates the default runtime classes that don't
// exist yet.
func (s *Server) initRuntimeClasses() error {
	res := s.byGV[nodev1.SchemeGroupVersion]["runtimeclasses"]
	for _, rc := range defaultRuntimeClasses() {
		rc.UID, rc.CreationTimestamp = uuid.NewUUID(), metav1.NewTime(s.now().Truncate(1e9))
		rc.GetObjectKind().SetGroupVersionKind(res.gvk)
		data, err := encodeStored(rc)
		if err != nil {
			return err
		}
		if _, err := s.st.Create(res.key("", rc.Name), data); err != nil && !errors.Is(err, store.ErrExists) {
			return fmt.Errorf("create runtime class %s: %w", rc.Name, err)
		}
	}
	return nil
}

// admitPod applies the pod's RuntimeClass, as Kubernetes' RuntimeClass
// admission does: its overhead and scheduling; and refuses what a saxvm
// pod can't have yet.
func (s *Server) admitPod(obj runtime.Object) error {
	p := obj.(*corev1.Pod)
	reject := func(msg string) error {
		return apierrors.NewForbidden(corev1.Resource("pods"), p.Name, errors.New(msg))
	}
	if p.Spec.RuntimeClassName == nil || *p.Spec.RuntimeClassName == "" {
		if p.Spec.Overhead != nil {
			return reject("pod rejected: Pod Overhead set without corresponding RuntimeClass defined Overhead")
		}
		return nil
	}
	name := *p.Spec.RuntimeClassName
	o, err := s.loadObject(s.byGV[nodev1.SchemeGroupVersion]["runtimeclasses"], "", name)
	if apierrors.IsNotFound(err) {
		return reject(fmt.Sprintf("pod rejected: RuntimeClass %q not found", name))
	}
	if err != nil {
		return err
	}
	rc := o.(*nodev1.RuntimeClass)
	if rc.Overhead != nil {
		if p.Spec.Overhead != nil && !apiequality.Semantic.DeepEqual(p.Spec.Overhead, rc.Overhead.PodFixed) {
			return reject("pod rejected: Pod's Overhead doesn't match RuntimeClass's defined Overhead")
		}
		p.Spec.Overhead = rc.Overhead.PodFixed.DeepCopy()
	} else if p.Spec.Overhead != nil {
		return reject("pod rejected: Pod Overhead set without corresponding RuntimeClass defined Overhead")
	}
	if rc.Scheduling != nil {
		if p.Spec.NodeSelector == nil && len(rc.Scheduling.NodeSelector) > 0 {
			p.Spec.NodeSelector = map[string]string{}
		}
		for k, v := range rc.Scheduling.NodeSelector {
			if have, ok := p.Spec.NodeSelector[k]; ok && have != v {
				return reject(fmt.Sprintf("conflict: runtimeClass.scheduling.nodeSelector[%s] = %s; pod.spec.nodeSelector[%s] = %s", k, v, k, have))
			}
			p.Spec.NodeSelector[k] = v
		}
		p.Spec.Tolerations = append(p.Spec.Tolerations, rc.Scheduling.Tolerations...)
	}
	if rc.Handler == RuntimeSaxVM {
		if errs := saxvmLimits(p); len(errs) > 0 {
			return apierrors.NewInvalid(corev1.SchemeGroupVersion.WithKind("Pod").GroupKind(), p.Name, errs)
		}
	}
	return nil
}

// saxvmLimits is what a micro-VM pod can't have yet: each container runs
// in its own VM, which shares no network or process space.
func saxvmLimits(p *corev1.Pod) field.ErrorList {
	spec := field.NewPath("spec")
	var errs field.ErrorList
	if n := len(p.Spec.Containers); n > 1 {
		errs = append(errs, field.Invalid(spec.Child("containers"), n, "a saxvm pod has one container for now: each runs in its own micro-VM"))
	}
	if p.Spec.HostNetwork || p.Spec.HostPID || p.Spec.HostIPC {
		errs = append(errs, field.Forbidden(spec, "a saxvm pod can't share the node's network, PIDs or IPC"))
	}
	for i, c := range p.Spec.Containers {
		if sc := c.SecurityContext; sc != nil && sc.Privileged != nil && *sc.Privileged {
			errs = append(errs, field.Forbidden(spec.Child("containers").Index(i).Child("securityContext", "privileged"), "a saxvm pod can't be privileged"))
		}
	}
	return errs
}
