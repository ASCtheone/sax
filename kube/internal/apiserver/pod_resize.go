package apiserver

import (
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// resizeSub is pods' subresource that resizes their containers in place
// (InPlacePodVerticalScaling): it writes only their CPU and memory
// requests and limits and their resize policies; the node applies them.
const resizeSub = "resize"

var (
	resizable        = sets.New(corev1.ResourceCPU, corev1.ResourceMemory)
	resizePolicies   = sets.New(corev1.NotRequired, corev1.RestartContainer)
	errRenamedOnSize = "containers may not be renamed or reordered on resize"
)

// writeResize is a write to pods/resize: the pod as it is, with the
// request's containers' (and init containers') resources and resize
// policies, by position; renamed or reordered containers are refused.
func writeResize(cur, obj runtime.Object) (runtime.Object, error) {
	old, in := cur.(*corev1.Pod), obj.(*corev1.Pod)
	var errs field.ErrorList
	errs = append(errs, sameNames(old.Spec.Containers, in.Spec.Containers, field.NewPath("spec", "containers"))...)
	errs = append(errs, sameNames(old.Spec.InitContainers, in.Spec.InitContainers, field.NewPath("spec", "initContainers"))...)
	if len(errs) > 0 {
		return nil, apierrors.NewInvalid(old.GroupVersionKind().GroupKind(), old.Name, errs)
	}
	out := old.DeepCopy()
	for i := range out.Spec.Containers {
		out.Spec.Containers[i].Resources = *in.Spec.Containers[i].Resources.DeepCopy()
		out.Spec.Containers[i].ResizePolicy = in.Spec.Containers[i].ResizePolicy
	}
	for i := range out.Spec.InitContainers {
		out.Spec.InitContainers[i].Resources = *in.Spec.InitContainers[i].Resources.DeepCopy()
		out.Spec.InitContainers[i].ResizePolicy = in.Spec.InitContainers[i].ResizePolicy
	}
	out.Spec.Resources = in.Spec.Resources.DeepCopy()
	return out, nil
}

// sameNames refuses containers renamed, reordered, added or removed.
func sameNames(was, now []corev1.Container, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	if len(was) != len(now) {
		return field.ErrorList{field.Forbidden(path, "containers may not be added or removed on resize")}
	}
	for i := range was {
		if was[i].Name != now[i].Name {
			errs = append(errs, field.Forbidden(path.Index(i).Child("name"), errRenamedOnSize))
		}
	}
	return errs
}

// validatePodResize checks a resize: the pod still valid, its QoS class
// the same, no request or limit removed, only CPU and memory changed, and
// of init containers only sidecars'.
func validatePodResize(obj, old runtime.Object) field.ErrorList {
	p, o := obj.(*corev1.Pod), old.(*corev1.Pod)
	spec := field.NewPath("spec")
	errs := validatePodSpec(&p.Spec, spec)
	if was, now := qosClass(&o.Spec), qosClass(&p.Spec); was != now {
		errs = append(errs, field.Invalid(spec, now, "Pod QOS Class may not change as a result of resizing"))
	}
	for i := range p.Spec.Containers {
		errs = append(errs, validateContainerResize(&p.Spec.Containers[i], &o.Spec.Containers[i], spec.Child("containers").Index(i))...)
	}
	for i := range p.Spec.InitContainers {
		c, was := &p.Spec.InitContainers[i], &o.Spec.InitContainers[i]
		path := spec.Child("initContainers").Index(i)
		if !isRestartable(was) && !apiequality.Semantic.DeepEqual(c.Resources, was.Resources) {
			errs = append(errs, field.Forbidden(path.Child("resources"), "resources for non-sidecar init containers are immutable"))
			continue
		}
		errs = append(errs, validateContainerResize(c, was, path)...)
	}
	return errs
}

func isRestartable(c *corev1.Container) bool {
	return c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways
}

// validateContainerResize checks one container's new resources against
// its old ones.
func validateContainerResize(c, was *corev1.Container, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	res := path.Child("resources")
	for name := range was.Resources.Limits {
		if _, ok := c.Resources.Limits[name]; !ok {
			errs = append(errs, field.Forbidden(res.Child("limits").Key(string(name)), "resource limits cannot be removed"))
		}
	}
	for name := range was.Resources.Requests {
		if _, ok := c.Resources.Requests[name]; !ok {
			errs = append(errs, field.Forbidden(res.Child("requests").Key(string(name)), "resource requests cannot be removed"))
		}
	}
	if !apiequality.Semantic.DeepEqual(otherResources(c.Resources.Requests), otherResources(was.Resources.Requests)) ||
		!apiequality.Semantic.DeepEqual(otherResources(c.Resources.Limits), otherResources(was.Resources.Limits)) {
		errs = append(errs, field.Forbidden(res, "only cpu and memory resources are mutable"))
	}
	return errs
}

// otherResources is l without CPU and memory (nil if nothing is left).
func otherResources(l corev1.ResourceList) corev1.ResourceList {
	var out corev1.ResourceList
	for name, q := range l {
		if resizable.Has(name) {
			continue
		}
		if out == nil {
			out = corev1.ResourceList{}
		}
		out[name] = q
	}
	return out
}

// validateResizePolicy checks a container's resize policy: CPU and
// memory, once each, NotRequired or RestartContainer (only NotRequired
// in a pod that never restarts its containers).
func validateResizePolicy(c *corev1.Container, podPolicy corev1.RestartPolicy, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	seen := sets.New[corev1.ResourceName]()
	for i, rp := range c.ResizePolicy {
		p := path.Child("resizePolicy").Index(i)
		switch {
		case !resizable.Has(rp.ResourceName):
			errs = append(errs, field.NotSupported(p.Child("resourceName"), rp.ResourceName, []string{string(corev1.ResourceCPU), string(corev1.ResourceMemory)}))
		case seen.Has(rp.ResourceName):
			errs = append(errs, field.Duplicate(p.Child("resourceName"), rp.ResourceName))
		}
		seen.Insert(rp.ResourceName)
		switch {
		case !resizePolicies.Has(rp.RestartPolicy):
			errs = append(errs, field.NotSupported(p.Child("restartPolicy"), rp.RestartPolicy, []string{string(corev1.NotRequired), string(corev1.RestartContainer)}))
		case rp.RestartPolicy == corev1.RestartContainer && podPolicy == corev1.RestartPolicyNever && !isRestartable(c):
			errs = append(errs, field.Invalid(p.Child("restartPolicy"), rp.RestartPolicy, "must be 'NotRequired' when `restartPolicy` is 'Never'"))
		}
	}
	return errs
}

// defaultRequests sets the requests a container leaves out to its limits,
// as upstream's pod defaults.
func defaultRequests(c *corev1.Container) {
	for name, q := range c.Resources.Limits {
		if _, ok := c.Resources.Requests[name]; ok {
			continue
		}
		if c.Resources.Requests == nil {
			c.Resources.Requests = corev1.ResourceList{}
		}
		c.Resources.Requests[name] = q.DeepCopy()
	}
}
