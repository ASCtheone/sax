package apiserver

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/asc/sax/kube/internal/store"
)

// The built-in StorageClass: volumes in a directory on the node the
// claim's first pod runs on, as k3s's local-path.
const (
	LocalPathClass       = "local-path"
	LocalPathProvisioner = "k.sax.dev/local-path"
	// DefaultLocalPath is where its volumes' directories go, unless the
	// class's "path" parameter says.
	DefaultLocalPath = "/var/lib/sax/k/storage"
	// defaultClassAnnotation marks the class claims without one get.
	defaultClassAnnotation = "storageclass.kubernetes.io/is-default-class"
)

var accessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce, corev1.ReadOnlyMany, corev1.ReadWriteMany, corev1.ReadWriteOncePod}

func storageClasses() *resource {
	return &resource{
		gvk:    storagev1.SchemeGroupVersion.WithKind("StorageClass"),
		plural: "storageclasses", singular: "storageclass", shortNames: []string{"sc"},
		newObj:    func() runtime.Object { return &storagev1.StorageClass{} },
		validName: apivalidation.NameIsDNSSubdomain,
		prepare: func(obj, _ runtime.Object) {
			sc := obj.(*storagev1.StorageClass)
			if sc.ReclaimPolicy == nil {
				p := corev1.PersistentVolumeReclaimDelete
				sc.ReclaimPolicy = &p
			}
			if sc.VolumeBindingMode == nil {
				m := storagev1.VolumeBindingImmediate
				sc.VolumeBindingMode = &m
			}
		},
		validate: func(obj, old runtime.Object) field.ErrorList {
			sc := obj.(*storagev1.StorageClass)
			var errs field.ErrorList
			if sc.Provisioner == "" {
				errs = append(errs, field.Required(field.NewPath("provisioner"), ""))
			} else if msgs := validation.IsQualifiedName(strings.ToLower(sc.Provisioner)); len(msgs) > 0 {
				errs = append(errs, field.Invalid(field.NewPath("provisioner"), sc.Provisioner, strings.Join(msgs, "; ")))
			}
			if p := *sc.ReclaimPolicy; p != corev1.PersistentVolumeReclaimDelete && p != corev1.PersistentVolumeReclaimRetain {
				errs = append(errs, field.NotSupported(field.NewPath("reclaimPolicy"), p,
					[]corev1.PersistentVolumeReclaimPolicy{corev1.PersistentVolumeReclaimDelete, corev1.PersistentVolumeReclaimRetain}))
			}
			if m := *sc.VolumeBindingMode; m != storagev1.VolumeBindingImmediate && m != storagev1.VolumeBindingWaitForFirstConsumer {
				errs = append(errs, field.NotSupported(field.NewPath("volumeBindingMode"), m,
					[]storagev1.VolumeBindingMode{storagev1.VolumeBindingImmediate, storagev1.VolumeBindingWaitForFirstConsumer}))
			}
			if o, ok := old.(*storagev1.StorageClass); ok {
				if o.Provisioner != sc.Provisioner || !apiequality.Semantic.DeepEqual(o.Parameters, sc.Parameters) ||
					!apiequality.Semantic.DeepEqual(o.ReclaimPolicy, sc.ReclaimPolicy) || !apiequality.Semantic.DeepEqual(o.VolumeBindingMode, sc.VolumeBindingMode) {
					errs = append(errs, field.Forbidden(field.NewPath("spec"), "updates to provisioner, parameters, reclaimPolicy and volumeBindingMode are forbidden"))
				}
			}
			return errs
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Provisioner", Type: "string", Description: "What makes its volumes."},
			{Name: "ReclaimPolicy", Type: "string", Description: "What happens to a volume its claim lets go."},
			{Name: "VolumeBindingMode", Type: "string", Description: "When claims are bound."},
			{Name: "AllowVolumeExpansion", Type: "boolean", Description: "Whether claims can grow."},
		},
		cells: func(obj runtime.Object) []any {
			sc := obj.(*storagev1.StorageClass)
			return []any{sc.Provisioner, string(*sc.ReclaimPolicy), string(*sc.VolumeBindingMode), sc.AllowVolumeExpansion != nil && *sc.AllowVolumeExpansion}
		},
	}
}

// EnsureStorageClass creates the built-in local-path class, the default,
// unless it is there.
func (s *Server) EnsureStorageClass() error {
	res := s.byGV[storagev1.SchemeGroupVersion]["storageclasses"]
	del, wait := corev1.PersistentVolumeReclaimDelete, storagev1.VolumeBindingWaitForFirstConsumer
	sc := &storagev1.StorageClass{
		ObjectMeta: metav1.ObjectMeta{Name: LocalPathClass, UID: uuid.NewUUID(), CreationTimestamp: metav1.NewTime(s.now().Truncate(1e9)),
			Annotations: map[string]string{defaultClassAnnotation: "true"}},
		Provisioner: LocalPathProvisioner, ReclaimPolicy: &del, VolumeBindingMode: &wait,
	}
	sc.GetObjectKind().SetGroupVersionKind(res.gvk)
	data, err := encodeStored(sc)
	if err != nil {
		return err
	}
	if _, err := s.st.Create(res.key("", sc.Name), data); err != nil && !errors.Is(err, store.ErrExists) {
		return fmt.Errorf("create storage class %s: %w", sc.Name, err)
	}
	return nil
}

func persistentVolumes() *resource {
	return &resource{
		gvk:    corev1.SchemeGroupVersion.WithKind("PersistentVolume"),
		plural: "persistentvolumes", singular: "persistentvolume", shortNames: []string{"pv"},
		newObj:    func() runtime.Object { return &corev1.PersistentVolume{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true, hasSpec: true,
		prepare: func(obj, _ runtime.Object) {
			pv := obj.(*corev1.PersistentVolume)
			if pv.Spec.PersistentVolumeReclaimPolicy == "" {
				pv.Spec.PersistentVolumeReclaimPolicy = corev1.PersistentVolumeReclaimRetain
			}
			if pv.Spec.VolumeMode == nil {
				m := corev1.PersistentVolumeFilesystem
				pv.Spec.VolumeMode = &m
			}
			if pv.Status.Phase == "" {
				pv.Status.Phase = corev1.VolumePending
			}
		},
		validate: func(obj, old runtime.Object) field.ErrorList {
			pv := obj.(*corev1.PersistentVolume)
			errs := validatePV(&pv.Spec, field.NewPath("spec"))
			if o, ok := old.(*corev1.PersistentVolume); ok && !apiequality.Semantic.DeepEqual(o.Spec.PersistentVolumeSource, pv.Spec.PersistentVolumeSource) {
				errs = append(errs, field.Forbidden(field.NewPath("spec", "persistentvolumesource"), "spec.persistentvolumesource is forbidden to update"))
			}
			return errs
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Capacity", Type: "string", Description: "Its size."},
			{Name: "Access Modes", Type: "string", Description: "How it can be mounted."},
			{Name: "Reclaim Policy", Type: "string", Description: "What happens when its claim lets it go."},
			{Name: "Status", Type: "string", Description: "Its phase."},
			{Name: "Claim", Type: "string", Description: "The claim bound to it."},
			{Name: "StorageClass", Type: "string", Description: "Its class."},
			{Name: "VolumeAttributesClass", Type: "string", Description: "Its attributes class."},
			{Name: "Reason", Type: "string", Description: "Why it is in its phase."},
		},
		cells: func(obj runtime.Object) []any {
			pv := obj.(*corev1.PersistentVolume)
			claim := ""
			if r := pv.Spec.ClaimRef; r != nil {
				claim = r.Namespace + "/" + r.Name
			}
			capacity := pv.Spec.Capacity[corev1.ResourceStorage]
			return []any{capacity.String(), modesString(pv.Spec.AccessModes), string(pv.Spec.PersistentVolumeReclaimPolicy), string(pv.Status.Phase),
				claim, pv.Spec.StorageClassName, "<unset>", pv.Status.Reason}
		},
	}
}

func validatePV(s *corev1.PersistentVolumeSpec, spec *field.Path) field.ErrorList {
	var errs field.ErrorList
	if q, ok := s.Capacity[corev1.ResourceStorage]; !ok {
		errs = append(errs, field.Required(spec.Child("capacity", "storage"), ""))
	} else if q.Sign() <= 0 {
		errs = append(errs, field.Invalid(spec.Child("capacity", "storage"), q.String(), "must be greater than zero"))
	}
	errs = append(errs, validateModes(s.AccessModes, spec.Child("accessModes"))...)
	switch {
	case s.HostPath != nil:
		if !strings.HasPrefix(s.HostPath.Path, "/") {
			errs = append(errs, field.Invalid(spec.Child("hostPath", "path"), s.HostPath.Path, "must be an absolute path"))
		}
	case s.Local != nil:
		if !strings.HasPrefix(s.Local.Path, "/") {
			errs = append(errs, field.Invalid(spec.Child("local", "path"), s.Local.Path, "must be an absolute path"))
		}
		if s.NodeAffinity == nil || s.NodeAffinity.Required == nil {
			errs = append(errs, field.Required(spec.Child("nodeAffinity"), "Local volume requires node affinity"))
		}
	case s.CSI != nil:
		errs = append(errs, validateCSISource(s.CSI, spec.Child("csi"))...)
	default:
		errs = append(errs, field.Forbidden(spec, "only hostPath, local and csi volumes are supported yet"))
	}
	if pvSources(s) > 1 {
		errs = append(errs, field.Forbidden(spec, "may not specify more than 1 volume type"))
	}
	switch p := s.PersistentVolumeReclaimPolicy; p {
	case corev1.PersistentVolumeReclaimRetain, corev1.PersistentVolumeReclaimDelete:
	default:
		errs = append(errs, field.NotSupported(spec.Child("persistentVolumeReclaimPolicy"), p,
			[]corev1.PersistentVolumeReclaimPolicy{corev1.PersistentVolumeReclaimRetain, corev1.PersistentVolumeReclaimDelete}))
	}
	if m := *s.VolumeMode; m != corev1.PersistentVolumeFilesystem {
		errs = append(errs, field.NotSupported(spec.Child("volumeMode"), m, []corev1.PersistentVolumeMode{corev1.PersistentVolumeFilesystem}))
	}
	return errs
}

// pvSources is how many of the sources sax k knows a volume has.
func pvSources(s *corev1.PersistentVolumeSpec) int {
	n := 0
	for _, set := range []bool{s.HostPath != nil, s.Local != nil, s.CSI != nil} {
		if set {
			n++
		}
	}
	return n
}

// validateCSISource checks a CSI volume as Kubernetes does: a driver
// name (a DNS-1123 subdomain of at most 63 characters) and a handle.
// sax k mounts no CSI volume itself; a driver's node plugin would.
func validateCSISource(c *corev1.CSIPersistentVolumeSource, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	switch d := c.Driver; {
	case d == "":
		errs = append(errs, field.Required(p.Child("driver"), ""))
	case len(d) > 63:
		errs = append(errs, field.TooLong(p.Child("driver"), d, 63))
	default:
		for _, msg := range validation.IsDNS1123Subdomain(strings.ToLower(d)) {
			errs = append(errs, field.Invalid(p.Child("driver"), d, msg))
		}
	}
	if c.VolumeHandle == "" {
		errs = append(errs, field.Required(p.Child("volumeHandle"), ""))
	}
	return errs
}

func validateModes(modes []corev1.PersistentVolumeAccessMode, path *field.Path) field.ErrorList {
	if len(modes) == 0 {
		return field.ErrorList{field.Required(path, "at least 1 access mode is required")}
	}
	var errs field.ErrorList
	for i, m := range modes {
		if !slices.Contains(accessModes, m) {
			errs = append(errs, field.NotSupported(path.Index(i), m, accessModes))
		}
	}
	if slices.Contains(modes, corev1.ReadWriteOncePod) && len(modes) > 1 {
		errs = append(errs, field.Forbidden(path, "may not use ReadWriteOncePod with other access modes"))
	}
	return errs
}

// modesString is kubectl's short form of access modes: RWO,ROX.
func modesString(modes []corev1.PersistentVolumeAccessMode) string {
	short := map[corev1.PersistentVolumeAccessMode]string{corev1.ReadWriteOnce: "RWO", corev1.ReadOnlyMany: "ROX",
		corev1.ReadWriteMany: "RWX", corev1.ReadWriteOncePod: "RWOP"}
	var out []string
	for _, m := range accessModes {
		if slices.Contains(modes, m) {
			out = append(out, short[m])
		}
	}
	return strings.Join(out, ",")
}

func persistentVolumeClaims() *resource {
	return &resource{
		gvk:    corev1.SchemeGroupVersion.WithKind("PersistentVolumeClaim"),
		plural: "persistentvolumeclaims", singular: "persistentvolumeclaim", namespaced: true, shortNames: []string{"pvc"},
		newObj:    func() runtime.Object { return &corev1.PersistentVolumeClaim{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true, hasSpec: true,
		prepare: func(obj, _ runtime.Object) {
			c := obj.(*corev1.PersistentVolumeClaim)
			if c.Spec.VolumeMode == nil {
				m := corev1.PersistentVolumeFilesystem
				c.Spec.VolumeMode = &m
			}
			if c.Status.Phase == "" {
				c.Status.Phase = corev1.ClaimPending
			}
		},
		admit: func(s *Server, obj, old runtime.Object) error {
			c := obj.(*corev1.PersistentVolumeClaim)
			if old == nil && c.Spec.StorageClassName == nil {
				return s.defaultClass(c)
			}
			return nil
		},
		validate: func(obj, old runtime.Object) field.ErrorList {
			c := obj.(*corev1.PersistentVolumeClaim)
			errs := ValidateClaimSpec(&c.Spec, field.NewPath("spec"))
			if o, ok := old.(*corev1.PersistentVolumeClaim); ok {
				errs = append(errs, validateClaimUpdate(&c.Spec, &o.Spec)...)
			}
			return errs
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Status", Type: "string", Description: "Its phase."},
			{Name: "Volume", Type: "string", Description: "The volume bound to it."},
			{Name: "Capacity", Type: "string", Description: "Its volume's size."},
			{Name: "Access Modes", Type: "string", Description: "How its volume can be mounted."},
			{Name: "StorageClass", Type: "string", Description: "Its class."},
			{Name: "VolumeAttributesClass", Type: "string", Description: "Its attributes class."},
		},
		cells: func(obj runtime.Object) []any {
			c := obj.(*corev1.PersistentVolumeClaim)
			class := ""
			if c.Spec.StorageClassName != nil {
				class = *c.Spec.StorageClassName
			}
			capacity := ""
			if q, ok := c.Status.Capacity[corev1.ResourceStorage]; ok {
				capacity = q.String()
			}
			return []any{string(c.Status.Phase), c.Spec.VolumeName, capacity, modesString(c.Status.AccessModes), class, "<unset>"}
		},
	}
}

// ValidateClaimSpec checks a claim's spec, a PersistentVolumeClaim's or
// a StatefulSet's volumeClaimTemplate's.
func ValidateClaimSpec(s *corev1.PersistentVolumeClaimSpec, spec *field.Path) field.ErrorList {
	errs := validateModes(s.AccessModes, spec.Child("accessModes"))
	if q, ok := s.Resources.Requests[corev1.ResourceStorage]; !ok {
		errs = append(errs, field.Required(spec.Child("resources", "requests", "storage"), ""))
	} else if q.Sign() <= 0 {
		errs = append(errs, field.Invalid(spec.Child("resources", "requests", "storage"), q.String(), "must be greater than zero"))
	}
	if s.Selector != nil {
		if _, err := metav1.LabelSelectorAsSelector(s.Selector); err != nil {
			errs = append(errs, field.Invalid(spec.Child("selector"), s.Selector, err.Error()))
		}
	}
	if m := s.VolumeMode; m != nil && *m != corev1.PersistentVolumeFilesystem {
		errs = append(errs, field.NotSupported(spec.Child("volumeMode"), *m, []corev1.PersistentVolumeMode{corev1.PersistentVolumeFilesystem}))
	}
	if s.DataSource != nil || s.DataSourceRef != nil {
		errs = append(errs, field.Forbidden(spec.Child("dataSource"), "data sources are not supported yet"))
	}
	return errs
}

// validateClaimUpdate: a claim's spec is fixed but for its volume (set
// once, by the binder) and a class it gets later; it can't grow yet.
func validateClaimUpdate(s, old *corev1.PersistentVolumeClaimSpec) field.ErrorList {
	a, b := s.DeepCopy(), old.DeepCopy()
	if b.VolumeName == "" {
		a.VolumeName = ""
	}
	if b.StorageClassName == nil {
		a.StorageClassName = nil
	}
	if !apiequality.Semantic.DeepEqual(a, b) {
		return field.ErrorList{field.Forbidden(field.NewPath("spec"), "spec is immutable after creation except volumeName, and a storageClassName it had none of")}
	}
	return nil
}

// defaultClass gives a claim without a class the default one, if there
// is one, as Kubernetes' DefaultStorageClass admission does.
func (s *Server) defaultClass(c *corev1.PersistentVolumeClaim) error {
	res := s.byGV[storagev1.SchemeGroupVersion]["storageclasses"]
	page, err := s.st.List(res.prefix(""), store.ListOptions{})
	if err != nil {
		return apierrors.NewInternalError(err)
	}
	var newest *storagev1.StorageClass
	for _, kv := range page.Items {
		obj, err := res.decodeStored(kv)
		if err != nil {
			return apierrors.NewInternalError(err)
		}
		sc := obj.(*storagev1.StorageClass)
		if sc.Annotations[defaultClassAnnotation] == "true" && (newest == nil || sc.CreationTimestamp.After(newest.CreationTimestamp.Time)) {
			newest = sc
		}
	}
	if newest != nil {
		name := newest.Name
		c.Spec.StorageClassName = &name
	}
	return nil
}
