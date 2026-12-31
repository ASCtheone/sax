package agent

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/utils/exec"

	"github.com/asc/sax/kube/internal/testcluster"
)

// startStreaming runs an agent with its server on a loopback port, under
// a cluster that clients reach over TCP.
func startStreaming(t *testing.T, cas *x509.CertPool, edits ...func(*Options)) (*env, *testcluster.Cluster, *Agent) {
	t.Helper()
	return startStreamingOn(t, newFakeEngine(), cas, edits...)
}

// startStreamingOn is startStreaming on a given engine.
func startStreamingOn(t *testing.T, engine *fakeEngine, cas *x509.CertPool, edits ...func(*Options)) (*env, *testcluster.Cluster, *Agent) {
	t.Helper()
	c := testcluster.StartTCP(t)
	e := &env{t: t, client: c.Client, engine: engine}
	e.engine.images[PauseImage] = true
	ctx, cancel := context.WithCancel(context.Background())
	e.ctx = ctx
	o := Options{NodeName: node, NodeIP: "127.0.0.1", Listen: "127.0.0.1:0", ClientCAs: cas,
		SyncPeriod: 20 * time.Millisecond, BackoffBase: 50 * time.Millisecond, Logf: t.Logf}
	for _, edit := range edits {
		edit(&o)
	}
	a, err := New(c.Client, e.engine, o)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	e.eventually("the node registers with its port", func() error {
		n, err := c.Client.CoreV1().Nodes().Get(ctx, node, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if n.Status.DaemonEndpoints.KubeletEndpoint.Port == 0 {
			return fmt.Errorf("no port")
		}
		return nil
	})
	return e, c, a
}

func (e *env) logs(name string, o *corev1.PodLogOptions) (string, error) {
	// as kubectl reads them
	rc, err := e.client.CoreV1().Pods("default").GetLogs(name, o).Stream(e.ctx)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	return string(b), err
}

func TestLogs(t *testing.T) {
	e, _, _ := startStreaming(t, nil)
	p := simple("talk", "app", "side")
	p.Spec.InitContainers = []corev1.Container{{Name: "init", Image: "ok"}}
	e.create(p)
	e.waitPod("talk", "running", phase(corev1.PodRunning))
	if _, err := e.logs("talk", &corev1.PodLogOptions{}); !apierrors.IsBadRequest(err) || !strings.Contains(err.Error(), "choose one of: [c0 c1 init]") {
		t.Errorf("no container named: %v", err)
	}
	got, err := e.logs("talk", &corev1.PodLogOptions{Container: "c0"})
	if err != nil || got != "started app\nattempt 0\n" {
		t.Fatalf("logs %q %v", got, err)
	}
	tail := int64(1)
	if got, err := e.logs("talk", &corev1.PodLogOptions{Container: "c0", TailLines: &tail, Timestamps: true}); err != nil || got != "2026-01-01T00:00:00Z attempt 0\n" {
		t.Errorf("tail %q %v", got, err)
	}
	limit := int64(5)
	if got, err := e.logs("talk", &corev1.PodLogOptions{Container: "c0", LimitBytes: &limit}); err != nil || got != "start" {
		t.Errorf("limit %q %v", got, err)
	}
	if got, err := e.logs("talk", &corev1.PodLogOptions{Container: "init"}); err != nil || got != "started ok\nattempt 0\n" {
		t.Errorf("init logs %q %v", got, err)
	}
	if _, err := e.logs("talk", &corev1.PodLogOptions{Container: "c0", Previous: true}); !apierrors.IsBadRequest(err) || !strings.Contains(err.Error(), "previous terminated container") {
		t.Errorf("previous before a restart: %v", err)
	}
	if _, err := e.logs("talk", &corev1.PodLogOptions{Container: "nope"}); !apierrors.IsBadRequest(err) {
		t.Errorf("an unknown container: %v", err)
	}
	e.engine.crash("c0", 1)
	e.waitPod("talk", "restarted", func(p *corev1.Pod) error {
		if p.Status.ContainerStatuses[0].RestartCount != 1 || p.Status.ContainerStatuses[0].State.Running == nil {
			return fmt.Errorf("%+v", p.Status.ContainerStatuses[0])
		}
		return nil
	})
	if got, err := e.logs("talk", &corev1.PodLogOptions{Container: "c0", Previous: true}); err != nil || got != "started app\nattempt 0\n" {
		t.Errorf("previous %q %v", got, err)
	}
	if got, err := e.logs("talk", &corev1.PodLogOptions{Container: "c0", Follow: true}); err != nil || got != "started app\nattempt 1\n" {
		t.Errorf("current %q %v", got, err)
	}
	// a pod that waits for its image
	e.create(simple("wait", "missing:1"))
	e.waitPod("wait", "waiting", phase(corev1.PodPending))
	if _, err := e.logs("wait", &corev1.PodLogOptions{}); err == nil || !strings.Contains(err.Error(), "is waiting to start") {
		t.Errorf("waiting: %v", err)
	}
}

func execURL(c *testcluster.Cluster, pod string, o *corev1.PodExecOptions) *http.Request {
	u := c.Client.CoreV1().RESTClient().Post().Resource("pods").Namespace("default").Name(pod).SubResource("exec").
		VersionedParams(o, scheme.ParameterCodec).URL()
	req, _ := http.NewRequest(http.MethodPost, u.String(), nil)
	return req
}

func TestExec(t *testing.T) {
	e, c, _ := startStreaming(t, nil)
	e.create(simple("shell", "app"))
	e.waitPod("shell", "running", phase(corev1.PodRunning))
	for _, proto := range []string{"spdy", "websocket"} {
		t.Run(proto, func(t *testing.T) {
			run := func(o *corev1.PodExecOptions, stdin string) (string, string, error) {
				req := execURL(c, "shell", o)
				var ex remotecommand.Executor
				var err error
				if proto == "spdy" {
					ex, err = remotecommand.NewSPDYExecutor(c.Config, "POST", req.URL)
				} else {
					ex, err = remotecommand.NewWebSocketExecutor(c.Config, "GET", req.URL.String())
				}
				if err != nil {
					t.Fatal(err)
				}
				var out, errOut bytes.Buffer
				so := remotecommand.StreamOptions{Stdout: &out, Tty: o.TTY}
				if o.Stdin {
					so.Stdin = strings.NewReader(stdin)
				}
				if o.Stderr {
					so.Stderr = &errOut
				}
				ctx, cancel := context.WithTimeout(e.ctx, 10*time.Second)
				defer cancel()
				err = ex.StreamWithContext(ctx, so)
				return out.String(), errOut.String(), err
			}
			out, errOut, err := run(&corev1.PodExecOptions{Command: []string{"cat", "-n"}, Stdin: true, Stdout: true, Stderr: true}, "a\nb\n")
			if err != nil || out != "ran cat -n tty=false\necho a\necho b\n" || errOut != "oops\n" {
				t.Errorf("exec %q %q %v", out, errOut, err)
			}
			out, _, err = run(&corev1.PodExecOptions{Command: []string{"sh"}, Stdout: true, TTY: true}, "")
			if err != nil || !strings.Contains(out, "ran sh tty=true") {
				t.Errorf("tty %q %v", out, err)
			}
			e.engine.setExec("c0", 3)
			defer e.engine.setExec("c0", 0)
			_, _, err = run(&corev1.PodExecOptions{Command: []string{"false"}, Stdout: true}, "")
			var exit utilexec.ExitError
			if !errors.As(err, &exit) || exit.ExitStatus() != 3 {
				t.Errorf("exit code: %v", err)
			}
		})
	}
	// not an upgrade
	resp, err := http.Post(execURL(c, "shell", &corev1.PodExecOptions{Command: []string{"x"}, Stdout: true}).URL.String(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("plain POST: %d %s", resp.StatusCode, b)
	}
}

// TestAgentServer checks the agent's server directly: its certificate,
// its client check, and its errors.
func TestAgentServer(t *testing.T) {
	pool := x509.NewCertPool() // no client certificate passes
	e, c, a := startStreaming(t, pool)
	e.create(simple("p", "app"))
	e.waitPod("p", "running", phase(corev1.PodRunning))
	url := fmt.Sprintf("https://127.0.0.1:%d/containerLogs/default/p/c0", a.port)
	insecure := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec
	if _, err := insecure.Get(url); err == nil {
		t.Error("a client without a certificate got in")
	}
	// through the API server, which has none either
	if _, err := e.logs("p", &corev1.PodLogOptions{}); err == nil {
		t.Error("logs without a client certificate")
	}
	_ = c
	// without a client check
	a.opts.ClientCAs = nil
	conf, err := a.serverTLS()
	if err != nil || conf.ClientAuth != tls.NoClientCert || len(conf.Certificates) != 1 {
		t.Fatalf("tls %v %v", conf, err)
	}
	cert, _ := x509.ParseCertificate(conf.Certificates[0].Certificate[0])
	if cert.Subject.CommonName != node || len(cert.IPAddresses) != 1 || cert.IPAddresses[0].String() != "127.0.0.1" {
		t.Errorf("certificate %v %v", cert.Subject, cert.IPAddresses)
	}
	// the CA's certificate, when it has one
	a.opts.ServingCert = &conf.Certificates[0]
	if given, err := a.serverTLS(); err != nil || &given.Certificates[0] == a.opts.ServingCert || string(given.Certificates[0].Certificate[0]) != string(conf.Certificates[0].Certificate[0]) {
		t.Errorf("serving certificate %v", err)
	}
	a.opts.ServingCert = nil
	h := a.streamHandler()
	for _, tc := range []struct {
		method, path string
		code         int
	}{
		{"GET", "/healthz", 200},
		{"GET", "/containerLogs/default/nope/c0", 404},
		{"GET", "/containerLogs/default/p/c0?tailLines=x", 400},
		{"GET", "/containerLogs/default/p/c0?sinceSeconds=0", 400},
		{"GET", "/containerLogs/default/p/c0?sinceTime=yesterday", 400},
		{"GET", "/containerLogs/default/p/c0?limitBytes=-1", 400},
		{"GET", "/containerLogs/default/p/c0?sinceSeconds=60", 200},
		{"GET", "/containerLogs/default/p/c0?sinceTime=2026-01-01T00:00:00Z", 200},
		{"POST", "/exec/default/p/c0?command=x", 400},
		{"POST", "/exec/default/p/c0?stdout=1", 400},
		{"POST", "/exec/default/p/nope?command=x&stdout=1", 400},
	} {
		rec := &recorder{header: http.Header{}}
		req, _ := http.NewRequest(tc.method, tc.path, nil)
		h.ServeHTTP(rec, req)
		if rec.code != tc.code {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, rec.code, rec.body.String())
		}
	}
}

type recorder struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header { return r.header }
func (r *recorder) Write(b []byte) (int, error) {
	if r.code == 0 {
		r.code = 200
	}
	return r.body.Write(b)
}
func (r *recorder) WriteHeader(code int) { r.code = code }
