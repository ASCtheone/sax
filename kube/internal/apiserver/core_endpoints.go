package apiserver

import (
	"fmt"
	"net/http"
	"net/netip"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// core/v1 Endpoints (deprecated upstream for EndpointSlices, still
// served and used) and ComponentStatuses (the control plane's health,
// never stored).
func init() {
	register(endpoints)
	register(componentStatuses)
}

var endpointProtocols = sets.New(corev1.ProtocolTCP, corev1.ProtocolUDP, corev1.ProtocolSCTP)

func endpoints() *resource {
	return &resource{
		gvk:    corev1.SchemeGroupVersion.WithKind("Endpoints"),
		plural: "endpoints", singular: "endpoints", namespaced: true, shortNames: []string{"ep"},
		newObj:    func() runtime.Object { return &corev1.Endpoints{} },
		validName: apivalidation.NameIsDNSSubdomain,
		prepare: func(obj, _ runtime.Object) {
			for i := range obj.(*corev1.Endpoints).Subsets {
				ports := obj.(*corev1.Endpoints).Subsets[i].Ports
				for j := range ports {
					if ports[j].Protocol == "" {
						ports[j].Protocol = corev1.ProtocolTCP
					}
				}
			}
		},
		validate: validateEndpoints,
		columns:  []metav1.TableColumnDefinition{{Name: "Endpoints", Type: "string", Description: "The addresses and ports."}},
		cells:    func(obj runtime.Object) []any { return []any{endpointsCell(obj.(*corev1.Endpoints))} },
	}
}

func validateEndpoints(obj, _ runtime.Object) field.ErrorList {
	var errs field.ErrorList
	for i, ss := range obj.(*corev1.Endpoints).Subsets {
		sp := field.NewPath("subsets").Index(i)
		if len(ss.Addresses) == 0 && len(ss.NotReadyAddresses) == 0 {
			errs = append(errs, field.Required(sp, "must specify `addresses` or `notReadyAddresses`"))
		}
		for name, addrs := range map[string][]corev1.EndpointAddress{"addresses": ss.Addresses, "notReadyAddresses": ss.NotReadyAddresses} {
			for j, a := range addrs {
				ip, err := netip.ParseAddr(a.IP)
				if err != nil || ip.Zone() != "" {
					errs = append(errs, field.Invalid(sp.Child(name).Index(j).Child("ip"), a.IP, "must be a valid IP address"))
				} else if ip.IsUnspecified() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
					errs = append(errs, field.Invalid(sp.Child(name).Index(j).Child("ip"), a.IP, "may not be unspecified, loopback or link-local"))
				}
			}
		}
		names := sets.New[string]()
		for j, p := range ss.Ports {
			pp := sp.Child("ports").Index(j)
			if len(ss.Ports) > 1 || p.Name != "" {
				errs = append(errs, dnsLabel(p.Name, pp.Child("name"))...)
			}
			if names.Has(p.Name) {
				errs = append(errs, field.Duplicate(pp.Child("name"), p.Name))
			}
			names.Insert(p.Name)
			if p.Port < 1 || p.Port > 65535 {
				errs = append(errs, field.Invalid(pp.Child("port"), p.Port, "must be between 1 and 65535, inclusive"))
			}
			if !endpointProtocols.Has(p.Protocol) {
				errs = append(errs, field.NotSupported(pp.Child("protocol"), p.Protocol, sets.List(endpointProtocols)))
			}
		}
	}
	return errs
}

// endpointsCell is kubectl's Endpoints column: the first three
// address:port pairs, then how many more.
func endpointsCell(ep *corev1.Endpoints) string {
	var list []string
	total := 0
	for _, ss := range ep.Subsets {
		for _, a := range ss.Addresses {
			if len(ss.Ports) == 0 {
				total++
				if len(list) < 3 {
					list = append(list, a.IP)
				}
			}
			for _, p := range ss.Ports {
				total++
				if len(list) < 3 {
					list = append(list, netipJoin(a.IP, p.Port))
				}
			}
		}
	}
	s := strings.Join(list, ",")
	if total > len(list) {
		s += fmt.Sprintf(" + %d more...", total-len(list))
	}
	return orNone(s)
}

func netipJoin(ip string, port int32) string {
	if strings.Contains(ip, ":") {
		return "[" + ip + "]:" + strconv.Itoa(int(port))
	}
	return ip + ":" + strconv.Itoa(int(port))
}

func componentStatuses() *resource {
	return &resource{
		gvk:    corev1.SchemeGroupVersion.WithKind("ComponentStatus"),
		plural: "componentstatuses", singular: "componentstatus", shortNames: []string{"cs"},
		newObj: func() runtime.Object { return &corev1.ComponentStatus{} },
		verbs:  metav1.Verbs{"get", "list"}, serve: (*Server).serveComponentStatuses,
		noAge: true,
		columns: []metav1.TableColumnDefinition{
			{Name: "Status", Type: "string", Description: "Whether it is healthy."},
			{Name: "Message", Type: "string", Description: "What it says."},
			{Name: "Error", Type: "string", Description: "Why it isn't healthy."},
		},
		cells: func(obj runtime.Object) []any {
			c := obj.(*corev1.ComponentStatus).Conditions[0]
			status := "Healthy"
			if c.Status != corev1.ConditionTrue {
				status = "Unhealthy"
			}
			return []any{status, c.Message, c.Error}
		},
	}
}

// componentStatusList is the control plane's components: the store (as
// etcd-0, which kubectl expects), and the scheduler and controller
// manager, which run in the server.
func (s *Server) componentStatusList() []*corev1.ComponentStatus {
	health := func(name string, err error) *corev1.ComponentStatus {
		c := corev1.ComponentCondition{Type: corev1.ComponentHealthy, Status: corev1.ConditionTrue, Message: "ok"}
		if err != nil {
			c = corev1.ComponentCondition{Type: corev1.ComponentHealthy, Status: corev1.ConditionFalse, Error: err.Error()}
		}
		return &corev1.ComponentStatus{TypeMeta: metav1.TypeMeta{Kind: "ComponentStatus", APIVersion: "v1"},
			ObjectMeta: metav1.ObjectMeta{Name: name}, Conditions: []corev1.ComponentCondition{c}}
	}
	var storeErr error
	if s.ready != nil {
		storeErr = s.ready()
	}
	return []*corev1.ComponentStatus{health("controller-manager", nil), health("etcd-0", storeErr), health("scheduler", nil)}
}

func (s *Server) serveComponentStatuses(w http.ResponseWriter, r *http.Request, t target) {
	if !metricsRequest(w, r, t) {
		return
	}
	var items []runtime.Object
	for _, cs := range s.componentStatusList() {
		if t.name == "" || cs.Name == t.name {
			items = append(items, cs)
		}
	}
	switch {
	case t.name != "" && len(items) == 0:
		writeStatus(w, apierrors.NewNotFound(t.res.groupResource(), t.name))
	case t.name != "":
		s.writeObject(w, r, t.res, http.StatusOK, items[0])
	case wantsTable(r):
		tbl, err := s.table(t.res, items, r.URL.Query().Get("includeObject"), true)
		if err != nil {
			writeStatus(w, err)
			return
		}
		writeJSON(w, http.StatusOK, tbl)
	default:
		writeList(w, t.res, metav1.ListMeta{}, items)
	}
}
