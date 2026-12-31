package apiserver

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// watcher reads a watch's events.
type watcher struct {
	t      *testing.T
	events chan map[string]any
	resp   *http.Response
}

func startWatch(t *testing.T, srv *httptest.Server, query string, hdr ...string) *watcher {
	t.Helper()
	return startWatchAt(t, srv, cms, query, hdr...)
}

func startWatchAt(t *testing.T, srv *httptest.Server, path, query string, hdr ...string) *watcher {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+path+"?watch=true&"+query, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	w := &watcher{t: t, events: make(chan map[string]any, 100), resp: resp}
	go func() {
		defer close(w.events)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			var ev map[string]any
			if json.Unmarshal(sc.Bytes(), &ev) == nil {
				w.events <- ev
			}
		}
	}()
	t.Cleanup(func() { resp.Body.Close() })
	return w
}

// next is the next event as "TYPE name@rv" (for a Table, its first cell).
func (w *watcher) next() string {
	w.t.Helper()
	select {
	case ev, ok := <-w.events:
		if !ok {
			w.t.Fatal("watch ended")
		}
		obj := ev["object"].(map[string]any)
		switch {
		case ev["type"] == "ERROR":
			return fmt.Sprintf("ERROR %v", obj["reason"])
		case obj["kind"] == "Table":
			cells := obj["rows"].([]any)[0].(map[string]any)["cells"].([]any)
			return fmt.Sprintf("%v %v cols=%v", ev["type"], cells[0], obj["columnDefinitions"] != nil)
		}
		return fmt.Sprintf("%v %v@%v", ev["type"], dig(obj, "metadata", "name"), dig(obj, "metadata", "resourceVersion"))
	case <-time.After(5 * time.Second):
		w.t.Fatal("no event")
	}
	return ""
}

func (w *watcher) ended() {
	w.t.Helper()
	select {
	case _, ok := <-w.events:
		if ok {
			w.t.Fatal("event after the end")
		}
	case <-time.After(5 * time.Second):
		w.t.Fatal("watch did not end")
	}
}

func TestWatch(t *testing.T) {
	s, h := testServer(t)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close) // after the watches close (cleanups run last first)
	seed(t, h)
	// from now on, with the current objects first
	all := startWatch(t, srv, "labelSelector=tier%3Dodd")
	from := startWatch(t, srv, "resourceVersion=10")
	for _, want := range []string{"ADDED c1@8", "ADDED c3@10"} {
		if got := all.next(); got != want {
			t.Fatalf("initial %s, want %s", got, want)
		}
	}
	expect(t, do(t, h, http.MethodPatch, cms+"/c1", `{"data":{"k":"w"}}`, "Content-Type", "application/merge-patch+json"), 200, "")
	expect(t, do(t, h, http.MethodPatch, cms+"/c0", `{"data":{"k":"w"}}`, "Content-Type", "application/merge-patch+json"), 200, "")
	expect(t, do(t, h, http.MethodDelete, cms+"/c1", nil), 200, "")
	for _, want := range []string{"MODIFIED c1@13", "DELETED c1@15"} {
		if got := all.next(); got != want {
			t.Fatalf("live %s, want %s", got, want)
		}
	}
	for _, want := range []string{"ADDED c4@11", "MODIFIED c1@13", "MODIFIED c0@14", "DELETED c1@15"} {
		if got := from.next(); got != want {
			t.Fatalf("from 10: %s, want %s", got, want)
		}
	}
	// a compacted revision
	if err := s.st.Compact(14); err != nil {
		t.Fatal(err)
	}
	if got := startWatch(t, srv, "resourceVersion=3").next(); got != "ERROR Expired" {
		t.Fatalf("compacted: %s", got)
	}
	short := startWatch(t, srv, "resourceVersion=15&timeoutSeconds=1")
	short.ended()
}

func TestWatchInitialEventsAndTables(t *testing.T) {
	_, h := testServer(t)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close) // after the watches close (cleanups run last first)
	seed(t, h)
	w := startWatch(t, srv, "sendInitialEvents=true&resourceVersionMatch=NotOlderThan&allowWatchBookmarks=true&fieldSelector=metadata.name%3Dc2")
	if got := w.next(); got != "ADDED c2@9" {
		t.Fatalf("initial %s", got)
	}
	ev := <-w.events
	if ev["type"] != "BOOKMARK" || dig(ev["object"].(map[string]any), "metadata", "annotations", initialEventsEnd) != "true" ||
		dig(ev["object"].(map[string]any), "metadata", "resourceVersion") != "12" {
		t.Fatalf("bookmark %v", ev)
	}
	tw := startWatch(t, srv, "labelSelector=tier%3Deven", "Accept", tableAccept)
	for _, want := range []string{"ADDED c0 cols=true", "ADDED c2 cols=false", "ADDED c4 cols=false"} {
		if got := tw.next(); got != want {
			t.Fatalf("table watch %s, want %s", got, want)
		}
	}
	bad := startWatch(t, srv, "includeObject=All", "Accept", tableAccept)
	if got := bad.next(); got != "ERROR BadRequest" {
		t.Fatalf("bad includeObject: %s", got)
	}
	for name, q := range map[string]string{"rv": "resourceVersion=x", "timeout": "timeoutSeconds=-1", "selector": "labelSelector=%3D%3D"} {
		t.Run(name, func(t *testing.T) {
			resp, err := srv.Client().Get(srv.URL + cms + "?watch=1&" + q)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 400 {
				t.Fatalf("%s: %d", q, resp.StatusCode)
			}
		})
	}
	// a future revision: the watch waits for it
	if rec := do(t, h, http.MethodGet, cms+"?watch=1&resourceVersion=99&timeoutSeconds=1", nil); rec.Code != 200 || rec.Body.Len() != 0 {
		t.Fatalf("future revision: %d %q", rec.Code, rec.Body.String())
	}
}

func TestWatchStops(t *testing.T) {
	s, h := testServer(t)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close) // after the watches close (cleanups run last first)
	w := startWatch(t, srv, "resourceVersion=4")
	s.st.Close()
	w.ended()
	if !strings.Contains(fmt.Sprint(eventType(0)), "MODIFIED") {
		t.Error("unknown store event type")
	}
}

func TestDiscovery(t *testing.T) {
	_, h := testServer(t)
	v := expect(t, do(t, h, http.MethodGet, "/api", nil), 200, "")
	if fmt.Sprint(v["versions"]) != "[v1]" || v["kind"] != "APIVersions" {
		t.Fatalf("/api %v", v)
	}
	g := expect(t, do(t, h, http.MethodGet, "/apis", nil), 200, "")
	// the built-in groups first, then the registered ones (RBAC's...)
	if g["kind"] != "APIGroupList" || !strings.HasPrefix(fmt.Sprint(g["groups"]), "[map[name:apps preferredVersion:map[groupVersion:apps/v1 version:v1] versions:[map[groupVersion:apps/v1 version:v1]]] "+
		"map[name:batch preferredVersion:map[groupVersion:batch/v1 version:v1] versions:[map[groupVersion:batch/v1 version:v1]]] "+
		"map[name:policy preferredVersion:map[groupVersion:policy/v1 version:v1] versions:[map[groupVersion:policy/v1 version:v1]]] "+
		"map[name:coordination.k8s.io preferredVersion:map[groupVersion:coordination.k8s.io/v1 version:v1] versions:[map[groupVersion:coordination.k8s.io/v1 version:v1]]] "+
		"map[name:node.k8s.io preferredVersion:map[groupVersion:node.k8s.io/v1 version:v1] versions:[map[groupVersion:node.k8s.io/v1 version:v1]]] "+
		"map[name:storage.k8s.io preferredVersion:map[groupVersion:storage.k8s.io/v1 version:v1] versions:[map[groupVersion:storage.k8s.io/v1 version:v1]]] "+
		"map[name:networking.k8s.io preferredVersion:map[groupVersion:networking.k8s.io/v1 version:v1] versions:[map[groupVersion:networking.k8s.io/v1 version:v1]]] "+
		"map[name:discovery.k8s.io preferredVersion:map[groupVersion:discovery.k8s.io/v1 version:v1] versions:[map[groupVersion:discovery.k8s.io/v1 version:v1]]]") {
		t.Fatalf("/apis %v", g)
	}
	if ag := expect(t, do(t, h, http.MethodGet, "/apis/apps", nil), 200, ""); ag["kind"] != "APIGroup" || ag["name"] != "apps" {
		t.Fatalf("/apis/apps %v", ag)
	}
	resources := func(path string) string {
		rl := expect(t, do(t, h, http.MethodGet, path, nil), 200, "")
		var got []string
		for _, r := range rl["resources"].([]any) {
			r := r.(map[string]any)
			got = append(got, fmt.Sprintf("%v %v %v %v %v", r["name"], r["kind"], r["namespaced"], r["shortNames"], r["categories"]))
		}
		return strings.Join(got, ";")
	}
	if got := resources("/api/v1"); got != "namespaces Namespace false [ns] <nil>;namespaces/status Namespace false <nil> <nil>;namespaces/finalize Namespace false <nil> <nil>;"+
		"configmaps ConfigMap true [cm] <nil>;pods Pod true [po] [all];pods/status Pod true <nil> <nil>;pods/attach PodAttachOptions true <nil> <nil>;pods/binding Binding true <nil> <nil>;"+
		"pods/eviction Eviction true <nil> <nil>;pods/exec PodExecOptions true <nil> <nil>;pods/log Pod true <nil> <nil>;pods/portforward PodPortForwardOptions true <nil> <nil>;pods/proxy PodProxyOptions true <nil> <nil>;pods/ephemeralcontainers Pod true <nil> <nil>;pods/resize Pod true <nil> <nil>;"+
		"nodes Node false [no] <nil>;nodes/status Node false <nil> <nil>;nodes/proxy NodeProxyOptions false <nil> <nil>;secrets Secret true <nil> <nil>;"+
		"persistentvolumes PersistentVolume false [pv] <nil>;persistentvolumes/status PersistentVolume false <nil> <nil>;"+
		"persistentvolumeclaims PersistentVolumeClaim true [pvc] <nil>;persistentvolumeclaims/status PersistentVolumeClaim true <nil> <nil>;"+
		"services Service true [svc] [all];services/status Service true <nil> <nil>;services/proxy ServiceProxyOptions true <nil> <nil>;"+
		"endpoints Endpoints true [ep] <nil>;componentstatuses ComponentStatus false [cs] <nil>;podtemplates PodTemplate true <nil> <nil>;"+
		"replicationcontrollers ReplicationController true [rc] [all];replicationcontrollers/status ReplicationController true <nil> <nil>;"+
		"replicationcontrollers/scale Scale true <nil> <nil>;limitranges LimitRange true [limits] <nil>;resourcequotas ResourceQuota true [quota] <nil>;"+
		"resourcequotas/status ResourceQuota true <nil> <nil>;events Event true [ev] <nil>;"+
		"serviceaccounts ServiceAccount true [sa] <nil>;serviceaccounts/token TokenRequest true <nil> <nil>" {
		t.Fatalf("/api/v1 %v", got)
	}
	if got := resources("/apis/apps/v1"); got != "deployments Deployment true [deploy] [all];deployments/status Deployment true <nil> <nil>;deployments/scale Scale true <nil> <nil>;"+
		"replicasets ReplicaSet true [rs] [all];replicasets/status ReplicaSet true <nil> <nil>;replicasets/scale Scale true <nil> <nil>;"+
		"statefulsets StatefulSet true [sts] [all];statefulsets/status StatefulSet true <nil> <nil>;statefulsets/scale Scale true <nil> <nil>;"+
		"daemonsets DaemonSet true [ds] [all];daemonsets/status DaemonSet true <nil> <nil>;controllerrevisions ControllerRevision true <nil> <nil>" {
		t.Fatalf("/apis/apps/v1 %v", got)
	}
	paths := expect(t, do(t, h, http.MethodGet, "/openapi/v3", nil), 200, "")
	u, _ := dig(paths, "paths", "api/v1", "serverRelativeURL").(string)
	if !strings.HasPrefix(u, "/openapi/v3/api/v1?hash=") {
		t.Fatalf("/openapi/v3 %v", paths)
	}
	doc := expect(t, do(t, h, http.MethodGet, u, nil), 200, "")
	apps, _ := dig(paths, "paths", "apis/apps/v1", "serverRelativeURL").(string)
	appsDoc := expect(t, do(t, h, http.MethodGet, apps, nil), 200, "")
	if dig(appsDoc, "paths", "/apis/apps/v1/namespaces/{namespace}/deployments/{name}", "patch", "x-kubernetes-group-version-kind", "group") != "apps" {
		t.Fatalf("apps openapi %v", appsDoc)
	}
	patch := dig(doc, "paths", "/api/v1/namespaces/{namespace}/configmaps/{name}", "patch").(map[string]any)
	if dig(patch, "x-kubernetes-group-version-kind", "kind") != "ConfigMap" || !strings.Contains(fmt.Sprint(patch["parameters"]), "fieldValidation") {
		t.Fatalf("openapi patch %v", patch)
	}
	if dig(doc, "paths", "/api/v1/namespaces", "post") == nil {
		t.Fatalf("openapi namespaces %v", doc["paths"])
	}
}

var _ = metav1.StatusReasonExpired
