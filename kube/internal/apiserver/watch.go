package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"

	"github.com/asc/sax/kube/internal/store"
)

// maxWatch is how long a watch lasts without timeoutSeconds.
const maxWatch = 30 * time.Minute

// initialEventsEnd is the annotation on the bookmark that ends a watch's
// initial events (sendInitialEvents).
const initialEventsEnd = "k8s.io/initial-events-end"

// watch streams changes as watch events, one JSON object a line. With
// resourceVersion unset or "0", or sendInitialEvents, the current objects
// come first, as ADDED.
func (s *Server) watch(w http.ResponseWriter, r *http.Request, t target) {
	q := r.URL.Query()
	sel, err := parseSelector(q, t.res)
	if err != nil {
		writeStatus(w, err)
		return
	}
	timeout := maxWatch
	if ts := q.Get("timeoutSeconds"); ts != "" {
		n, err := strconv.Atoi(ts)
		if err != nil || n < 0 {
			writeStatus(w, apierrors.NewBadRequest(fmt.Sprintf("invalid timeoutSeconds %q", ts)))
			return
		}
		timeout = min(time.Duration(n)*time.Second, maxWatch)
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	rv := q.Get("resourceVersion")
	sendInitial := isTrue(q.Get("sendInitialEvents"))
	var initial []runtime.Object
	var from int64
	if rv == "" || rv == "0" || sendInitial {
		page, err := s.collect(t, sel, 0, "", 0)
		if err != nil {
			writeStatus(w, err)
			return
		}
		initial, from = page.items, page.revision
	} else if from, err = strconv.ParseInt(rv, 10, 64); err != nil {
		writeStatus(w, apierrors.NewBadRequest(fmt.Sprintf("invalid resourceVersion %q", rv)))
		return
	}
	// a filtered watch tracks what the client has, to tell it when an
	// object enters the selection (ADDED) or leaves it (DELETED)
	var have map[string]bool
	if !sel.empty() {
		have = map[string]bool{}
		if initial == nil {
			page, err := s.collect(t, sel, from, "", 0)
			if err != nil {
				writeStatus(w, err)
				return
			}
			for _, obj := range page.items {
				have[objectKey(t.res, obj)] = true
			}
		}
		for _, obj := range initial {
			have[objectKey(t.res, obj)] = true
		}
	}
	events, err := s.st.Watch(ctx, t.res.prefix(t.ns), from)
	ws := &watchStream{s: s, w: w, res: t.res, table: wantsTable(r), metadata: wantsMetadata(r), include: q.Get("includeObject")}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	// the client's request returns now, not at the first event
	_ = http.NewResponseController(w).Flush()
	if err != nil {
		ws.fail(storeErr(t, "", err))
		return
	}
	for _, obj := range initial {
		if !ws.send(watch.Added, obj) {
			return
		}
	}
	if sendInitial {
		mark := t.res.newObj()
		m, _ := meta.Accessor(mark)
		m.SetResourceVersion(strconv.FormatInt(from, 10))
		m.SetAnnotations(map[string]string{initialEventsEnd: "true"})
		mark.GetObjectKind().SetGroupVersionKind(t.res.gvk)
		if !ws.send(watch.Bookmark, mark) {
			return
		}
	}
	ws.follow(t, sel, have, events)
}

func objectKey(res *resource, obj runtime.Object) string {
	m, _ := meta.Accessor(obj)
	return res.key(m.GetNamespace(), m.GetName())
}

// watchStream writes a watch's events.
type watchStream struct {
	s     *Server
	w     http.ResponseWriter
	res   *resource
	table bool
	// metadata: objects go as PartialObjectMetadata
	metadata bool
	include  string
	started  bool // a Table's columns went with the first event
}

// follow streams events; with have (a filtered watch), an object that
// comes to match is ADDED, and one that stops matching DELETED.
func (ws *watchStream) follow(t target, sel selector, have map[string]bool, events <-chan store.Event) {
	for ev := range events {
		if ev.Err != nil {
			ws.fail(storeErr(t, "", ev.Err))
			return
		}
		obj, err := t.res.decodeStored(ev.KV)
		if err != nil {
			ws.fail(apierrors.NewInternalError(err))
			return
		}
		typ := eventType(ev.Type)
		if have != nil {
			k, had, now := ev.KV.Key, have[ev.KV.Key], ev.Type != store.Deleted && sel.matches(obj)
			switch {
			case now && !had:
				typ = watch.Added
			case had && !now:
				typ = watch.Deleted
			case !now:
				continue
			}
			if now {
				have[k] = true
			} else {
				delete(have, k)
			}
		} else if !sel.matches(obj) {
			continue
		}
		if !ws.send(typ, obj) {
			return
		}
	}
}

func eventType(t store.EventType) watch.EventType {
	switch t {
	case store.Added:
		return watch.Added
	case store.Deleted:
		return watch.Deleted
	}
	return watch.Modified
}

// send writes one event; false when the client is gone.
func (ws *watchStream) send(typ watch.EventType, obj runtime.Object) bool {
	var payload any = obj
	if ws.table && typ != watch.Bookmark {
		tbl, err := ws.s.table(ws.res, []runtime.Object{obj}, ws.include, !ws.started)
		if err != nil {
			return ws.fail(err)
		}
		ws.started = true
		payload = tbl
	} else if ws.metadata {
		pom, err := partialMetadata(obj)
		if err != nil {
			return ws.fail(apierrors.NewInternalError(err))
		}
		payload = pom
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return ws.fail(apierrors.NewInternalError(err))
	}
	return ws.write(metav1.WatchEvent{Type: string(typ), Object: runtime.RawExtension{Raw: raw}})
}

// fail ends the watch with an ERROR event; it returns false.
func (ws *watchStream) fail(err error) bool {
	raw, _ := json.Marshal(statusOf(err))
	ws.write(metav1.WatchEvent{Type: string(watch.Error), Object: runtime.RawExtension{Raw: raw}})
	return false
}

func (ws *watchStream) write(ev metav1.WatchEvent) bool {
	b, err := json.Marshal(ev)
	if err != nil {
		return false
	}
	if _, err := ws.w.Write(append(b, '\n')); err != nil {
		return false
	}
	if err := http.NewResponseController(ws.w).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return false
	}
	return true
}
