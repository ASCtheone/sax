package agent

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	httpstream "k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/client-go/transport/spdy"

	"github.com/asc/sax/kube/internal/testcluster"
)

func TestAttach(t *testing.T) {
	e, c, _ := startStreaming(t, nil)
	e.create(simple("shell", "app"))
	e.waitPod("shell", "running", phase(corev1.PodRunning))
	for _, proto := range []string{"spdy", "websocket"} {
		t.Run(proto, func(t *testing.T) {
			o := &corev1.PodAttachOptions{Stdin: true, Stdout: true, Stderr: true}
			u := c.Client.CoreV1().RESTClient().Post().Resource("pods").Namespace("default").Name("shell").SubResource("attach").
				VersionedParams(o, scheme.ParameterCodec).URL()
			var ex remotecommand.Executor
			var err error
			if proto == "spdy" {
				ex, err = remotecommand.NewSPDYExecutor(c.Config, "POST", u)
			} else {
				ex, err = remotecommand.NewWebSocketExecutor(c.Config, "GET", u.String())
			}
			if err != nil {
				t.Fatal(err)
			}
			var out, errOut bytes.Buffer
			ctx, cancel := context.WithTimeout(e.ctx, 10*time.Second)
			defer cancel()
			err = ex.StreamWithContext(ctx, remotecommand.StreamOptions{Stdin: strings.NewReader("hi\n"), Stdout: &out, Stderr: &errOut})
			if err != nil || out.String() != "attached tty=false\necho hi\n" {
				t.Errorf("attach %q %q %v", out.String(), errOut.String(), err)
			}
		})
	}
}

// echoServer answers each connection with what it reads, upper-cased by
// line, on a loopback port: the pod's port in these tests.
func echoServer(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				b := make([]byte, 1024)
				for {
					n, err := conn.Read(b)
					if err != nil {
						return
					}
					_, _ = conn.Write([]byte(strings.ToUpper(string(b[:n]))))
				}
			}()
		}
	}()
	return l.Addr().String()
}

func TestPortForward(t *testing.T) {
	echo := echoServer(t)
	dialed := make(chan string, 16)
	e, c, _ := startStreaming(t, nil, func(o *Options) {
		o.DialPod = func(ctx context.Context, network, address string) (net.Conn, error) {
			dialed <- address
			return (&net.Dialer{}).DialContext(ctx, network, echo)
		}
	})
	e.create(simple("web", "app"))
	pod := e.waitPod("web", "running", phase(corev1.PodRunning))
	u := c.Client.CoreV1().RESTClient().Post().Resource("pods").Namespace("default").Name("web").SubResource("portforward").URL()
	for _, proto := range []string{"spdy", "websocket"} {
		t.Run(proto, func(t *testing.T) {
			dialer := forwardDialer(t, c, u, proto)
			stop, ready := make(chan struct{}), make(chan struct{})
			fw, err := portforward.NewOnAddresses(dialer, []string{"127.0.0.1"}, []string{"0:80"}, stop, ready, io.Discard, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- fw.ForwardPorts() }()
			select {
			case <-ready:
			case err := <-done:
				t.Fatalf("forward: %v", err)
			case <-time.After(10 * time.Second):
				t.Fatal("not ready")
			}
			ports, err := fw.GetPorts()
			if err != nil {
				t.Fatal(err)
			}
			conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", ports[0].Local))
			if err != nil {
				t.Fatal(err)
			}
			_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
			if _, err := conn.Write([]byte("hello\n")); err != nil {
				t.Fatal(err)
			}
			b := make([]byte, 6)
			if _, err := io.ReadFull(conn, b); err != nil || string(b) != "HELLO\n" {
				t.Errorf("through the forward: %q %v", b, err)
			}
			conn.Close()
			close(stop)
			<-done
		})
	}
	select {
	case first := <-dialed:
		if first != net.JoinHostPort(pod.Status.PodIP, "80") {
			t.Errorf("dialed %s, pod IP %s", first, pod.Status.PodIP)
		}
	default:
		t.Error("the pod was never dialed")
	}
}

// forwardDialer is how kubectl port-forward connects: SPDY, or SPDY
// tunneled through a WebSocket.
func forwardDialer(t *testing.T, c *testcluster.Cluster, u *url.URL, proto string) httpstream.Dialer {
	t.Helper()
	tr, up, err := spdy.RoundTripperFor(c.Config)
	if err != nil {
		t.Fatal(err)
	}
	spdyDialer := spdy.NewDialer(up, &http.Client{Transport: tr}, http.MethodPost, u)
	if proto == "spdy" {
		return spdyDialer
	}
	ws, err := portforward.NewSPDYOverWebsocketDialer(u, c.Config)
	if err != nil {
		t.Fatal(err)
	}
	return ws
}
