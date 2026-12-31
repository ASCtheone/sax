package apiserver

import (
	"crypto/tls"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilnet "k8s.io/apimachinery/pkg/util/net"
	"k8s.io/apimachinery/pkg/util/proxy"

	"github.com/asc/sax/kube/internal/store"
)

// The proxy subresources (pods/proxy, services/proxy, nodes/proxy), as
// kube-apiserver serves them: a request to NAME/proxy/PATH goes on to
// PATH at a pod's IP, at one of a service's ready endpoints, or at a
// node's agent, whatever its method, and the answer comes back as it is.
// NAME may carry a scheme and a port: [SCHEME:]NAME[:PORT].

// proxyMethods are the methods a proxy subresource takes, in the
// installer's order.
var proxyMethods = []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete,
	http.MethodHead, http.MethodOptions}

// proxyTransport is how the server reaches pods and services: as
// kube-apiserver's, it does not check their certificates.
var proxyTransport http.RoundTripper = utilnet.SetTransportDefaults(&http.Transport{
	DialContext:     (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // as kube-apiserver's proxy transport
})

// serveProxy is a proxy subresource's handler: pods', services' or nodes'.
func serveProxy(s *Server, w http.ResponseWriter, r *http.Request, t target) {
	if !slices.Contains(proxyMethods, r.Method) {
		writeStatus(w, apierrors.NewMethodNotSupported(t.res.groupResource(), strings.ToLower(r.Method)))
		return
	}
	loc, rt, err := s.proxyLocation(t)
	if err != nil {
		writeStatus(w, err)
		return
	}
	loc.Path = utilnet.JoinPreservingTrailingSlash(loc.Path, proxyPath(r.URL.Path))
	// wrapped as kube-apiserver's: links in HTML answers point back
	// through the proxy
	proxy.NewUpgradeAwareHandler(loc, rt, true, false, proxyErrorResponder{}).ServeHTTP(w, r)
}

// proxyLocation is where a proxy request for t goes, and how.
func (s *Server) proxyLocation(t target) (*url.URL, http.RoundTripper, error) {
	switch t.res.plural {
	case "pods":
		loc, err := s.podLocation(t)
		return loc, proxyTransport, err
	case "services":
		loc, err := s.serviceLocation(t)
		return loc, proxyTransport, err
	case "nodes":
		loc, n, err := s.nodeLocation(t)
		if err != nil {
			return nil, nil, err
		}
		return loc, s.nodeTransportFor(n), nil
	}
	return nil, nil, apierrors.NewNotFound(t.res.groupResource(), t.name)
}

// proxyPath is what follows NAME/proxy in a request's path, "" for none.
func proxyPath(path string) string {
	_, rest, ok := strings.Cut(path, "/proxy/")
	if !ok {
		return ""
	}
	return rest
}

// splitProxyName parses [SCHEME:]NAME[:PORT], with http and https the
// schemes allowed (http when none is given).
func splitProxyName(res *resource, id string) (scheme, name, port string, err error) {
	scheme, name, port, ok := utilnet.SplitSchemeNamePort(id)
	if !ok {
		return "", "", "", apierrors.NewBadRequest(fmt.Sprintf("invalid %s request %q", res.singular, id))
	}
	if scheme == "" {
		scheme = "http"
	}
	return scheme, name, port, nil
}

// podLocation is where a pod's proxy goes: its IP, at the port asked
// for, else its first container port.
func (s *Server) podLocation(t target) (*url.URL, error) {
	scheme, name, port, err := splitProxyName(t.res, t.name)
	if err != nil {
		return nil, err
	}
	obj, err := s.loadObject(t.res, t.ns, name)
	if err != nil {
		return nil, err
	}
	p := obj.(*corev1.Pod)
	if port == "" {
		for _, c := range p.Spec.Containers {
			if len(c.Ports) > 0 {
				port = strconv.Itoa(int(c.Ports[0].ContainerPort))
				break
			}
		}
	}
	ip, err := netip.ParseAddr(p.Status.PodIP)
	if err != nil || !net.IP(ip.AsSlice()).IsGlobalUnicast() {
		return nil, apierrors.NewBadRequest("address not allowed")
	}
	loc := &url.URL{Scheme: scheme, Host: ip.String()}
	if port != "" {
		loc.Host = net.JoinHostPort(ip.String(), port)
	}
	return loc, nil
}

// serviceLocation is where a service's proxy goes: one of its ready
// endpoints, at the port its service port (by name or number) leads to.
func (s *Server) serviceLocation(t target) (*url.URL, error) {
	scheme, name, port, err := splitProxyName(t.res, t.name)
	if err != nil {
		return nil, err
	}
	obj, err := s.loadObject(t.res, t.ns, name)
	if err != nil {
		return nil, err
	}
	svc := obj.(*corev1.Service)
	portName, err := servicePortName(svc, port)
	if err != nil {
		return nil, err
	}
	eps, err := s.serviceSlices(t.ns, name)
	if err != nil {
		return nil, err
	}
	addrs := proxyEndpoints(eps, portName)
	if len(addrs) == 0 {
		return nil, apierrors.NewServiceUnavailable(fmt.Sprintf("no endpoints available for service %q", t.name))
	}
	return &url.URL{Scheme: scheme, Host: addrs[rand.IntN(len(addrs))]}, nil //nolint:gosec // spreading, not secret
}

// servicePortName is the name of the service's port a proxy asks for:
// by number, or by name ("" being the unnamed one).
func servicePortName(svc *corev1.Service, port string) (string, error) {
	n, err := strconv.Atoi(port)
	if err != nil {
		return port, nil
	}
	for _, sp := range svc.Spec.Ports {
		if int(sp.Port) == n {
			return sp.Name, nil
		}
	}
	return "", apierrors.NewServiceUnavailable(fmt.Sprintf("no service port %d found for service %q", n, svc.Name))
}

// serviceSlices are a service's EndpointSlices.
func (s *Server) serviceSlices(ns, svc string) ([]*discoveryv1.EndpointSlice, error) {
	res := s.byGV[discoveryv1.SchemeGroupVersion]["endpointslices"]
	var out []*discoveryv1.EndpointSlice
	after := ""
	for {
		page, err := s.st.List(res.prefix(ns), store.ListOptions{Limit: 500, After: after})
		if err != nil {
			return nil, apierrors.NewInternalError(err)
		}
		for _, kv := range page.Items {
			after = kv.Key
			obj, err := res.decodeStored(kv)
			if err != nil {
				return nil, apierrors.NewInternalError(err)
			}
			if es := obj.(*discoveryv1.EndpointSlice); es.Labels[discoveryv1.LabelServiceName] == svc {
				out = append(out, es)
			}
		}
		if !page.More {
			return out, nil
		}
	}
}

// proxyEndpoints are the ready endpoints (host:port) of the slices' port
// named portName.
func proxyEndpoints(eps []*discoveryv1.EndpointSlice, portName string) []string {
	var out []string
	seen := map[string]bool{}
	for _, es := range eps {
		if es.AddressType != discoveryv1.AddressTypeIPv4 && es.AddressType != discoveryv1.AddressTypeIPv6 {
			continue
		}
		port := int32(-1)
		for _, p := range es.Ports {
			name := ""
			if p.Name != nil {
				name = *p.Name
			}
			if name == portName && p.Port != nil {
				port = *p.Port
			}
		}
		if port < 0 {
			continue
		}
		for _, ep := range es.Endpoints {
			if ep.Conditions.Ready != nil && !*ep.Conditions.Ready || len(ep.Addresses) == 0 {
				continue
			}
			hp := net.JoinHostPort(ep.Addresses[0], strconv.Itoa(int(port)))
			if !seen[hp] {
				seen[hp] = true
				out = append(out, hp)
			}
		}
	}
	return out
}

// nodeLocation is where a node's proxy goes: its agent (over TLS unless
// http is asked for), on the agent's port unless another is asked for.
func (s *Server) nodeLocation(t target) (*url.URL, *corev1.Node, error) {
	scheme, name, port, err := splitProxyName(t.res, t.name)
	if err != nil {
		return nil, nil, err
	}
	if !strings.HasPrefix(t.name, "http:") {
		scheme = "https"
	}
	obj, err := s.loadObject(t.res, "", name)
	if err != nil {
		return nil, nil, err
	}
	n := obj.(*corev1.Node)
	addr := nodeAddress(n)
	if addr == "" {
		return nil, nil, apierrors.NewServiceUnavailable(fmt.Sprintf("node %s has no address", n.Name))
	}
	if port == "" {
		port = strconv.Itoa(defaultAgentPort)
		if p := n.Status.DaemonEndpoints.KubeletEndpoint.Port; p != 0 {
			port = strconv.Itoa(int(p))
		}
	}
	return &url.URL{Scheme: scheme, Host: net.JoinHostPort(addr, port)}, n, nil
}

// proxyErrorResponder answers what the proxy can't reach as
// kube-apiserver does: 503, "error trying to reach service".
type proxyErrorResponder struct{}

func (proxyErrorResponder) Error(w http.ResponseWriter, _ *http.Request, err error) {
	if _, ok := err.(apierrors.APIStatus); !ok {
		err = apierrors.NewServiceUnavailable("error trying to reach service: " + err.Error())
	}
	writeStatus(w, err)
}

// proxyOptionsKind is a proxy subresource's options kind, for discovery
// and the OpenAPI documents.
func proxyOptionsKind(gr schema.GroupResource) string {
	switch gr.Resource {
	case "pods":
		return "PodProxyOptions"
	case "services":
		return "ServiceProxyOptions"
	}
	return "NodeProxyOptions"
}
