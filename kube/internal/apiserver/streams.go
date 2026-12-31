package apiserver

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/proxy"
	"k8s.io/streaming/pkg/httpstream/wsstream"
)

// defaultAgentPort is a node agent's port when its Node doesn't say.
const defaultAgentPort = 10250

// defaultContainerAnnotation names a pod's container that kubectl and the
// server pick when none is asked for.
const defaultContainerAnnotation = "kubectl.kubernetes.io/default-container"

// SetNodeTLS is how the server connects to node agents for pods' logs
// and exec: its client certificate, and how it checks theirs. Without it,
// it connects with no certificate and doesn't check theirs.
func (s *Server) SetNodeTLS(c *tls.Config) { s.nodeTLS = c }

func (s *Server) nodeTransport() *http.Transport { return s.nodeTransportFor(nil) }

// behindNATAnnotation marks a node reached at its tunnel's address
// (agent.AnnotationBehindNAT): its certificate names the node, not that
// address.
const behindNATAnnotation = "k.sax.dev/behind-nat"

// nodeTransportFor is nodeTransport for node n's agent.
func (s *Server) nodeTransportFor(n *corev1.Node) *http.Transport {
	c := s.nodeTLS
	if c == nil {
		c = &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12} //nolint:gosec // no node certificates yet
	}
	c = c.Clone()
	c.NextProtos = []string{"http/1.1"} // upgrades are HTTP/1.1's
	if n != nil && n.Annotations[behindNATAnnotation] == "true" {
		c.ServerName = n.Name
	}
	return &http.Transport{TLSClientConfig: c, DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second}
}

// podStream is where on the pod's node agent its container's stream
// (containerLogs or exec) is.
func (s *Server) podStream(t target, kind, container string) (*url.URL, *http.Transport, error) {
	obj, err := s.loadObject(t.res, t.ns, t.name)
	if err != nil {
		return nil, nil, err
	}
	p := obj.(*corev1.Pod)
	if p.Spec.NodeName == "" {
		return nil, nil, apierrors.NewBadRequest(fmt.Sprintf("pod %s does not have a host assigned", p.Name))
	}
	path := "/" + kind + "/" + p.Namespace + "/" + p.Name
	if kind != "portForward" { // a pod's, not a container's
		if container, err = podContainer(p, container); err != nil {
			return nil, nil, err
		}
		path += "/" + container
	}
	nobj, err := s.loadObject(s.byGV[corev1.SchemeGroupVersion]["nodes"], "", p.Spec.NodeName)
	if err != nil {
		return nil, nil, err
	}
	n := nobj.(*corev1.Node)
	addr := nodeAddress(n)
	if addr == "" {
		return nil, nil, apierrors.NewServiceUnavailable(fmt.Sprintf("node %s has no address", n.Name))
	}
	port := int(n.Status.DaemonEndpoints.KubeletEndpoint.Port)
	if port == 0 {
		port = defaultAgentPort
	}
	return &url.URL{Scheme: "https", Host: net.JoinHostPort(addr, strconv.Itoa(port)), Path: path}, s.nodeTransportFor(n), nil
}

// loadObject is a stored object.
func (s *Server) loadObject(res *resource, ns, name string) (any, error) {
	kv, err := s.st.Get(res.key(ns, name))
	if err != nil {
		return nil, storeErr(target{res: res, ns: ns, name: name}, name, err)
	}
	return res.decodeStored(kv)
}

// podContainer is the container asked for, or the pod's default one.
func podContainer(p *corev1.Pod, name string) (string, error) {
	var names []string
	for _, cs := range [][]corev1.Container{p.Spec.Containers, p.Spec.InitContainers} {
		for _, c := range cs {
			names = append(names, c.Name)
		}
	}
	for _, c := range p.Spec.EphemeralContainers {
		names = append(names, c.Name)
	}
	switch {
	case name != "":
		for _, n := range names {
			if n == name {
				return name, nil
			}
		}
		return "", apierrors.NewBadRequest(fmt.Sprintf("container %s is not valid for pod %s", name, p.Name))
	case p.Annotations[defaultContainerAnnotation] != "":
		return podContainer(p, p.Annotations[defaultContainerAnnotation])
	case len(p.Spec.Containers) == 1:
		return p.Spec.Containers[0].Name, nil
	}
	return "", apierrors.NewBadRequest(fmt.Sprintf("a container name must be specified for pod %s, choose one of: [%s]",
		p.Name, strings.Join(names, " ")))
}

// nodeAddress is the address the server reaches the node's agent at.
func nodeAddress(n *corev1.Node) string {
	for _, t := range []corev1.NodeAddressType{corev1.NodeInternalIP, corev1.NodeExternalIP, corev1.NodeHostName} {
		for _, a := range n.Status.Addresses {
			if a.Type == t && a.Address != "" {
				return a.Address
			}
		}
	}
	return ""
}

// logQuery is what pods/log passes on to the agent.
var logQuery = []string{"follow", "previous", "timestamps", "tailLines", "sinceSeconds", "sinceTime", "limitBytes"}

// podLog streams a container's log from its node's agent.
func (s *Server) podLog(w http.ResponseWriter, r *http.Request, t target) {
	if r.Method != http.MethodGet {
		writeStatus(w, apierrors.NewMethodNotSupported(t.res.groupResource(), strings.ToLower(r.Method)))
		return
	}
	q := r.URL.Query()
	loc, rt, err := s.podStream(t, "containerLogs", q.Get("container"))
	if err != nil {
		writeStatus(w, err)
		return
	}
	pass := url.Values{}
	for _, k := range logQuery {
		if v, ok := q[k]; ok {
			pass[k] = v
		}
	}
	loc.RawQuery = pass.Encode()
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, loc.String(), nil)
	if err != nil {
		writeStatus(w, err)
		return
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		writeStatus(w, apierrors.NewServiceUnavailable(fmt.Sprintf("the node agent: %v", err)))
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK && wsstream.IsWebSocketRequest(r) {
		// as kube-apiserver: the log as WebSocket frames (binary.k8s.io,
		// base64.binary.k8s.io); buffered, as wsstream drops what a read
		// returns along with io.EOF
		_ = wsstream.NewReader(bufio.NewReader(resp.Body), true, wsstream.NewDefaultReaderProtocols()).Copy(w, r)
		return
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(flushWriter{w}, resp.Body)
}

// flushWriter sends each write on at once, for followed logs.
type flushWriter struct{ w http.ResponseWriter }

func (f flushWriter) Write(b []byte) (int, error) {
	n, err := f.w.Write(b)
	if fl, ok := f.w.(http.Flusher); ok {
		fl.Flush()
	}
	return n, err
}

// podExec proxies an exec, an upgraded connection (SPDY or WebSocket), to
// the pod's node agent.
func (s *Server) podExec(w http.ResponseWriter, r *http.Request, t target) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeStatus(w, apierrors.NewMethodNotSupported(t.res.groupResource(), strings.ToLower(r.Method)))
		return
	}
	if err := s.admitConnect(r, t); err != nil {
		writeStatus(w, err)
		return
	}
	q := r.URL.Query()
	agentQuery, err := execQuery(q)
	if err != nil {
		writeStatus(w, err)
		return
	}
	loc, rt, err := s.podStream(t, "exec", q.Get("container"))
	if err != nil {
		writeStatus(w, err)
		return
	}
	loc.RawQuery = agentQuery.Encode()
	h := proxy.NewUpgradeAwareHandler(loc, rt, false, true, errorResponder{})
	h.ServeHTTP(w, r)
}

// podAttach proxies an attach to a running container's own streams to
// the pod's node agent.
func (s *Server) podAttach(w http.ResponseWriter, r *http.Request, t target) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeStatus(w, apierrors.NewMethodNotSupported(t.res.groupResource(), strings.ToLower(r.Method)))
		return
	}
	if err := s.admitConnect(r, t); err != nil {
		writeStatus(w, err)
		return
	}
	q := r.URL.Query()
	agentQuery, err := streamQuery(q)
	if err != nil {
		writeStatus(w, err)
		return
	}
	loc, rt, err := s.podStream(t, "attach", q.Get("container"))
	if err != nil {
		writeStatus(w, err)
		return
	}
	loc.RawQuery = agentQuery.Encode()
	proxy.NewUpgradeAwareHandler(loc, rt, false, true, errorResponder{}).ServeHTTP(w, r)
}

// podPortForward proxies a port-forward (SPDY, or SPDY tunneled through a
// WebSocket) to the pod's node agent.
func (s *Server) podPortForward(w http.ResponseWriter, r *http.Request, t target) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeStatus(w, apierrors.NewMethodNotSupported(t.res.groupResource(), strings.ToLower(r.Method)))
		return
	}
	if err := s.admitConnect(r, t); err != nil {
		writeStatus(w, err)
		return
	}
	loc, rt, err := s.podStream(t, "portForward", "")
	if err != nil {
		writeStatus(w, err)
		return
	}
	loc.RawQuery = r.URL.RawQuery // ports, for the older WebSocket protocol
	proxy.NewUpgradeAwareHandler(loc, rt, false, true, errorResponder{}).ServeHTTP(w, r)
}

// execQuery is a PodExecOptions query as the node agent takes it, with
// kubelet's names: command, input, output, error, tty.
func execQuery(q url.Values) (url.Values, error) {
	if len(q[corev1.ExecCommandParam]) == 0 {
		return nil, apierrors.NewBadRequest("you must specify at least one command for the container")
	}
	streams, err := streamQuery(q)
	if err != nil {
		return nil, err
	}
	streams[corev1.ExecCommandParam] = q[corev1.ExecCommandParam]
	return streams, nil
}

// streamQuery is the streams an exec or attach asks for, as the node
// agent takes them, with kubelet's names: input, output, error, tty.
func streamQuery(q url.Values) (url.Values, error) {
	out := url.Values{}
	any := false
	for api, agent := range map[string]string{"stdin": corev1.ExecStdinParam, "stdout": corev1.ExecStdoutParam,
		"stderr": corev1.ExecStderrParam, "tty": corev1.ExecTTYParam} {
		if isTrue(q.Get(api)) {
			out.Set(agent, "1")
			any = any || api != "tty"
		}
	}
	if !any {
		return nil, apierrors.NewBadRequest("you must specify at least one of stdin, stdout, stderr")
	}
	return out, nil
}

type errorResponder struct{}

func (errorResponder) Error(w http.ResponseWriter, _ *http.Request, err error) {
	if _, ok := err.(apierrors.APIStatus); !ok {
		err = apierrors.NewBadRequest(err.Error())
	}
	writeStatus(w, err)
}
