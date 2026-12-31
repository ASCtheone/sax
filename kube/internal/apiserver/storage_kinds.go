package apiserver

import (
	"strings"

	storagev1 "k8s.io/api/storage/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// The storage.k8s.io/v1 kinds CSI drivers and the attach-detach
// controller use, stored as Kubernetes stores them (sax k's own volumes
// need none of them).
func init() {
	register(volumeAttachments)
	register(csiDrivers)
	register(csiNodes)
	register(csiStorageCapacities)
	register(volumeAttributesClasses)
}

var specPath = field.NewPath("spec")

func volumeAttachments() *resource {
	return &resource{
		gvk:    storagev1.SchemeGroupVersion.WithKind("VolumeAttachment"),
		plural: "volumeattachments", singular: "volumeattachment",
		newObj:    func() runtime.Object { return &storagev1.VolumeAttachment{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true,
		prepare:   noPrepare,
		validate:  validateVolumeAttachment,
		columns: []metav1.TableColumnDefinition{
			{Name: "Attacher", Type: "string", Description: "The volume's attacher (its CSI driver)."},
			{Name: "PV", Type: "string", Description: "The persistent volume attached."},
			{Name: "Node", Type: "string", Description: "The node it is attached to."},
			{Name: "Attached", Type: "boolean", Description: "Whether it is attached."},
		},
		cells: func(obj runtime.Object) []any {
			va := obj.(*storagev1.VolumeAttachment)
			pv := ""
			if va.Spec.Source.PersistentVolumeName != nil {
				pv = *va.Spec.Source.PersistentVolumeName
			}
			return []any{va.Spec.Attacher, pv, va.Spec.NodeName, va.Status.Attached}
		},
	}
}

func validateVolumeAttachment(obj, old runtime.Object) field.ErrorList {
	va := obj.(*storagev1.VolumeAttachment)
	errs := csiDriverName(va.Spec.Attacher, specPath.Child("attacher"))
	errs = append(errs, dnsSubdomain(va.Spec.NodeName, specPath.Child("nodeName"))...)
	src := specPath.Child("source")
	switch pv, inline := va.Spec.Source.PersistentVolumeName, va.Spec.Source.InlineVolumeSpec; {
	case pv == nil && inline == nil, pv != nil && inline != nil:
		errs = append(errs, field.Required(src, "must specify exactly one of inlineVolumeSpec and persistentVolumeName"))
	case pv != nil && *pv == "":
		errs = append(errs, field.Required(src.Child("persistentVolumeName"), "must specify non empty persistentVolumeName"))
	}
	for k := range va.Status.AttachmentMetadata {
		errs = append(errs, qualifiedNameOrEmpty(k, field.NewPath("status", "attachmentMetadata").Key(k))...)
	}
	if o, ok := old.(*storagev1.VolumeAttachment); ok {
		errs = append(errs, immutable(!apiequality.Semantic.DeepEqual(o.Spec, va.Spec), specPath, "")...)
	}
	return errs
}

// qualifiedNameOrEmpty checks a map key that need not be set.
func qualifiedNameOrEmpty(v string, p *field.Path) field.ErrorList {
	if v == "" {
		return nil
	}
	return qualifiedName(v, p)
}

// csiDriverModes are a CSI driver's volume lifecycle modes.
var csiDriverModes = sets.New(storagev1.VolumeLifecyclePersistent, storagev1.VolumeLifecycleEphemeral)

var fsGroupPolicies = sets.New(storagev1.ReadWriteOnceWithFSTypeFSGroupPolicy, storagev1.FileFSGroupPolicy, storagev1.NoneFSGroupPolicy)

func csiDrivers() *resource {
	return &resource{
		gvk:    storagev1.SchemeGroupVersion.WithKind("CSIDriver"),
		plural: "csidrivers", singular: "csidriver",
		newObj:    func() runtime.Object { return &storagev1.CSIDriver{} },
		validName: func(name string, _ bool) []string { return errorStrings(csiDriverName(name, field.NewPath("name"))) },
		prepare:   func(obj, _ runtime.Object) { defaultCSIDriver(&obj.(*storagev1.CSIDriver).Spec) },
		validate:  validateCSIDriver,
		columns: []metav1.TableColumnDefinition{
			{Name: "AttachRequired", Type: "boolean", Description: "Whether its volumes are attached."},
			{Name: "PodInfoOnMount", Type: "boolean", Description: "Whether the pod's information is passed on mount."},
			{Name: "StorageCapacity", Type: "boolean", Description: "Whether the scheduler checks capacity."},
			{Name: "TokenRequests", Type: "string", Description: "The token audiences it asks for."},
			{Name: "RequiresRepublish", Type: "boolean", Description: "Whether volumes are mounted again periodically."},
			{Name: "Modes", Type: "string", Description: "The volume lifecycle modes."},
		},
		cells: func(obj runtime.Object) []any {
			sp := obj.(*storagev1.CSIDriver).Spec
			var auds, modes []string
			for _, t := range sp.TokenRequests {
				auds = append(auds, t.Audience)
			}
			for _, m := range sp.VolumeLifecycleModes {
				modes = append(modes, string(m))
			}
			return []any{deref(sp.AttachRequired), deref(sp.PodInfoOnMount), deref(sp.StorageCapacity),
				orNone(strings.Join(auds, ",")), deref(sp.RequiresRepublish), orNone(strings.Join(modes, ","))}
		},
	}
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func errorStrings(errs field.ErrorList) []string {
	var out []string
	for _, e := range errs {
		out = append(out, e.Detail)
		if e.Detail == "" {
			out[len(out)-1] = e.Error()
		}
	}
	return out
}

// defaultCSIDriver sets what Kubernetes defaults.
func defaultCSIDriver(sp *storagev1.CSIDriverSpec) {
	t, f := true, false
	for _, b := range []**bool{&sp.PodInfoOnMount, &sp.StorageCapacity, &sp.RequiresRepublish, &sp.SELinuxMount} {
		if *b == nil {
			*b = &f
		}
	}
	if sp.AttachRequired == nil {
		sp.AttachRequired = &t
	}
	if len(sp.VolumeLifecycleModes) == 0 {
		sp.VolumeLifecycleModes = []storagev1.VolumeLifecycleMode{storagev1.VolumeLifecyclePersistent}
	}
	if sp.FSGroupPolicy == nil {
		p := storagev1.ReadWriteOnceWithFSTypeFSGroupPolicy
		sp.FSGroupPolicy = &p
	}
}

func validateCSIDriver(obj, old runtime.Object) field.ErrorList {
	sp := obj.(*storagev1.CSIDriver).Spec
	var errs field.ErrorList
	for i, m := range sp.VolumeLifecycleModes {
		if !csiDriverModes.Has(m) {
			errs = append(errs, field.NotSupported(specPath.Child("volumeLifecycleModes").Index(i), m, sets.List(csiDriverModes)))
		}
	}
	if sp.FSGroupPolicy != nil && !fsGroupPolicies.Has(*sp.FSGroupPolicy) {
		errs = append(errs, field.NotSupported(specPath.Child("fsGroupPolicy"), *sp.FSGroupPolicy, sets.List(fsGroupPolicies)))
	}
	auds := sets.New[string]()
	for i, t := range sp.TokenRequests {
		p := specPath.Child("tokenRequests").Index(i)
		if auds.Has(t.Audience) {
			errs = append(errs, field.Duplicate(p.Child("audience"), t.Audience))
		}
		auds.Insert(t.Audience)
		if e := t.ExpirationSeconds; e != nil && (*e < 600 || *e > 1<<32) {
			errs = append(errs, field.Invalid(p.Child("expirationSeconds"), *e, "may not be less than 10 minutes or longer than 2^32 seconds"))
		}
	}
	if n := sp.NodeAllocatableUpdatePeriodSeconds; n != nil && *n < 10 {
		errs = append(errs, field.Invalid(specPath.Child("nodeAllocatableUpdatePeriodSeconds"), *n, "must be greater than or equal to 10 seconds"))
	}
	if o, ok := old.(*storagev1.CSIDriver); ok {
		errs = append(errs, immutable(!apiequality.Semantic.DeepEqual(o.Spec.AttachRequired, sp.AttachRequired), specPath.Child("attachRequired"), deref(sp.AttachRequired))...)
	}
	return errs
}

func csiNodes() *resource {
	return &resource{
		gvk:    storagev1.SchemeGroupVersion.WithKind("CSINode"),
		plural: "csinodes", singular: "csinode",
		newObj:    func() runtime.Object { return &storagev1.CSINode{} },
		validName: apivalidation.NameIsDNSSubdomain,
		prepare:   noPrepare,
		validate:  validateCSINode,
		columns:   []metav1.TableColumnDefinition{{Name: "Drivers", Type: "integer", Description: "The number of CSI drivers on the node."}},
		cells:     func(obj runtime.Object) []any { return []any{int64(len(obj.(*storagev1.CSINode).Spec.Drivers))} },
	}
}

func validateCSINode(obj, old runtime.Object) field.ErrorList {
	n := obj.(*storagev1.CSINode)
	var errs field.ErrorList
	seen := sets.New[string]()
	for i, d := range n.Spec.Drivers {
		p := specPath.Child("drivers").Index(i)
		errs = append(errs, csiDriverName(d.Name, p.Child("name"))...)
		if seen.Has(d.Name) {
			errs = append(errs, field.Duplicate(p.Child("name"), d.Name))
		}
		seen.Insert(d.Name)
		errs = append(errs, required(d.NodeID, p.Child("nodeID"))...)
		if len(d.NodeID) > 192 {
			errs = append(errs, field.TooLong(p.Child("nodeID"), d.NodeID, 192))
		}
		if a := d.Allocatable; a != nil && a.Count != nil && *a.Count < 0 {
			errs = append(errs, field.Invalid(p.Child("allocatable", "count"), *a.Count, "must be greater than or equal to 0"))
		}
	}
	if o, ok := old.(*storagev1.CSINode); ok {
		// a driver's nodeID and topology keys can't change
		was := map[string]storagev1.CSINodeDriver{}
		for _, d := range o.Spec.Drivers {
			was[d.Name] = d
		}
		for i, d := range n.Spec.Drivers {
			if w, ok := was[d.Name]; ok && (w.NodeID != d.NodeID || !apiequality.Semantic.DeepEqual(w.TopologyKeys, d.TopologyKeys)) {
				errs = append(errs, field.Invalid(specPath.Child("drivers").Index(i), d.Name, "field is immutable"))
			}
		}
	}
	return errs
}

func csiStorageCapacities() *resource {
	return &resource{
		gvk:    storagev1.SchemeGroupVersion.WithKind("CSIStorageCapacity"),
		plural: "csistoragecapacities", singular: "csistoragecapacity", namespaced: true,
		newObj:    func() runtime.Object { return &storagev1.CSIStorageCapacity{} },
		validName: apivalidation.NameIsDNSSubdomain,
		prepare:   noPrepare,
		validate:  validateCSIStorageCapacity,
		columns: []metav1.TableColumnDefinition{
			{Name: "StorageClassName", Type: "string", Description: "The storage class it is for."},
			{Name: "Capacity", Type: "string", Description: "The capacity available."},
		},
		cells: func(obj runtime.Object) []any {
			c := obj.(*storagev1.CSIStorageCapacity)
			capacity := "<unset>"
			if c.Capacity != nil {
				capacity = c.Capacity.String()
			}
			return []any{c.StorageClassName, capacity}
		},
	}
}

func validateCSIStorageCapacity(obj, old runtime.Object) field.ErrorList {
	c := obj.(*storagev1.CSIStorageCapacity)
	errs := dnsSubdomain(c.StorageClassName, field.NewPath("storageClassName"))
	errs = append(errs, labelSelector(c.NodeTopology, field.NewPath("nodeTopology"))...)
	errs = append(errs, nonNegativeQuantity(c.Capacity, field.NewPath("capacity"))...)
	errs = append(errs, nonNegativeQuantity(c.MaximumVolumeSize, field.NewPath("maximumVolumeSize"))...)
	if o, ok := old.(*storagev1.CSIStorageCapacity); ok {
		errs = append(errs, immutable(o.StorageClassName != c.StorageClassName, field.NewPath("storageClassName"), c.StorageClassName)...)
		errs = append(errs, immutable(!apiequality.Semantic.DeepEqual(o.NodeTopology, c.NodeTopology), field.NewPath("nodeTopology"), "")...)
	}
	return errs
}

func volumeAttributesClasses() *resource {
	return &resource{
		gvk:    storagev1.SchemeGroupVersion.WithKind("VolumeAttributesClass"),
		plural: "volumeattributesclasses", singular: "volumeattributesclass", shortNames: []string{"vac"},
		newObj:    func() runtime.Object { return &storagev1.VolumeAttributesClass{} },
		validName: apivalidation.NameIsDNSSubdomain,
		prepare:   noPrepare,
		validate: func(obj, old runtime.Object) field.ErrorList {
			c := obj.(*storagev1.VolumeAttributesClass)
			errs := csiDriverName(c.DriverName, field.NewPath("driverName"))
			if len(c.Parameters) == 0 {
				errs = append(errs, field.Required(field.NewPath("parameters"), "must contain at least one key/value pair"))
			}
			if o, ok := old.(*storagev1.VolumeAttributesClass); ok {
				errs = append(errs, immutable(o.DriverName != c.DriverName, field.NewPath("driverName"), c.DriverName)...)
				errs = append(errs, immutable(!apiequality.Semantic.DeepEqual(o.Parameters, c.Parameters), field.NewPath("parameters"), "")...)
			}
			return errs
		},
		columns: []metav1.TableColumnDefinition{{Name: "DriverName", Type: "string", Description: "The CSI driver its volumes use."}},
		cells:   func(obj runtime.Object) []any { return []any{obj.(*storagev1.VolumeAttributesClass).DriverName} },
	}
}
