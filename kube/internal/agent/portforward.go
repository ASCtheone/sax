package agent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/gorilla/websocket"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/portforward"
	criportforward "k8s.io/cri-streaming/pkg/streaming/portforward"
	"k8s.io/cri-streaming/pkg/streaming/remotecommand"
	"k8s.io/streaming/pkg/httpstream/wsstream"
)

// tunnelProtocol is kubectl's port-forward since 1.30: SPDY, tunneled
// through a WebSocket (the API server's own translation, which the agent
// does itself, as it speaks exec's v5).
const tunnelProtocol = "SPDY/3.1+" + portforward.PortForwardProtocolV1Name

// forwardDial is how long connecting to a pod's port may take.
const forwardDial = 10 * time.Second

// serveAttach attaches to a running container's own streams, over SPDY
// or WebSocket, as kubelet's /attach.
func (a *Agent) serveAttach(w http.ResponseWriter, r *http.Request) {
	opts, err := remotecommand.NewOptions(r)
	if err != nil {
		writeErr(w, apierrors.NewBadRequest(err.Error()))
		return
	}
	pod, container := r.PathValue("pod"), r.PathValue("container")
	st, err := a.containerRun(r.Context(), r.PathValue("ns"), pod, container, false)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !st.Running {
		writeErr(w, apierrors.NewBadRequest(fmt.Sprintf("container %s is not running", container)))
		return
	}
	at := attacher{a.engine, st.ID}
	if wsstream.IsWebSocketRequest(r) {
		a.execWebSocket(w, r, opts, func(ctx context.Context, in io.Reader, out, errOut io.WriteCloser, tty bool, resize <-chan remotecommand.TerminalSize) error {
			return at.AttachContainer(ctx, "", "", "", in, out, errOut, tty, resize)
		})
		return
	}
	remotecommand.ServeAttach(w, r, at, pod, st.Labels[PodUIDLabel], container, opts, execIdle, streamCreation, remotecommand.SupportedStreamingProtocols)
}

// attacher attaches to one container.
type attacher struct {
	engine Engine
	id     string
}

func (x attacher) AttachContainer(ctx context.Context, _, _, _ string, in io.Reader, out, errOut io.WriteCloser, tty bool, resize <-chan remotecommand.TerminalSize) error {
	req := ExecRequest{Tty: tty, Stdin: in}
	if out != nil {
		req.Stdout = out
	}
	if errOut != nil {
		req.Stderr = errOut
	}
	if resize != nil {
		sizes := make(chan TermSize)
		req.Resize = sizes
		go func() {
			defer close(sizes)
			for s := range resize {
				select {
				case sizes <- TermSize{Width: s.Width, Height: s.Height}:
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	return x.engine.Attach(ctx, x.id, req)
}

// servePortForward forwards connections to a pod's ports, as kubelet's
// /portForward: over SPDY, SPDY tunneled through a WebSocket, or the
// older WebSocket channels.
func (a *Agent) servePortForward(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("pod")
	p, err := a.streamPod(r.Context(), ns, name, func(p *corev1.Pod) bool {
		return p.Status.Phase == corev1.PodRunning && p.Status.PodIP != ""
	})
	if err != nil {
		writeErr(w, apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, name))
		return
	}
	if p.Status.Phase != corev1.PodRunning || p.Status.PodIP == "" {
		writeErr(w, apierrors.NewBadRequest(fmt.Sprintf("pod %s is not running", name)))
		return
	}
	fwd := forwarder{ip: p.Status.PodIP, dial: a.opts.DialPod}
	if wsstream.IsWebSocketRequest(r) && hasProtocol(r, tunnelProtocol) {
		a.tunnelPortForward(w, r, fwd, p)
		return
	}
	opts, err := criportforward.NewV4Options(r)
	if err != nil {
		writeErr(w, apierrors.NewBadRequest(err.Error()))
		return
	}
	criportforward.ServePortForward(w, r, fwd, name, string(p.UID), opts, execIdle, streamCreation, criportforward.SupportedProtocols)
}

// streamPod is a pod on this node from the cache or, if the cache does
// not have it yet or not ready (it lags the API a little: a client may
// stream to a pod just reported running), from the API.
func (a *Agent) streamPod(ctx context.Context, ns, name string, ready func(*corev1.Pod) bool) (*corev1.Pod, error) {
	if p, err := a.pods.Pods(ns).Get(name); err == nil && ready(p) {
		return p, nil
	}
	p, err := a.client.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if p.Spec.NodeName != a.opts.NodeName {
		return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, name)
	}
	return p, nil
}

func hasProtocol(r *http.Request, proto string) bool {
	for _, p := range websocket.Subprotocols(r) {
		if p == proto {
			return true
		}
	}
	return false
}

// tunnelPortForward takes the WebSocket over and serves SPDY port-forward
// streams inside it, as the API server's tunneling handler and kubelet do
// together.
func (a *Agent) tunnelPortForward(w http.ResponseWriter, r *http.Request, fwd forwarder, p *corev1.Pod) {
	up := websocket.Upgrader{Subprotocols: []string{tunnelProtocol}, CheckOrigin: func(*http.Request) bool { return true }}
	ws, err := up.Upgrade(w, r, nil)
	if err != nil {
		a.logf("port-forward: open the websocket: %v", err)
		return
	}
	conn := portforward.NewTunnelingConnection("agent", ws)
	defer conn.Close()
	// the SPDY server negotiates as if the client had asked to upgrade
	spdyReq := r.Clone(r.Context())
	spdyReq.Header = http.Header{}
	spdyReq.Header.Set("Connection", "Upgrade")
	spdyReq.Header.Set("Upgrade", "SPDY/3.1")
	spdyReq.Header.Set("X-Stream-Protocol-Version", portforward.PortForwardProtocolV1Name)
	criportforward.ServePortForward(&tunnelWriter{conn: conn, header: http.Header{}}, spdyReq, fwd, p.Name, string(p.UID), nil,
		execIdle, streamCreation, criportforward.SupportedProtocols)
}

// tunnelWriter is a ResponseWriter whose upgrade answer goes nowhere (the
// tunnel's client expects none) and whose connection is the tunnel.
type tunnelWriter struct {
	conn   net.Conn
	header http.Header
}

func (t *tunnelWriter) Header() http.Header         { return t.header }
func (t *tunnelWriter) Write(b []byte) (int, error) { return len(b), nil }
func (t *tunnelWriter) WriteHeader(int)             {}
func (t *tunnelWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return t.conn, bufio.NewReadWriter(bufio.NewReader(t.conn), bufio.NewWriter(t.conn)), nil
}

// forwarder connects a stream to a pod's port at its IP, from the node.
type forwarder struct {
	ip   string
	dial func(ctx context.Context, network, address string) (net.Conn, error)
}

func (f forwarder) PortForward(ctx context.Context, _ string, _ string, port int32, stream io.ReadWriteCloser) error {
	defer stream.Close()
	dial := f.dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: forwardDial}).DialContext
	}
	conn, err := dial(ctx, "tcp", net.JoinHostPort(f.ip, strconv.Itoa(int(port))))
	if err != nil {
		return fmt.Errorf("failed to connect to port %d of the pod: %w", port, err)
	}
	defer conn.Close()
	done := make(chan error, 2)
	go func() {
		_, err := io.Copy(conn, stream)
		if cw, ok := conn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		done <- err
	}()
	go func() {
		_, err := io.Copy(stream, conn)
		done <- err
	}()
	select {
	case err = <-done:
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}
