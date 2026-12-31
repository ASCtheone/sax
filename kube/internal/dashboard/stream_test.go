package dashboard

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	k8stesting "k8s.io/client-go/testing"
)

// sseLines opens the watch stream on a real server and returns its lines.
func sseLines(t *testing.T, ctx context.Context, srv *httptest.Server) <-chan string {
	t.Helper()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/watch", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("watch: %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	lines := make(chan string, 64)
	go func() {
		defer res.Body.Close()
		sc := bufio.NewScanner(res.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	return lines
}

func waitFor(t *testing.T, lines <-chan string, want string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatalf("stream ended before %q", want)
			}
			if strings.Contains(l, want) {
				return
			}
		case <-deadline:
			t.Fatalf("no %q", want)
		}
	}
}

func TestWatchPushesChangedKinds(t *testing.T) {
	r := newRig(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { r.s.Run(ctx); close(done) }()
	srv := httptest.NewServer(r.s.Handler())
	defer srv.Close()
	lines := sseLines(t, ctx, srv)
	waitFor(t, lines, ": ok")
	// the fake's watches start as Run gets to them: create until one is seen
	stop := make(chan struct{})
	go func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
			p := pod("default", "web-"+string(rune('a'+i%26))+strings.Repeat("x", i/26), "n", corev1.PodRunning)
			_, _ = r.kube.CoreV1().Pods("default").Create(ctx, p, metav1.CreateOptions{})
		}
	}()
	waitFor(t, lines, "event: change")
	waitFor(t, lines, `data: {"kinds":["pods"]}`)
	close(stop)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not end with its context")
	}
}

func TestKeepWatchingRetriesAfterAFailure(t *testing.T) {
	r := newRig(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := make(chan int, 4)
	n := 0
	fw := watch.NewFake()
	fn := func(context.Context, metav1.ListOptions) (watch.Interface, error) {
		n++
		calls <- n
		if n == 1 {
			return nil, errors.New("forbidden")
		}
		return fw, nil
	}
	go r.s.keepWatching(ctx, "pods", fn)
	<-calls
	select {
	case <-calls:
	case <-time.After(3 * time.Second):
		t.Fatal("no retry")
	}
	fw.Add(&corev1.Pod{})
	deadline := time.Now().Add(2 * time.Second)
	for {
		r.s.hub.mu.Lock()
		seen := r.s.hub.dirty["pods"]
		r.s.hub.mu.Unlock()
		if seen {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the event was not marked")
		}
		time.Sleep(10 * time.Millisecond)
	}
	fw.Error(&metav1.Status{Message: "too old"}) // ends this watch: it is opened again
	select {
	case <-calls:
	case <-time.After(3 * time.Second):
		t.Fatal("not watched again after an error")
	}
}

func TestHubDropsForASlowBrowser(t *testing.T) {
	h := newHub(time.Hour)
	ch, done := h.subscribe()
	for range subBuffer + 3 {
		h.mark("pods")
		h.send()
	}
	h.send() // nothing dirty: nothing sent
	if len(ch) != subBuffer {
		t.Errorf("%d queued", len(ch))
	}
	done()
	h.mark("pods")
	h.send() // no subscriber: no panic, nothing queued
	if len(ch) != subBuffer {
		t.Error("sent after unsubscribing")
	}
}

func TestLogsStream(t *testing.T) {
	r := newRig(t, []runtime.Object{pod("default", "web-1", "n", corev1.PodRunning)})
	rec := r.do(t, http.MethodGet, "/api/logs?ns=default&pod=web-1&container=app&follow=1&tail=10", "", true)
	if rec.Code != http.StatusOK || rec.Body.String() != "fake logs\n" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("%d %q", rec.Code, rec.Body)
	}
	var opts *corev1.PodLogOptions
	for _, a := range r.kube.Actions() {
		if g, ok := a.(k8stesting.GenericAction); ok && a.GetSubresource() == "log" {
			opts, _ = g.GetValue().(*corev1.PodLogOptions)
		}
	}
	if opts == nil || !opts.Follow || opts.Container != "app" || *opts.TailLines != 10 {
		t.Errorf("options %+v", opts)
	}
	for _, q := range []string{"ns=default", "ns=default&pod=web-1&tail=-1", "ns=default&pod=web-1&tail=x", "ns=default&pod=a/b"} {
		if rec := r.do(t, http.MethodGet, "/api/logs?"+q, "", true); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", q, rec.Code)
		}
	}
	r.kube.PrependReactor("get", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, forbidden("pods/log")
	})
	if rec := r.do(t, http.MethodGet, "/api/logs?ns=default&pod=web-1", "", true); rec.Code != http.StatusForbidden {
		t.Errorf("refused: %d %s", rec.Code, rec.Body)
	}
}

func TestCopyLinesKeepsLongLinesAndStopsOnAWriteError(t *testing.T) {
	long := strings.Repeat("x", 100<<10)
	rec := httptest.NewRecorder()
	copyLines(rec, strings.NewReader("a\n"+long+"\nlast"))
	if rec.Body.String() != "a\n"+long+"\nlast\n" {
		t.Errorf("got %d bytes", rec.Body.Len())
	}
	w := &failWriter{ResponseWriter: httptest.NewRecorder()}
	copyLines(w, strings.NewReader("a\nb\nc\n"))
	if w.n != 1 {
		t.Errorf("%d writes after a failure", w.n)
	}
}

type failWriter struct {
	http.ResponseWriter
	n int
}

func (f *failWriter) Write([]byte) (int, error) { f.n++; return 0, io.ErrClosedPipe }
