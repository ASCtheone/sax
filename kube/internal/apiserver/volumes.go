package apiserver

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// VolumesPath is where the admin backs a persistent volume up
// (GET VolumesPath/{pv}/export) and restores one (PUT .../import): the
// server passes them to the agent of the volume's node.
const VolumesPath = "/sax/v1/volumes"

// volumeArchive proxies a volume's export or import to its node's agent.
func (s *Server) volumeArchive(w http.ResponseWriter, r *http.Request) {
	if !isAdmin(r) {
		writeStatus(w, apierrors.NewForbidden(schema.GroupResource{Resource: "persistentvolumes"}, r.PathValue("pv"),
			fmt.Errorf("only the admin (%s) can back volumes up and restore them", adminGroup)))
		return
	}
	name, op := r.PathValue("pv"), r.PathValue("op")
	res := s.byGV[corev1.SchemeGroupVersion]["persistentvolumes"]
	obj, err := s.loadObject(res, "", name)
	if err != nil {
		writeStatus(w, err)
		return
	}
	pv := obj.(*corev1.PersistentVolume)
	nodeName := volumeNode(pv)
	if nodeName == "" {
		writeStatus(w, apierrors.NewBadRequest(fmt.Sprintf("volume %s is not on one node (its node affinity names none, or several)", name)))
		return
	}
	nobj, err := s.loadObject(s.byGV[corev1.SchemeGroupVersion]["nodes"], "", nodeName)
	if err != nil {
		writeStatus(w, err)
		return
	}
	n := nobj.(*corev1.Node)
	addr := nodeAddress(n)
	if addr == "" {
		writeStatus(w, apierrors.NewServiceUnavailable(fmt.Sprintf("node %s has no address", n.Name)))
		return
	}
	port := int(n.Status.DaemonEndpoints.KubeletEndpoint.Port)
	if port == 0 {
		port = defaultAgentPort
	}
	target := &url.URL{Scheme: "https", Host: net.JoinHostPort(addr, strconv.Itoa(port))}
	p := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host = target.Scheme, target.Host
			pr.Out.URL.Path = "/volumes/" + url.PathEscape(name) + "/" + op
			pr.Out.URL.RawPath = ""
			pr.Out.Host = target.Host
		},
		Transport:     s.nodeTransportFor(n),
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			writeStatus(w, apierrors.NewServiceUnavailable(fmt.Sprintf("the agent of node %s: %v", n.Name, err)))
		},
	}
	p.ServeHTTP(w, r)
}

// volumeOp is volumeArchive for the one op a method takes.
func (s *Server) volumeOp(op string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("op") != op {
			writeStatus(w, apierrors.NewNotFound(schema.GroupResource{}, ""))
			return
		}
		s.volumeArchive(w, r)
	}
}

// volumeNode is the one node pv's node affinity names ("" if not one).
func volumeNode(pv *corev1.PersistentVolume) string {
	if pv.Spec.NodeAffinity == nil || pv.Spec.NodeAffinity.Required == nil || len(pv.Spec.NodeAffinity.Required.NodeSelectorTerms) != 1 {
		return ""
	}
	exprs := pv.Spec.NodeAffinity.Required.NodeSelectorTerms[0].MatchExpressions
	if len(exprs) != 1 || exprs[0].Key != corev1.LabelHostname || exprs[0].Operator != corev1.NodeSelectorOpIn || len(exprs[0].Values) != 1 {
		return ""
	}
	return exprs[0].Values[0]
}
