package apiserver

import (
	"strings"

	resourcev1 "k8s.io/api/resource/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// Dynamic resource allocation's kinds (resource.k8s.io/v1), stored and
// validated as Kubernetes does for their common fields: drivers publish
// ResourceSlices, admins DeviceClasses and DeviceTaintRules, users
// ResourceClaims and their templates. sax k's scheduler doesn't allocate
// claims yet; a DRA driver's controller or the claim's status can.
func init() {
	register(deviceClasses)
	register(resourceClaims)
	register(resourceClaimTemplates)
	register(resourceSlices)
	register(deviceTaintRules)
}

// maxResourceSliceDevices and maxReservedFor are Kubernetes' limits.
const (
	maxResourceSliceDevices = resourcev1.ResourceSliceMaxDevices
	maxReservedFor          = resourcev1.ResourceClaimReservedForMaxSize
	maxDeviceRequests       = 32
)

func deviceClasses() *resource {
	return &resource{
		gvk:    resourcev1.SchemeGroupVersion.WithKind("DeviceClass"),
		plural: "deviceclasses", singular: "deviceclass",
		newObj:    func() runtime.Object { return &resourcev1.DeviceClass{} },
		validName: apivalidation.NameIsDNSSubdomain,
		hasSpec:   true,
		prepare:   noPrepare,
		validate: func(obj, _ runtime.Object) field.ErrorList {
			sp := obj.(*resourcev1.DeviceClass).Spec
			errs := validateSelectors(sp.Selectors, specPath.Child("selectors"))
			for i, c := range sp.Config {
				errs = append(errs, validateOpaque(c.Opaque, specPath.Child("config").Index(i).Child("opaque"))...)
			}
			return errs
		},
		cells: func(runtime.Object) []any { return []any{} },
	}
}

func validateSelectors(sels []resourcev1.DeviceSelector, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	if len(sels) > 32 {
		errs = append(errs, field.TooMany(p, len(sels), 32))
	}
	for i, s := range sels {
		if s.CEL == nil {
			errs = append(errs, field.Required(p.Index(i).Child("cel"), ""))
			continue
		}
		errs = append(errs, required(strings.TrimSpace(s.CEL.Expression), p.Index(i).Child("cel", "expression"))...)
	}
	return errs
}

func validateOpaque(o *resourcev1.OpaqueDeviceConfiguration, p *field.Path) field.ErrorList {
	if o == nil {
		return field.ErrorList{field.Required(p, "")}
	}
	errs := dnsSubdomain(o.Driver, p.Child("driver"))
	if len(o.Parameters.Raw) == 0 {
		errs = append(errs, field.Required(p.Child("parameters"), ""))
	}
	return errs
}

func resourceClaims() *resource {
	return &resource{
		gvk:    resourcev1.SchemeGroupVersion.WithKind("ResourceClaim"),
		plural: "resourceclaims", singular: "resourceclaim", namespaced: true,
		newObj:    func() runtime.Object { return &resourcev1.ResourceClaim{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true,
		prepare:   func(obj, _ runtime.Object) { defaultClaimSpec(&obj.(*resourcev1.ResourceClaim).Spec) },
		validate: func(obj, old runtime.Object) field.ErrorList {
			c := obj.(*resourcev1.ResourceClaim)
			errs := validateClaimSpec(c.Spec, specPath)
			if len(c.Status.ReservedFor) > maxReservedFor {
				errs = append(errs, field.TooMany(field.NewPath("status", "reservedFor"), len(c.Status.ReservedFor), maxReservedFor))
			}
			if c.Status.Allocation == nil && len(c.Status.ReservedFor) > 0 {
				errs = append(errs, field.Forbidden(field.NewPath("status", "reservedFor"), "may not be specified when `allocated` is not set"))
			}
			if o, ok := old.(*resourcev1.ResourceClaim); ok {
				errs = append(errs, immutable(!apiequality.Semantic.DeepEqual(o.Spec, c.Spec), specPath, "")...)
			}
			return errs
		},
		columns: []metav1.TableColumnDefinition{{Name: "State", Type: "string", Description: "Whether it is allocated and reserved."}},
		cells:   func(obj runtime.Object) []any { return []any{claimState(obj.(*resourcev1.ResourceClaim))} },
	}
}

// claimState is kubectl's State column: allocated, reserved, deleted, or
// pending.
func claimState(c *resourcev1.ResourceClaim) string {
	var s []string
	if c.DeletionTimestamp != nil {
		s = append(s, "deleted")
	}
	if c.Status.Allocation != nil {
		s = append(s, "allocated")
	}
	if len(c.Status.ReservedFor) > 0 {
		s = append(s, "reserved")
	}
	if len(s) == 0 {
		return "pending"
	}
	return strings.Join(s, ",")
}

// defaultClaimSpec sets what Kubernetes defaults: a request takes one
// device.
func defaultClaimSpec(sp *resourcev1.ResourceClaimSpec) {
	def := func(mode *resourcev1.DeviceAllocationMode, count *int64) {
		if *mode == "" {
			*mode = resourcev1.DeviceAllocationModeExactCount
		}
		if *mode == resourcev1.DeviceAllocationModeExactCount && *count == 0 {
			*count = 1
		}
	}
	for i := range sp.Devices.Requests {
		r := &sp.Devices.Requests[i]
		if r.Exactly != nil {
			def(&r.Exactly.AllocationMode, &r.Exactly.Count)
		}
		for j := range r.FirstAvailable {
			def(&r.FirstAvailable[j].AllocationMode, &r.FirstAvailable[j].Count)
		}
	}
}

var allocationModes = sets.New(resourcev1.DeviceAllocationModeExactCount, resourcev1.DeviceAllocationModeAll)

func validateClaimSpec(sp resourcev1.ResourceClaimSpec, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	rp := p.Child("devices", "requests")
	if len(sp.Devices.Requests) > maxDeviceRequests {
		errs = append(errs, field.TooMany(rp, len(sp.Devices.Requests), maxDeviceRequests))
	}
	seen := sets.New[string]()
	for i, r := range sp.Devices.Requests {
		ip := rp.Index(i)
		errs = append(errs, dnsLabel(r.Name, ip.Child("name"))...)
		if seen.Has(r.Name) {
			errs = append(errs, field.Duplicate(ip.Child("name"), r.Name))
		}
		seen.Insert(r.Name)
		switch {
		case (r.Exactly == nil) == (len(r.FirstAvailable) == 0):
			errs = append(errs, field.Required(ip, "exactly one of `exactly` or `firstAvailable` is required"))
		case r.Exactly != nil:
			e := r.Exactly
			errs = append(errs, validateDeviceRequest(e.DeviceClassName, e.AllocationMode, e.Count, e.Selectors, ip.Child("exactly"))...)
		default:
			for j, sub := range r.FirstAvailable {
				sp := ip.Child("firstAvailable").Index(j)
				errs = append(errs, dnsLabel(sub.Name, sp.Child("name"))...)
				errs = append(errs, validateDeviceRequest(sub.DeviceClassName, sub.AllocationMode, sub.Count, sub.Selectors, sp)...)
			}
		}
	}
	for i, c := range sp.Devices.Config {
		errs = append(errs, validateOpaque(c.Opaque, p.Child("devices", "config").Index(i).Child("opaque"))...)
	}
	return errs
}

func validateDeviceRequest(class string, mode resourcev1.DeviceAllocationMode, count int64, sels []resourcev1.DeviceSelector, p *field.Path) field.ErrorList {
	errs := dnsSubdomain(class, p.Child("deviceClassName"))
	switch {
	case !allocationModes.Has(mode):
		errs = append(errs, field.NotSupported(p.Child("allocationMode"), mode, sets.List(allocationModes)))
	case mode == resourcev1.DeviceAllocationModeExactCount && count <= 0:
		errs = append(errs, field.Invalid(p.Child("count"), count, "must be greater than zero"))
	case mode == resourcev1.DeviceAllocationModeAll && count != 0:
		errs = append(errs, field.Invalid(p.Child("count"), count, "must not be specified when allocationMode is 'All'"))
	}
	return append(errs, validateSelectors(sels, p.Child("selectors"))...)
}

func resourceClaimTemplates() *resource {
	return &resource{
		gvk:    resourcev1.SchemeGroupVersion.WithKind("ResourceClaimTemplate"),
		plural: "resourceclaimtemplates", singular: "resourceclaimtemplate", namespaced: true,
		newObj:    func() runtime.Object { return &resourcev1.ResourceClaimTemplate{} },
		validName: apivalidation.NameIsDNSSubdomain,
		prepare:   func(obj, _ runtime.Object) { defaultClaimSpec(&obj.(*resourcev1.ResourceClaimTemplate).Spec.Spec) },
		validate: func(obj, old runtime.Object) field.ErrorList {
			ct := obj.(*resourcev1.ResourceClaimTemplate)
			errs := validateClaimSpec(ct.Spec.Spec, specPath.Child("spec"))
			if o, ok := old.(*resourcev1.ResourceClaimTemplate); ok {
				errs = append(errs, immutable(!apiequality.Semantic.DeepEqual(o.Spec, ct.Spec), specPath, "")...)
			}
			return errs
		},
		cells: func(runtime.Object) []any { return []any{} },
	}
}

func resourceSlices() *resource {
	return &resource{
		gvk:    resourcev1.SchemeGroupVersion.WithKind("ResourceSlice"),
		plural: "resourceslices", singular: "resourceslice",
		newObj:    func() runtime.Object { return &resourcev1.ResourceSlice{} },
		validName: apivalidation.NameIsDNSSubdomain,
		hasSpec:   true,
		prepare:   noPrepare,
		validate:  validateResourceSlice,
		fields: func(obj runtime.Object) fields.Set {
			sp := obj.(*resourcev1.ResourceSlice).Spec
			return fields.Set{resourcev1.ResourceSliceSelectorNodeName: deref(sp.NodeName),
				resourcev1.ResourceSliceSelectorDriver: sp.Driver, resourcev1.ResourceSliceSelectorPoolName: sp.Pool.Name}
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Node", Type: "string", Description: "The node its devices are on."},
			{Name: "Driver", Type: "string", Description: "The driver that publishes it."},
			{Name: "Pool", Type: "string", Description: "The pool its devices are in."},
		},
		cells: func(obj runtime.Object) []any {
			sp := obj.(*resourcev1.ResourceSlice).Spec
			return []any{orNone(deref(sp.NodeName)), sp.Driver, sp.Pool.Name}
		},
	}
}

func validateResourceSlice(obj, old runtime.Object) field.ErrorList {
	sp := obj.(*resourcev1.ResourceSlice).Spec
	errs := csiDriverName(sp.Driver, specPath.Child("driver"))
	pp := specPath.Child("pool")
	errs = append(errs, required(sp.Pool.Name, pp.Child("name"))...)
	for _, seg := range strings.Split(sp.Pool.Name, "/") {
		if sp.Pool.Name != "" {
			errs = append(errs, dnsSubdomain(seg, pp.Child("name"))...)
		}
	}
	if sp.Pool.Generation < 0 {
		errs = append(errs, field.Invalid(pp.Child("generation"), sp.Pool.Generation, "must be greater than or equal to zero"))
	}
	if sp.Pool.ResourceSliceCount <= 0 {
		errs = append(errs, field.Invalid(pp.Child("resourceSliceCount"), sp.Pool.ResourceSliceCount, "must be greater than zero"))
	}
	set := 0
	for _, b := range []bool{sp.NodeName != nil, sp.NodeSelector != nil, deref(sp.AllNodes), deref(sp.PerDeviceNodeSelection)} {
		if b {
			set++
		}
	}
	if set != 1 {
		errs = append(errs, field.Invalid(specPath, "", "exactly one of `nodeName`, `nodeSelector`, `allNodes`, `perDeviceNodeSelection` is required"))
	}
	if sp.NodeName != nil {
		errs = append(errs, dnsSubdomain(*sp.NodeName, specPath.Child("nodeName"))...)
	}
	dp := specPath.Child("devices")
	if len(sp.Devices) > maxResourceSliceDevices {
		errs = append(errs, field.TooMany(dp, len(sp.Devices), maxResourceSliceDevices))
	}
	seen := sets.New[string]()
	for i, d := range sp.Devices {
		errs = append(errs, dnsLabel(d.Name, dp.Index(i).Child("name"))...)
		if seen.Has(d.Name) {
			errs = append(errs, field.Duplicate(dp.Index(i).Child("name"), d.Name))
		}
		seen.Insert(d.Name)
	}
	if o, ok := old.(*resourcev1.ResourceSlice); ok {
		errs = append(errs, immutable(o.Spec.Driver != sp.Driver, specPath.Child("driver"), sp.Driver)...)
	}
	return errs
}

var deviceTaintEffects = sets.New(resourcev1.DeviceTaintEffectNoSchedule, resourcev1.DeviceTaintEffectNoExecute, resourcev1.DeviceTaintEffectNone)

func deviceTaintRules() *resource {
	return &resource{
		gvk:    resourcev1.SchemeGroupVersion.WithKind("DeviceTaintRule"),
		plural: "devicetaintrules", singular: "devicetaintrule",
		newObj:    func() runtime.Object { return &resourcev1.DeviceTaintRule{} },
		validName: apivalidation.NameIsDNSSubdomain,
		hasSpec:   true, status: true,
		prepare: noPrepare,
		validate: func(obj, _ runtime.Object) field.ErrorList {
			taint := obj.(*resourcev1.DeviceTaintRule).Spec.Taint
			tp := specPath.Child("taint")
			errs := qualifiedName(taint.Key, tp.Child("key"))
			if !deviceTaintEffects.Has(taint.Effect) {
				errs = append(errs, field.NotSupported(tp.Child("effect"), taint.Effect, sets.List(deviceTaintEffects)))
			}
			return errs
		},
		cells: func(runtime.Object) []any { return []any{} },
	}
}
