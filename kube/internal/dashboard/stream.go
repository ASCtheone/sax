package dashboard

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
)

const (
	subBuffer      = 16
	heartbeat      = 25 * time.Second
	maxBackoff     = 30 * time.Second
	defaultTail    = 500
	maxTail        = 10000
	maxLogLineSize = 1 << 20
)

// hub fans watch events out to browsers, coalesced: each flush sends the
// kinds that changed, and the browser reloads what it shows of them.
type hub struct {
	flush time.Duration
	mu    sync.Mutex
	dirty map[string]bool
	subs  map[chan []string]struct{}
}

func newHub(flush time.Duration) *hub {
	return &hub{flush: flush, dirty: map[string]bool{}, subs: map[chan []string]struct{}{}}
}

func (h *hub) mark(kind string) {
	h.mu.Lock()
	h.dirty[kind] = true
	h.mu.Unlock()
}

func (h *hub) subscribe() (<-chan []string, func()) {
	ch := make(chan []string, subBuffer)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}

// send pushes the changed kinds to every subscriber; a browser too slow
// to read misses one, and its periodic reload catches up.
func (h *hub) send() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.dirty) == 0 {
		return
	}
	kinds := make([]string, 0, len(h.dirty))
	for k := range h.dirty {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	h.dirty = map[string]bool{}
	for ch := range h.subs {
		select {
		case ch <- kinds:
		default:
		}
	}
}

func (h *hub) run(ctx context.Context) {
	t := time.NewTicker(h.flush)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			h.send()
		}
	}
}

type watchFunc func(ctx context.Context, o metav1.ListOptions) (watch.Interface, error)

// watches are what the server keeps a watch on, by the kind the browser
// is told about.
func (s *Server) watches() map[string]watchFunc {
	core, apps, batch := s.c.Kube.CoreV1(), s.c.Kube.AppsV1(), s.c.Kube.BatchV1()
	return map[string]watchFunc{
		"nodes":                  core.Nodes().Watch,
		"namespaces":             core.Namespaces().Watch,
		"pods":                   core.Pods("").Watch,
		"services":               core.Services("").Watch,
		"persistentvolumeclaims": core.PersistentVolumeClaims("").Watch,
		"events":                 core.Events("").Watch,
		"deployments":            apps.Deployments("").Watch,
		"statefulsets":           apps.StatefulSets("").Watch,
		"daemonsets":             apps.DaemonSets("").Watch,
		"jobs":                   batch.Jobs("").Watch,
		"cronjobs":               batch.CronJobs("").Watch,
		"ingresses":              s.c.Kube.NetworkingV1().Ingresses("").Watch,
		"customresourcedefinitions": func(ctx context.Context, o metav1.ListOptions) (watch.Interface, error) {
			return s.c.Dynamic.Resource(gvrCRDs).Watch(ctx, o)
		},
	}
}

// Run keeps the watches and pushes their events until ctx ends.
func (s *Server) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for kind, fn := range s.watches() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.keepWatching(ctx, kind, fn)
		}()
	}
	s.hub.run(ctx)
	wg.Wait()
}

// keepWatching watches one kind, again after the watch ends or fails
// (RBAC may refuse a kind: that one is retried slowly, the rest work).
func (s *Server) keepWatching(ctx context.Context, kind string, fn watchFunc) {
	backoff := time.Second
	for ctx.Err() == nil {
		w, err := fn(ctx, metav1.ListOptions{})
		if err == nil {
			backoff = time.Second
			s.drain(ctx, kind, w)
			w.Stop()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (s *Server) drain(ctx context.Context, kind string, w watch.Interface) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-w.ResultChan():
			if !ok || ev.Type == watch.Error {
				return
			}
			s.hub.mark(kind)
		}
	}
}

// watch is the server-sent events stream of changed kinds.
func (s *Server) watch(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, fmt.Errorf("streaming is not supported"))
		return
	}
	ch, done := s.hub.subscribe()
	defer done()
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "retry: 3000\n: ok\n\n")
	fl.Flush()
	beat := time.NewTicker(heartbeat)
	defer beat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-beat.C:
			fmt.Fprint(w, ": ping\n\n")
		case kinds := <-ch:
			b, _ := json.Marshal(map[string][]string{"kinds": kinds})
			fmt.Fprintf(w, "event: change\ndata: %s\n\n", b)
		}
		fl.Flush()
	}
}

// logs streams a pod's container's log as plain text, following it when
// asked, until the browser goes away.
func (s *Server) logs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ref := Ref{Version: "v1", Resource: "pods", Namespace: q.Get("ns"), Name: q.Get("pod")}
	if err := ref.check(); err != nil {
		writeErr(w, err)
		return
	}
	tail := int64(defaultTail)
	if t := q.Get("tail"); t != "" {
		n, err := strconv.ParseInt(t, 10, 64)
		if err != nil || n < 0 || n > maxTail {
			writeErr(w, badf("tail must be 0 to %d", maxTail))
			return
		}
		tail = n
	}
	opts := &corev1.PodLogOptions{Container: q.Get("container"), Follow: q.Get("follow") == "1", TailLines: &tail}
	rc, err := s.c.Kube.CoreV1().Pods(ref.Namespace).GetLogs(ref.Name, opts).Stream(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	copyLines(w, rc)
}

var newline = []byte("\n")

// copyLines copies whole lines, flushing each so the browser sees them.
func copyLines(w http.ResponseWriter, rc io.Reader) {
	fl, _ := w.(http.Flusher)
	sc := bufio.NewScanner(rc)
	sc.Buffer(make([]byte, 64<<10), maxLogLineSize)
	for sc.Scan() {
		if _, err := w.Write(sc.Bytes()); err != nil {
			return
		}
		if _, err := w.Write(newline); err != nil {
			return
		}
		if fl != nil {
			fl.Flush()
		}
	}
}
