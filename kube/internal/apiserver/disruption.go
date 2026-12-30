package apiserver

import (
	"encoding/json"
	"fmt"
	"net/http"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/asc/sax/kube/internal/store"
)

// maxDisruptedPods is how many evictions a budget records at once, as in
// Kubernetes: more, and evictions wait for the controller to catch up.
const maxDisruptedPods = 2000

func podDisruptionBudgets() *resource {
	return &resource{
		gvk:    policyv1.SchemeGroupVersion.WithKind("PodDisruptionBudget"),
		plural: "poddisruptionbudgets", singular: "poddisruptionbudget", namespaced: true, shortNames: []string{"pdb"},
		newObj:    func() runtime.Object { return &policyv1.PodDisruptionBudget{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true, hasSpec: true,
		prepare: func(runtime.Object, runtime.Object) {},
		validate: func(obj, _ runtime.Object) field.ErrorList {
			return validatePDB(&obj.(*policyv1.PodDisruptionBudget).Spec, field.NewPath("spec"))
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Min Available", Type: "string", Description: "Pods that must stay available."},
			{Name: "Max Unavailable", Type: "string", Description: "Pods that may be unavailable."},
			{Name: "Allowed Disruptions", Type: "integer", Description: "Evictions allowed now."},
		},
		cells: func(obj runtime.Object) []any {
			p := obj.(*policyv1.PodDisruptionBudget)
			minA, maxU := "N/A", "N/A"
			if p.Spec.MinAvailable != nil {
				minA = p.Spec.MinAvailable.String()
			}
			if p.Spec.MaxUnavailable != nil {
				maxU = p.Spec.MaxUnavailable.String()
			}
			return []any{minA, maxU, p.Status.DisruptionsAllowed}
		},
	}
}

func validatePDB(s *policyv1.PodDisruptionBudgetSpec, spec *field.Path) field.ErrorList {
	var errs field.ErrorList
	if s.MinAvailable != nil && s.MaxUnavailable != nil {
		errs = append(errs, field.Invalid(spec, s, "minAvailable and maxUnavailable cannot be both set"))
	}
	for name, v := range map[string]*intstr.IntOrString{"minAvailable": s.MinAvailable, "maxUnavailable": s.MaxUnavailable} {
		if v == nil {
			continue
		}
		n, err := intstr.GetScaledValueFromIntOrPercent(v, 100, true)
		switch {
		case err != nil:
			errs = append(errs, field.Invalid(spec.Child(name), v.String(), err.Error()))
		case n < 0:
			errs = append(errs, field.Invalid(spec.Child(name), v.String(), "must be greater than or equal to 0"))
		case v.Type == intstr.String && n > 100:
			errs = append(errs, field.Invalid(spec.Child(name), v.String(), "must not be greater than 100%"))
		}
	}
	if s.Selector != nil {
		if _, err := metav1.LabelSelectorAsSelector(s.Selector); err != nil {
			errs = append(errs, field.Invalid(spec.Child("selector"), s.Selector, err.Error()))
		}
	}
	if p := s.UnhealthyPodEvictionPolicy; p != nil && *p != policyv1.IfHealthyBudget && *p != policyv1.AlwaysAllow {
		errs = append(errs, field.NotSupported(spec.Child("unhealthyPodEvictionPolicy"), *p,
			[]policyv1.UnhealthyPodEvictionPolicyType{policyv1.IfHealthyBudget, policyv1.AlwaysAllow}))
	}
	return errs
}

// evict is pods/eviction: delete a pod if its disruption budget allows,
// counting the eviction against the budget, as kubectl drain asks.
func (s *Server) evict(w http.ResponseWriter, r *http.Request, t target) {
	o, err := parseWriteOptions(r)
	if err != nil {
		writeStatus(w, err)
		return
	}
	body, err := bodyJSON(r)
	if err != nil {
		writeStatus(w, err)
		return
	}
	var ev policyv1.Eviction
	if err := json.Unmarshal(body, &ev); err != nil {
		writeStatus(w, apierrors.NewBadRequest("decode the Eviction: "+err.Error()))
		return
	}
	if ev.Name != "" && ev.Name != t.name {
		writeStatus(w, apierrors.NewBadRequest(fmt.Sprintf("name in URL does not match name in Eviction object: %s, %s", t.name, ev.Name)))
		return
	}
	if err := s.allowEviction(t, o); err != nil {
		writeStatus(w, err)
		return
	}
	var pre *metav1.Preconditions
	var grace *int64
	if d := ev.DeleteOptions; d != nil {
		pre, grace = d.Preconditions, d.GracePeriodSeconds
	}
	if _, going, err := s.terminatePod(t, pre, grace, o); err != nil {
		writeStatus(w, err)
		return
	} else if !going {
		if _, err := s.remove(t, t.ns, t.name, pre, o); err != nil {
			writeStatus(w, err)
			return
		}
	}
	writeJSON(w, http.StatusCreated, &metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusSuccess, Code: http.StatusCreated})
}

// allowEviction checks the pod's disruption budget, if it has one, and
// records the eviction in its status.
func (s *Server) allowEviction(t target, o writeOptions) error {
	kv, err := s.st.Get(t.res.key(t.ns, t.name))
	if err != nil {
		return storeErr(t, t.name, err)
	}
	obj, err := t.res.decodeStored(kv)
	if err != nil {
		return apierrors.NewInternalError(err)
	}
	pod := obj.(*corev1.Pod)
	if pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed || pod.Spec.NodeName == "" {
		return nil // no disruption: it isn't running
	}
	pdbs, err := s.budgetsFor(pod)
	switch {
	case err != nil:
		return err
	case len(pdbs) == 0:
		return nil
	case len(pdbs) > 1:
		return apierrors.NewInternalError(fmt.Errorf("this pod has more than one PodDisruptionBudget, which the eviction subresource does not support"))
	}
	pt := target{res: s.byGV[policyv1.SchemeGroupVersion]["poddisruptionbudgets"], ns: pod.Namespace, name: pdbs[0].Name, sub: "status"}
	_, err = s.update(pt, o, func(cur runtime.Object) (runtime.Object, error) {
		pdb := cur.(*policyv1.PodDisruptionBudget)
		if healthyPod(pod) || !unhealthyMayGo(pdb) {
			if err := budgetAllows(pdb); err != nil {
				return nil, err
			}
			pdb.Status.DisruptionsAllowed--
		}
		if pdb.Status.DisruptedPods == nil {
			pdb.Status.DisruptedPods = map[string]metav1.Time{}
		}
		pdb.Status.DisruptedPods[pod.Name] = metav1.NewTime(s.now())
		return pdb, nil
	})
	return err
}

// budgetAllows is nil if pdb allows one more disruption now.
func budgetAllows(pdb *policyv1.PodDisruptionBudget) error {
	switch {
	case pdb.Status.ObservedGeneration < pdb.Generation:
		return tooManyRequests("Cannot evict pod as it would violate the pod's disruption budget.", "DisruptionBudget",
			fmt.Sprintf("The disruption budget %s is still being processed by the server.", pdb.Name))
	case pdb.Status.DisruptionsAllowed <= 0:
		return tooManyRequests("Cannot evict pod as it would violate the pod's disruption budget.", "DisruptionBudget",
			fmt.Sprintf("The disruption budget %s needs %d healthy pods and has %d currently", pdb.Name, pdb.Status.DesiredHealthy, pdb.Status.CurrentHealthy))
	case len(pdb.Status.DisruptedPods) >= maxDisruptedPods:
		return tooManyRequests("DisruptedPods map too big - too many evictions not confirmed by PDB controller", "", "")
	}
	return nil
}

// unhealthyMayGo is whether the budget lets a pod that isn't ready go
// without counting: AlwaysAllow, or IfHealthyBudget while it is met.
func unhealthyMayGo(pdb *policyv1.PodDisruptionBudget) bool {
	if p := pdb.Spec.UnhealthyPodEvictionPolicy; p != nil && *p == policyv1.AlwaysAllow {
		return true
	}
	return pdb.Status.ObservedGeneration >= pdb.Generation && pdb.Status.CurrentHealthy >= pdb.Status.DesiredHealthy && pdb.Status.DesiredHealthy > 0
}

// healthyPod is whether the pod is running and ready.
func healthyPod(p *corev1.Pod) bool {
	if p.Status.Phase != corev1.PodRunning {
		return false
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func tooManyRequests(msg, cause, detail string) error {
	err := apierrors.NewTooManyRequests(msg, 0)
	if cause != "" {
		err.ErrStatus.Details.Causes = []metav1.StatusCause{{Type: metav1.CauseType(cause), Message: detail}}
	}
	return err
}

// budgetsFor are the disruption budgets in the pod's namespace that
// select it.
func (s *Server) budgetsFor(pod *corev1.Pod) ([]*policyv1.PodDisruptionBudget, error) {
	res := s.byGV[policyv1.SchemeGroupVersion]["poddisruptionbudgets"]
	var out []*policyv1.PodDisruptionBudget
	after := ""
	for {
		page, err := s.st.List(res.prefix(pod.Namespace), store.ListOptions{Limit: 500, After: after})
		if err != nil {
			return nil, apierrors.NewInternalError(err)
		}
		for _, kv := range page.Items {
			obj, err := res.decodeStored(kv)
			if err != nil {
				return nil, apierrors.NewInternalError(err)
			}
			pdb := obj.(*policyv1.PodDisruptionBudget)
			// policy/v1: no selector selects no pods, an empty one all
			sel, err := metav1.LabelSelectorAsSelector(pdb.Spec.Selector)
			if err == nil && pdb.Spec.Selector != nil && sel.Matches(labels.Set(pod.Labels)) {
				out = append(out, pdb)
			}
			after = kv.Key
		}
		if !page.More {
			return out, nil
		}
	}
}
