package apiserver

import (
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func pods() *resource {
	return &resource{
		gvk:    corev1.SchemeGroupVersion.WithKind("Pod"),
		plural: "pods", singular: "pod", namespaced: true, shortNames: []string{"po"}, categories: []string{"all"},
		newObj:    func() runtime.Object { return &corev1.Pod{} },
		validName: apivalidation.NameIsDNSSubdomain,
		handlers:  map[string]handler{"proxy": serveProxy},
		status:    true, hasSpec: true, binding: true,
		admit: func(s *Server, obj, old runtime.Object) error {
			if old != nil {
				return nil // a pod's runtime class is fixed
			}
			defaultTolerations(obj.(*corev1.Pod), s.tolerationSeconds)
			if err := s.admitPodPriority(obj.(*corev1.Pod)); err != nil {
				return err
			}
			return s.admitPod(obj)
		},
		prepare: func(obj, old runtime.Object) {
			p := obj.(*corev1.Pod)
			defaultPodSpec(&p.Spec)
			defaultEphemeral(&p.Spec)
			if old == nil {
				p.Status = corev1.PodStatus{Phase: corev1.PodPending, QOSClass: qosClass(&p.Spec)}
			}
		},
		validate:    validatePod,
		subWrites:   map[string]func(cur, obj runtime.Object) (runtime.Object, error){ephemeralSub: writeEphemeral, resizeSub: writeResize},
		subValidate: map[string]func(obj, old runtime.Object) field.ErrorList{resizeSub: validatePodResize},
		fields: func(obj runtime.Object) fields.Set {
			p := obj.(*corev1.Pod)
			return fields.Set{"spec.nodeName": p.Spec.NodeName, "status.phase": string(p.Status.Phase),
				"spec.schedulerName": p.Spec.SchedulerName, "spec.restartPolicy": string(p.Spec.RestartPolicy)}
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Ready", Type: "string", Description: "The containers ready, of all."},
			{Name: "Status", Type: "string", Description: "The pod's phase, or why it isn't running."},
			{Name: "Restarts", Type: "string", Description: "The containers' restarts."},
			{Name: "IP", Type: "string", Priority: 1, Description: "The pod's IP."},
			{Name: "Node", Type: "string", Priority: 1, Description: "The node it runs on."},
		},
		cells: func(obj runtime.Object) []any {
			p := obj.(*corev1.Pod)
			ready, restarts := 0, int32(0)
			for _, c := range p.Status.ContainerStatuses {
				if c.Ready {
					ready++
				}
				restarts += c.RestartCount
			}
			return []any{fmt.Sprintf("%d/%d", ready, len(p.Spec.Containers)), podStatus(p), fmt.Sprint(restarts),
				orNone(p.Status.PodIP), orNone(p.Spec.NodeName)}
		},
	}
}

// podStatus is kubectl's STATUS column: why the pod isn't running, else
// its phase.
func podStatus(p *corev1.Pod) string {
	if p.DeletionTimestamp != nil {
		return "Terminating"
	}
	if p.Status.Reason != "" {
		return p.Status.Reason
	}
	for _, c := range p.Status.ContainerStatuses {
		switch {
		case c.State.Waiting != nil && c.State.Waiting.Reason != "":
			return c.State.Waiting.Reason
		case c.State.Terminated != nil && c.State.Terminated.Reason != "" && p.Status.Phase != corev1.PodSucceeded:
			return c.State.Terminated.Reason
		}
	}
	return string(p.Status.Phase)
}

// defaultPodSpec sets Kubernetes' defaults on a pod spec.
func defaultPodSpec(s *corev1.PodSpec) {
	if s.RestartPolicy == "" {
		s.RestartPolicy = corev1.RestartPolicyAlways
	}
	if s.DNSPolicy == "" {
		s.DNSPolicy = corev1.DNSClusterFirst
	}
	if s.SchedulerName == "" {
		s.SchedulerName = corev1.DefaultSchedulerName
	}
	if s.TerminationGracePeriodSeconds == nil {
		grace := int64(corev1.DefaultTerminationGracePeriodSeconds)
		s.TerminationGracePeriodSeconds = &grace
	}
	if s.SecurityContext == nil {
		s.SecurityContext = &corev1.PodSecurityContext{}
	}
	if s.EnableServiceLinks == nil {
		on := corev1.DefaultEnableServiceLinks
		s.EnableServiceLinks = &on
	}
	for i := range s.Volumes {
		if v := s.Volumes[i].Image; v != nil && v.PullPolicy == "" {
			v.PullPolicy = corev1.PullIfNotPresent
			if latest(v.Reference) {
				v.PullPolicy = corev1.PullAlways
			}
		}
	}
	for _, cs := range [][]corev1.Container{s.InitContainers, s.Containers} {
		for i := range cs {
			defaultContainer(&cs[i])
		}
	}
}

func defaultContainer(c *corev1.Container) {
	defaultRequests(c)
	if c.TerminationMessagePath == "" {
		c.TerminationMessagePath = corev1.TerminationMessagePathDefault
	}
	if c.TerminationMessagePolicy == "" {
		c.TerminationMessagePolicy = corev1.TerminationMessageReadFile
	}
	if c.ImagePullPolicy == "" {
		c.ImagePullPolicy = corev1.PullIfNotPresent
		if latest(c.Image) {
			c.ImagePullPolicy = corev1.PullAlways
		}
	}
	for i := range c.Ports {
		if c.Ports[i].Protocol == "" {
			c.Ports[i].Protocol = corev1.ProtocolTCP
		}
	}
}

// latest is whether image is untagged or :latest (and has no digest):
// Kubernetes then pulls it every time.
func latest(image string) bool {
	if strings.Contains(image, "@") {
		return false
	}
	name := image[strings.LastIndex(image, "/")+1:]
	i := strings.LastIndex(name, ":")
	return i < 0 || name[i+1:] == "latest"
}

// qosClass is the pod's quality of service: Guaranteed when every
// container's CPU and memory requests equal their limits, BestEffort with
// none, else Burstable.
func qosClass(s *corev1.PodSpec) corev1.PodQOSClass {
	guaranteed, none := true, true
	for _, c := range append(append([]corev1.Container{}, s.InitContainers...), s.Containers...) {
		if len(c.Resources.Requests) > 0 || len(c.Resources.Limits) > 0 {
			none = false
		}
		for _, r := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
			lim, ok := c.Resources.Limits[r]
			req, hasReq := c.Resources.Requests[r]
			if !ok || (hasReq && req.Cmp(lim) != 0) {
				guaranteed = false
			}
		}
	}
	switch {
	case none:
		return corev1.PodQOSBestEffort
	case guaranteed:
		return corev1.PodQOSGuaranteed
	}
	return corev1.PodQOSBurstable
}

// podUpdatable is what a pod's spec may change after it is created.
const podUpdatable = "pod updates may not change fields other than `spec.containers[*].image`, `spec.initContainers[*].image`, `spec.activeDeadlineSeconds` or `spec.tolerations`"

func validatePod(obj, old runtime.Object) field.ErrorList {
	p := obj.(*corev1.Pod)
	errs := validatePodSpec(&p.Spec, field.NewPath("spec"))
	if o, ok := old.(*corev1.Pod); ok {
		allowed := o.Spec.DeepCopy()
		for i := range allowed.Containers {
			if i < len(p.Spec.Containers) {
				allowed.Containers[i].Image = p.Spec.Containers[i].Image
			}
		}
		for i := range allowed.InitContainers {
			if i < len(p.Spec.InitContainers) {
				allowed.InitContainers[i].Image = p.Spec.InitContainers[i].Image
			}
		}
		if ephemeralAdded(o.Spec.EphemeralContainers, p.Spec.EphemeralContainers) {
			allowed.EphemeralContainers = p.Spec.EphemeralContainers
		} else {
			errs = append(errs, field.Forbidden(field.NewPath("spec", "ephemeralContainers"), "existing ephemeral containers may not be changed"))
			allowed.EphemeralContainers = p.Spec.EphemeralContainers
		}
		allowed.ActiveDeadlineSeconds = p.Spec.ActiveDeadlineSeconds
		allowed.Tolerations = p.Spec.Tolerations
		if !apiequality.Semantic.DeepEqual(allowed, &p.Spec) {
			errs = append(errs, field.Forbidden(field.NewPath("spec"), podUpdatable))
		}
	}
	return errs
}

var (
	restartPolicies = sets.New(corev1.RestartPolicyAlways, corev1.RestartPolicyOnFailure, corev1.RestartPolicyNever)
	dnsPolicies     = sets.New(corev1.DNSClusterFirst, corev1.DNSClusterFirstWithHostNet, corev1.DNSDefault, corev1.DNSNone)
	protocols       = sets.New(corev1.ProtocolTCP, corev1.ProtocolUDP, corev1.ProtocolSCTP)
	pullPolicies    = sets.New(corev1.PullAlways, corev1.PullIfNotPresent, corev1.PullNever)
)

// validatePodSpec checks what sax k uses of a pod spec.
func validatePodSpec(s *corev1.PodSpec, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	if len(s.Containers) == 0 {
		errs = append(errs, field.Required(path.Child("containers"), ""))
	}
	names := sets.New[string]()
	for kind, cs := range map[string][]corev1.Container{"initContainers": s.InitContainers, "containers": s.Containers} {
		for i, c := range cs {
			errs = append(errs, validateContainer(&c, path.Child(kind).Index(i), names)...)
			errs = append(errs, validateResizePolicy(&c, s.RestartPolicy, path.Child(kind).Index(i))...)
		}
	}
	errs = append(errs, validateEphemeral(s, path, names)...)
	if !restartPolicies.Has(s.RestartPolicy) {
		errs = append(errs, field.NotSupported(path.Child("restartPolicy"), s.RestartPolicy, sets.List(restartPolicies)))
	}
	if !dnsPolicies.Has(s.DNSPolicy) {
		errs = append(errs, field.NotSupported(path.Child("dnsPolicy"), s.DNSPolicy, sets.List(dnsPolicies)))
	}
	errs = append(errs, validateSysctls(s.SecurityContext, s.HostNetwork, path.Child("securityContext", "sysctls"))...)
	errs = append(errs, validateTrustProjections(s.Volumes, path.Child("volumes"))...)
	return errs
}

func validateContainer(c *corev1.Container, path *field.Path, names sets.Set[string]) field.ErrorList {
	var errs field.ErrorList
	for _, msg := range validation.IsDNS1123Label(c.Name) {
		errs = append(errs, field.Invalid(path.Child("name"), c.Name, msg))
	}
	if names.Has(c.Name) {
		errs = append(errs, field.Duplicate(path.Child("name"), c.Name))
	}
	names.Insert(c.Name)
	if strings.TrimSpace(c.Image) == "" {
		errs = append(errs, field.Required(path.Child("image"), ""))
	}
	if !pullPolicies.Has(c.ImagePullPolicy) {
		errs = append(errs, field.NotSupported(path.Child("imagePullPolicy"), c.ImagePullPolicy, sets.List(pullPolicies)))
	}
	for i, p := range c.Ports {
		pp := path.Child("ports").Index(i)
		for _, msg := range validation.IsValidPortNum(int(p.ContainerPort)) {
			errs = append(errs, field.Invalid(pp.Child("containerPort"), p.ContainerPort, msg))
		}
		if !protocols.Has(p.Protocol) {
			errs = append(errs, field.NotSupported(pp.Child("protocol"), p.Protocol, sets.List(protocols)))
		}
	}
	for i, e := range c.Env {
		for _, msg := range validation.IsEnvVarName(e.Name) {
			errs = append(errs, field.Invalid(path.Child("env").Index(i).Child("name"), e.Name, msg))
		}
	}
	return errs
}

func orNone(s string) string {
	if s == "" {
		return "<none>"
	}
	return s
}

// DefaultTolerationSeconds is how long pods stay on a node that is not
// ready or unreachable, as Kubernetes' DefaultTolerationSeconds admission.
const DefaultTolerationSeconds = 300

// SetTolerationSeconds sets how long new pods tolerate their node being
// not ready or unreachable.
func (s *Server) SetTolerationSeconds(seconds int64) { s.tolerationSeconds = seconds }

// defaultTolerations gives a pod tolerations of its node being not ready
// or unreachable for seconds, unless it has its own.
func defaultTolerations(p *corev1.Pod, seconds int64) {
	for _, key := range []string{corev1.TaintNodeNotReady, corev1.TaintNodeUnreachable} {
		has := false
		for _, t := range p.Spec.Tolerations {
			if (t.Key == key || t.Key == "" && t.Operator == corev1.TolerationOpExists) &&
				(t.Effect == "" || t.Effect == corev1.TaintEffectNoExecute) {
				has = true
			}
		}
		if !has {
			secs := seconds
			p.Spec.Tolerations = append(p.Spec.Tolerations, corev1.Toleration{Key: key, Operator: corev1.TolerationOpExists,
				Effect: corev1.TaintEffectNoExecute, TolerationSeconds: &secs})
		}
	}
}
