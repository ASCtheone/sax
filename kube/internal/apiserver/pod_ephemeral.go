package apiserver

import (
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// ephemeralSub is pods' subresource that adds ephemeral containers.
const ephemeralSub = "ephemeralcontainers"

// writeEphemeral is a write to pods/ephemeralcontainers: the pod as it
// is, with the request's ephemeral containers.
func writeEphemeral(cur, obj runtime.Object) (runtime.Object, error) {
	out := cur.(*corev1.Pod).DeepCopy()
	out.Spec.EphemeralContainers = obj.(*corev1.Pod).Spec.EphemeralContainers
	return out, nil
}

// defaultEphemeral defaults the ephemeral containers as containers.
func defaultEphemeral(s *corev1.PodSpec) {
	for i := range s.EphemeralContainers {
		c := corev1.Container(s.EphemeralContainers[i].EphemeralContainerCommon)
		defaultContainer(&c)
		s.EphemeralContainers[i].EphemeralContainerCommon = corev1.EphemeralContainerCommon(c)
	}
}

// validateEphemeral checks the pod's ephemeral containers: as containers,
// their names unique among all the pod's, without what they may not have
// (ports, probes, lifecycle hooks, resources).
func validateEphemeral(s *corev1.PodSpec, path *field.Path, names sets.Set[string]) field.ErrorList {
	var errs field.ErrorList
	for i := range s.EphemeralContainers {
		ec := &s.EphemeralContainers[i]
		p := path.Child("ephemeralContainers").Index(i)
		c := corev1.Container(ec.EphemeralContainerCommon)
		errs = append(errs, validateContainer(&c, p, names)...)
		for _, f := range []struct {
			name string
			set  bool
		}{
			{"ports", len(c.Ports) > 0}, {"livenessProbe", c.LivenessProbe != nil}, {"readinessProbe", c.ReadinessProbe != nil},
			{"startupProbe", c.StartupProbe != nil}, {"lifecycle", c.Lifecycle != nil},
			{"resources", len(c.Resources.Limits) > 0 || len(c.Resources.Requests) > 0}, {"resizePolicy", len(c.ResizePolicy) > 0},
			{"restartPolicy", c.RestartPolicy != nil},
		} {
			if f.set {
				errs = append(errs, field.Forbidden(p.Child(f.name), "cannot be set for an Ephemeral Container"))
			}
		}
		if t := ec.TargetContainerName; t != "" && !names.Has(t) {
			errs = append(errs, field.NotFound(p.Child("targetContainerName"), t))
		}
	}
	return errs
}

// ephemeralAdded is whether now only adds ephemeral containers to was:
// those there stay as they were.
func ephemeralAdded(was, now []corev1.EphemeralContainer) bool {
	if len(now) < len(was) {
		return false
	}
	return apiequality.Semantic.DeepEqual(was, now[:len(was)])
}
