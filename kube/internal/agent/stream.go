package agent

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"sort"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/cri-streaming/pkg/streaming/remotecommand"
	"k8s.io/streaming/pkg/httpstream/wsstream"
	utilexec "k8s.io/utils/exec"
)

// Exec sessions end after this long idle, and must open their streams
// within streamCreation.
const (
	execIdle       = 4 * time.Hour
	streamCreation = 30 * time.Second
)

// listen starts the agent's server (logs and exec, for the API server),
// until ctx ends, and is its port.
func (a *Agent) listen(ctx context.Context) (int32, error) {
	l, err := net.Listen("tcp", a.opts.Listen)
	if err != nil {
		return 0, err
	}
	conf, err := a.serverTLS()
	if err != nil {
		l.Close()
		return 0, err
	}
	srv := &http.Server{Handler: a.streamHandler(), TLSConfig: conf, ReadHeaderTimeout: 10 * time.Second,
		// no HTTP/2: exec upgrades the connection, which is HTTP/1.1's
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){}}
	go func() { _ = srv.ServeTLS(l, "", "") }()
	context.AfterFunc(ctx, func() { srv.Close() })
	return int32(l.Addr().(*net.TCPAddr).Port), nil
}

// serverTLS is the server's TLS: a certificate of its own for the node's
// name and address, and client certificates checked against ClientCAs.
func (a *Agent) serverTLS() (*tls.Config, error) {
	if a.opts.ServingCert != nil {
		return a.withClientCAs(&tls.Config{Certificates: []tls.Certificate{*a.opts.ServingCert},
			MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}}), nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: a.opts.NodeName},
		NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(1, 0, 0), DNSNames: []string{a.opts.NodeName},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if ip := net.ParseIP(a.hostIP()); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	return a.withClientCAs(&tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
		MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}}), nil
}

// withClientCAs makes conf take only clients with ClientCAs' certificates.
func (a *Agent) withClientCAs(conf *tls.Config) *tls.Config {
	if a.opts.ClientCAs != nil {
		conf.ClientCAs, conf.ClientAuth = a.opts.ClientCAs, tls.RequireAndVerifyClientCert
	}
	return conf
}

func (a *Agent) streamHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	mux.HandleFunc("GET /containerLogs/{ns}/{pod}/{container}", a.serveLogs)
	mux.HandleFunc("GET /exec/{ns}/{pod}/{container}", a.serveExec)
	mux.HandleFunc("POST /exec/{ns}/{pod}/{container}", a.serveExec)
	mux.HandleFunc("GET /attach/{ns}/{pod}/{container}", a.serveAttach)
	mux.HandleFunc("POST /attach/{ns}/{pod}/{container}", a.serveAttach)
	mux.HandleFunc("GET "+volumeExportPath, a.serveVolumeExport)
	mux.HandleFunc("PUT "+volumeImportPath, a.serveVolumeImport)
	mux.HandleFunc("GET /portForward/{ns}/{pod}", a.servePortForward)
	mux.HandleFunc("POST /portForward/{ns}/{pod}", a.servePortForward)
	mux.HandleFunc("GET "+ResourceMetricsPath, a.serveResourceMetrics)
	return mux
}

// writeErr answers err as a Kubernetes Status.
func writeErr(w http.ResponseWriter, err error) {
	var st apierrors.APIStatus
	if !errors.As(err, &st) {
		st = apierrors.NewInternalError(err)
	}
	s := st.Status()
	s.Kind, s.APIVersion = "Status", "v1"
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(int(s.Code))
	_ = json.NewEncoder(w).Encode(s)
}

// containerRun is the engine's container for a pod's container: its
// latest run, or the one before.
func (a *Agent) containerRun(ctx context.Context, ns, pod, container string, previous bool) (ContainerState, error) {
	p, err := a.streamPod(ctx, ns, pod, func(*corev1.Pod) bool { return true })
	if err != nil {
		return ContainerState{}, apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, pod)
	}
	states, err := a.engine.List(ctx)
	if err != nil {
		return ContainerState{}, err
	}
	var runs []ContainerState
	for _, st := range states {
		if st.Labels[PodUIDLabel] == string(p.UID) && st.Labels[containerLabel] == container {
			runs = append(runs, st)
		}
	}
	sort.Slice(runs, func(i, j int) bool { return attemptOf(runs[i]) > attemptOf(runs[j]) })
	i := 0
	if previous {
		i = 1
	}
	if len(runs) <= i {
		if previous {
			return ContainerState{}, apierrors.NewBadRequest(fmt.Sprintf("previous terminated container %q in pod %q not found", container, pod))
		}
		return ContainerState{}, apierrors.NewBadRequest(fmt.Sprintf("container %q in pod %q is waiting to start: %s", container, pod, waitingReason(p, container)))
	}
	return runs[i], nil
}

func attemptOf(st ContainerState) int {
	n, _ := strconv.Atoi(st.Labels[restartLabel])
	return n
}

func waitingReason(p *corev1.Pod, container string) string {
	for _, list := range [][]corev1.ContainerStatus{p.Status.ContainerStatuses, p.Status.InitContainerStatuses} {
		for _, cs := range list {
			if cs.Name == container && cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
				return cs.State.Waiting.Reason
			}
		}
	}
	return "ContainerCreating"
}

// serveLogs is a container's log, as kubelet's /containerLogs.
func (a *Agent) serveLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	o := LogOptions{Follow: q.Get("follow") == "true", Timestamps: q.Get("timestamps") == "true", Tail: -1}
	var err error
	if v := q.Get("tailLines"); v != "" {
		if o.Tail, err = strconv.Atoi(v); err != nil || o.Tail < 0 {
			writeErr(w, apierrors.NewBadRequest("tailLines: "+v))
			return
		}
	}
	if v := q.Get("sinceSeconds"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeErr(w, apierrors.NewBadRequest("sinceSeconds: "+v))
			return
		}
		o.Since = a.now().Add(-time.Duration(n) * time.Second)
	}
	if v := q.Get("sinceTime"); v != "" {
		if o.Since, err = time.Parse(time.RFC3339, v); err != nil {
			writeErr(w, apierrors.NewBadRequest("sinceTime: "+v))
			return
		}
	}
	limit := int64(-1)
	if v := q.Get("limitBytes"); v != "" {
		if limit, err = strconv.ParseInt(v, 10, 64); err != nil || limit < 1 {
			writeErr(w, apierrors.NewBadRequest("limitBytes: "+v))
			return
		}
	}
	st, err := a.containerRun(r.Context(), r.PathValue("ns"), r.PathValue("pod"), r.PathValue("container"), q.Get("previous") == "true")
	if err != nil {
		writeErr(w, err)
		return
	}
	if !st.Running {
		o.Follow = false // it won't write more
	}
	logs, err := a.engine.Logs(r.Context(), st.ID, o)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer logs.Close()
	var src io.Reader = logs
	if limit > 0 {
		src = io.LimitReader(logs, limit)
	}
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(flushWriter{w}, src)
}

type flushWriter struct{ w http.ResponseWriter }

func (f flushWriter) Write(b []byte) (int, error) {
	n, err := f.w.Write(b)
	if fl, ok := f.w.(http.Flusher); ok {
		fl.Flush()
	}
	return n, err
}

// serveExec runs a command in a container, over SPDY or WebSocket as the
// client asks, as kubelet's /exec.
func (a *Agent) serveExec(w http.ResponseWriter, r *http.Request) {
	opts, err := remotecommand.NewOptions(r)
	if err != nil {
		writeErr(w, apierrors.NewBadRequest(err.Error()))
		return
	}
	cmd := r.URL.Query()["command"]
	if len(cmd) == 0 {
		writeErr(w, apierrors.NewBadRequest("no command"))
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
	if wsstream.IsWebSocketRequest(r) {
		x := executor{a.engine, st.ID}
		a.execWebSocket(w, r, opts, func(ctx context.Context, in io.Reader, out, errOut io.WriteCloser, tty bool, resize <-chan remotecommand.TerminalSize) error {
			return x.ExecInContainer(ctx, "", "", "", cmd, in, out, errOut, tty, resize, 0)
		})
		return
	}
	remotecommand.ServeExec(w, r, executor{a.engine, st.ID}, pod, st.Labels[PodUIDLabel], container, cmd, opts,
		execIdle, streamCreation, remotecommand.SupportedStreamingProtocols)
}

// executor runs commands in one container.
type executor struct {
	engine Engine
	id     string
}

func (x executor) ExecInContainer(ctx context.Context, _, _, _ string, cmd []string, in io.Reader, out, errOut io.WriteCloser,
	tty bool, resize <-chan remotecommand.TerminalSize, _ time.Duration) error {
	req := ExecRequest{Cmd: cmd, Tty: tty, Stdin: in}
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
			for {
				select {
				case <-ctx.Done():
					return
				case s, ok := <-resize:
					if !ok {
						return
					}
					select {
					case sizes <- TermSize{Width: s.Width, Height: s.Height}:
					case <-ctx.Done():
						return
					}
				}
			}
		}()
	}
	code, err := x.engine.ExecStream(ctx, x.id, req)
	if err != nil {
		return err
	}
	if code != 0 {
		return utilexec.CodeExitError{Err: fmt.Errorf("command terminated with exit code %d", code), Code: code}
	}
	return nil
}
