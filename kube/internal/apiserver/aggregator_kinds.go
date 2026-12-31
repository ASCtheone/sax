package apiserver

import (
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	apiregistrationv1 "k8s.io/kube-aggregator/pkg/apis/apiregistration/v1"

	"github.com/asc/sax/kube/internal/store"
)

// APIServices (apiregistration.k8s.io/v1), as kube-apiserver's aggregator
// keeps them: a local one for every group version the server serves,
// built-in ("onstart") and from CRDs ("true"), kept as CRDs come and go.
// One backed by a Service is stored and validated, but sax k doesn't
// proxy to aggregated API servers yet: it says so in its status.
func init() {
	register(apiServices)
	registerInit(func(s *Server) error { return s.SyncAPIServices() })
}

// The automanaged label marks the APIServices the server keeps.
const (
	automanagedLabel    = "kube-aggregator.kubernetes.io/automanaged"
	automanagedOnStart  = "onstart"
	automanagedCRD      = "true"
	crdGroupPriority    = 1000
	crdVersionPriority  = 100
	otherGroupPriority  = 100
	reasonLocal         = "Local"
	reasonNotProxied    = "ServiceNotProxied"
	maxGroupPriority    = 20000
	maxVersionPriority  = 1000
	defaultServicePort  = 443
	notProxiedMessage   = "sax k doesn't proxy to aggregated API servers yet"
	localServiceMessage = "Local APIServices are always available"
)

// apiServicePriorities are kube-apiserver's, by group version: where
// kubectl lists a group, and which version it prefers.
var apiServicePriorities = map[schema.GroupVersion][2]int32{
	{Group: "", Version: "v1"}:                             {18000, 1},
	{Group: "apiregistration.k8s.io", Version: "v1"}:       {18000, 1},
	{Group: "apps", Version: "v1"}:                         {17800, 15},
	{Group: "events.k8s.io", Version: "v1"}:                {17750, 15},
	{Group: "authentication.k8s.io", Version: "v1"}:        {17700, 15},
	{Group: "authorization.k8s.io", Version: "v1"}:         {17600, 15},
	{Group: "autoscaling", Version: "v1"}:                  {17500, 15},
	{Group: "autoscaling", Version: "v2"}:                  {17500, 30},
	{Group: "batch", Version: "v1"}:                        {17400, 15},
	{Group: "certificates.k8s.io", Version: "v1"}:          {17300, 15},
	{Group: "networking.k8s.io", Version: "v1"}:            {17200, 15},
	{Group: "policy", Version: "v1"}:                       {17100, 15},
	{Group: "rbac.authorization.k8s.io", Version: "v1"}:    {17000, 15},
	{Group: "storage.k8s.io", Version: "v1"}:               {16800, 15},
	{Group: "apiextensions.k8s.io", Version: "v1"}:         {16700, 15},
	{Group: "admissionregistration.k8s.io", Version: "v1"}: {16700, 15},
	{Group: "scheduling.k8s.io", Version: "v1"}:            {16600, 15},
	{Group: "coordination.k8s.io", Version: "v1"}:          {16500, 15},
	{Group: "node.k8s.io", Version: "v1"}:                  {16300, 15},
	{Group: "discovery.k8s.io", Version: "v1"}:             {16200, 15},
	{Group: "resource.k8s.io", Version: "v1"}:              {16200, 21},
	{Group: "flowcontrol.apiserver.k8s.io", Version: "v1"}: {16100, 21},
	{Group: "storagemigration.k8s.io", Version: "v1"}:      {15800, 15},
}

func apiServiceName(gv schema.GroupVersion) string { return gv.Version + "." + gv.Group }

func apiServices() *resource {
	return &resource{
		gvk:    apiregistrationv1.SchemeGroupVersion.WithKind("APIService"),
		plural: "apiservices", singular: "apiservice", categories: []string{"api-extensions"},
		newObj:    func() runtime.Object { return &apiregistrationv1.APIService{} },
		validName: func(string, bool) []string { return nil }, // version.group, checked with the spec
		status:    true,
		prepare:   prepareAPIService,
		validate:  validateAPIService,
		columns: []metav1.TableColumnDefinition{
			{Name: "Service", Type: "string", Description: "The Service that serves it, or Local."},
			{Name: "Available", Type: "string", Description: "Whether it is available, and why not."},
		},
		cells: func(obj runtime.Object) []any {
			as := obj.(*apiregistrationv1.APIService)
			svc := reasonLocal
			if ref := as.Spec.Service; ref != nil {
				svc = ref.Namespace + "/" + ref.Name
			}
			avail := "Unknown"
			for _, c := range as.Status.Conditions {
				if c.Type == apiregistrationv1.Available {
					avail = string(c.Status)
					if c.Status != apiregistrationv1.ConditionTrue {
						avail += " (" + c.Reason + ")"
					}
				}
			}
			return []any{svc, avail}
		},
	}
}

// prepareAPIService defaults the port and sets the availability the
// server knows: a local one is available; on create, one behind a
// Service isn't, since sax k doesn't proxy (a controller may say
// otherwise through /status).
func prepareAPIService(obj, old runtime.Object) {
	as := obj.(*apiregistrationv1.APIService)
	if ref := as.Spec.Service; ref != nil && ref.Port == nil {
		p := int32(defaultServicePort)
		ref.Port = &p
	}
	cond := apiregistrationv1.APIServiceCondition{Type: apiregistrationv1.Available, Status: apiregistrationv1.ConditionTrue,
		Reason: reasonLocal, Message: localServiceMessage}
	switch {
	case as.Spec.Service != nil && old != nil:
		return
	case as.Spec.Service != nil:
		cond = apiregistrationv1.APIServiceCondition{Type: apiregistrationv1.Available, Status: apiregistrationv1.ConditionFalse,
			Reason: reasonNotProxied, Message: notProxiedMessage}
	}
	for _, c := range as.Status.Conditions {
		if c.Type == cond.Type && c.Status == cond.Status && c.Reason == cond.Reason {
			cond.LastTransitionTime = c.LastTransitionTime
		}
	}
	if cond.LastTransitionTime.IsZero() {
		cond.LastTransitionTime = metav1.Now().Rfc3339Copy()
	}
	as.Status.Conditions = []apiregistrationv1.APIServiceCondition{cond}
}

func validateAPIService(obj, _ runtime.Object) field.ErrorList {
	as := obj.(*apiregistrationv1.APIService)
	sp := as.Spec
	var errs field.ErrorList
	if want := sp.Version + "." + sp.Group; as.Name != want {
		errs = append(errs, field.Invalid(field.NewPath("metadata", "name"), as.Name, "must be `spec.version+\".\"+spec.group`: "+want))
	}
	errs = append(errs, dnsLabel(sp.Version, specPath.Child("version"))...)
	if sp.Group == "" && sp.Version != "v1" {
		errs = append(errs, field.Required(specPath.Child("group"), "only v1 may have an empty group and it better be legacy kube"))
	}
	if sp.Group != "" {
		errs = append(errs, dnsSubdomain(sp.Group, specPath.Child("group"))...)
	}
	if p := sp.GroupPriorityMinimum; p <= 0 || p > maxGroupPriority {
		errs = append(errs, field.Invalid(specPath.Child("groupPriorityMinimum"), p, "must be positive and less than 20000"))
	}
	if p := sp.VersionPriority; p <= 0 || p > maxVersionPriority {
		errs = append(errs, field.Invalid(specPath.Child("versionPriority"), p, "must be positive and less than 1000"))
	}
	if ref := sp.Service; ref == nil {
		if len(sp.CABundle) > 0 || sp.InsecureSkipTLSVerify {
			errs = append(errs, field.Forbidden(specPath, "a local APIService may not have caBundle or insecureSkipTLSVerify"))
		}
	} else {
		sp2 := specPath.Child("service")
		errs = append(errs, dnsLabel(ref.Namespace, sp2.Child("namespace"))...)
		errs = append(errs, dnsLabel(ref.Name, sp2.Child("name"))...)
		if ref.Port != nil {
			for _, msg := range validation.IsValidPortNum(int(*ref.Port)) {
				errs = append(errs, field.Invalid(sp2.Child("port"), *ref.Port, msg))
			}
		}
		if sp.InsecureSkipTLSVerify && len(sp.CABundle) > 0 {
			errs = append(errs, field.Invalid(specPath.Child("insecureSkipTLSVerify"), true, "may not be true if caBundle is present"))
		}
	}
	return errs
}

// localAPIServices are the APIServices the server should have: one for
// each group version it serves, built-in and from CRDs.
func (s *Server) localAPIServices() map[string]*apiregistrationv1.APIService {
	out := map[string]*apiregistrationv1.APIService{}
	add := func(gv schema.GroupVersion, managed string, prio [2]int32) {
		out[apiServiceName(gv)] = &apiregistrationv1.APIService{
			ObjectMeta: metav1.ObjectMeta{Name: apiServiceName(gv), Labels: map[string]string{automanagedLabel: managed}},
			Spec:       apiregistrationv1.APIServiceSpec{Group: gv.Group, Version: gv.Version, GroupPriorityMinimum: prio[0], VersionPriority: prio[1]},
		}
	}
	for _, gv := range append([]schema.GroupVersion{corev1.SchemeGroupVersion}, s.groupVersions...) {
		prio, ok := apiServicePriorities[gv]
		if !ok {
			prio = [2]int32{otherGroupPriority, otherGroupPriority}
		}
		add(gv, automanagedOnStart, prio)
	}
	for _, gv := range s.custom.groupVersions() {
		if _, ok := out[apiServiceName(gv)]; !ok {
			add(gv, automanagedCRD, [2]int32{crdGroupPriority, crdVersionPriority})
		}
	}
	return out
}

// SyncAPIServices creates the local APIServices the server lacks, and
// deletes the automanaged ones for group versions it no longer serves
// (a deleted CRD's). Only the leader writes, with several servers.
func (s *Server) SyncAPIServices() error {
	if s.follower() {
		return nil
	}
	res := s.byGV[apiregistrationv1.SchemeGroupVersion]["apiservices"]
	want := s.localAPIServices()
	page, err := s.collect(target{res: res}, selector{labels: labels.Everything(), fields: fields.Everything(), res: res}, 0, "", 0)
	if err != nil {
		return err
	}
	for _, obj := range page.items {
		m, _ := meta.Accessor(obj)
		if _, ok := want[m.GetName()]; ok {
			delete(want, m.GetName())
			continue
		}
		if m.GetLabels()[automanagedLabel] == "" {
			continue // an admin's
		}
		if _, err := s.st.Delete(res.key("", m.GetName()), 0); err != nil && !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("delete APIService %s: %w", m.GetName(), err)
		}
	}
	objs := make([]runtime.Object, 0, len(want))
	for _, as := range want {
		objs = append(objs, as)
	}
	return s.ensureObjects(res, objs...)
}

// syncAPIServicesLogged keeps the APIServices after a CRD change.
func (s *Server) syncAPIServicesLogged(logf func(string, ...any)) {
	if err := s.SyncAPIServices(); err != nil && !apierrors.IsAlreadyExists(err) {
		logf("APIServices: %v", err)
	}
}

// apiServicePriority is gv's priorities for discovery's order: its
// APIService's, else kube-apiserver's, else a CRD's.
func apiServicePriority(gv schema.GroupVersion, custom bool) (group, version int32) {
	if p, ok := apiServicePriorities[gv]; ok && !custom {
		return p[0], p[1]
	}
	if custom {
		return crdGroupPriority, crdVersionPriority
	}
	return otherGroupPriority, otherGroupPriority
}
