package apiserver

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	microFormat    = "2006-01-02T15:04:05.000000Z07:00"
	coreEventsPath = "/api/v1/namespaces/default/events"
	v1EventsPath   = "/apis/events.k8s.io/v1/namespaces/default/events"
)

// coreEvent is a core/v1 event as client-go's recorder writes it.
func coreEvent(name, reason string, ts time.Time) map[string]any {
	return map[string]any{
		"metadata":       map[string]any{"name": name},
		"involvedObject": map[string]any{"kind": "Pod", "namespace": "default", "name": "web-1", "uid": "u-1", "apiVersion": "v1", "fieldPath": "spec.containers{web}"},
		"reason":         reason, "message": "pulled image example.com/web", "type": "Normal",
		"source":         map[string]any{"component": "kubelet", "host": "node-a"},
		"firstTimestamp": ts.Format(time.RFC3339), "lastTimestamp": ts.Format(time.RFC3339), "count": 3,
		"reportingComponent": "kubelet", "reportingInstance": "node-a",
	}
}

// v1Event is an events.k8s.io/v1 event as client-go's events library
// writes it.
func v1Event(name, reason string, ts time.Time) map[string]any {
	return map[string]any{
		"metadata":  map[string]any{"name": name},
		"eventTime": ts.Format(microFormat), "reportingController": "default-scheduler",
		"reportingInstance": "default-scheduler-server-a", "action": "Binding", "reason": reason,
		"regarding": map[string]any{"kind": "Pod", "namespace": "default", "name": "web-2", "uid": "u-2"},
		"note":      "Successfully assigned default/web-2 to node-a", "type": "Normal",
	}
}

func TestEventsCrossVersion(t *testing.T) {
	s, h := testServer(t)
	now := s.now()
	expect(t, do(t, h, http.MethodPost, coreEventsPath, coreEvent("web-1.a", "Pulled", now)), 201, "")
	m := expect(t, do(t, h, http.MethodGet, v1EventsPath+"/web-1.a", nil), 200, "")
	if m["apiVersion"] != "events.k8s.io/v1" || dig(m, "regarding", "name") != "web-1" || m["note"] != "pulled image example.com/web" ||
		dig(m, "deprecatedSource", "component") != "kubelet" || m["deprecatedCount"] != 3.0 || m["deprecatedFirstTimestamp"] == nil ||
		m["reportingController"] != "kubelet" || m["involvedObject"] != nil {
		t.Fatalf("core event read as events.k8s.io/v1: %v", m)
	}
	expect(t, do(t, h, http.MethodPost, v1EventsPath, v1Event("web-2.b", "Scheduled", now)), 201, "")
	c := expect(t, do(t, h, http.MethodGet, coreEventsPath+"/web-2.b", nil), 200, "")
	if c["apiVersion"] != "v1" || dig(c, "involvedObject", "name") != "web-2" || c["message"] != "Successfully assigned default/web-2 to node-a" ||
		c["reportingComponent"] != "default-scheduler" || c["action"] != "Binding" || c["eventTime"] == nil {
		t.Fatalf("events.k8s.io/v1 event read as core/v1: %v", c)
	}
	for _, p := range []string{coreEventsPath, v1EventsPath, "/api/v1/events", "/apis/events.k8s.io/v1/events"} {
		if got := names(expect(t, do(t, h, http.MethodGet, p, nil), 200, "")); len(got) != 2 {
			t.Fatalf("%s: %v", p, got)
		}
	}
	// an update through v1 (a series) is seen through core/v1
	upd := v1Event("web-2.b", "Scheduled", now)
	upd["series"] = map[string]any{"count": 2, "lastObservedTime": now.Format(microFormat)}
	expect(t, do(t, h, http.MethodPut, v1EventsPath+"/web-2.b", upd), 200, "")
	c = expect(t, do(t, h, http.MethodGet, coreEventsPath+"/web-2.b", nil), 200, "")
	if dig(c, "series", "count") != 2.0 {
		t.Fatalf("series %v", c)
	}
	expect(t, do(t, h, http.MethodDelete, v1EventsPath+"/web-1.a", nil), 200, "")
	expect(t, do(t, h, http.MethodGet, coreEventsPath+"/web-1.a", nil), 404, metav1.StatusReasonNotFound)
}

func TestEventsDiscovery(t *testing.T) {
	_, h := testServer(t)
	for _, p := range []string{"/api/v1", "/apis/events.k8s.io/v1"} {
		m := expect(t, do(t, h, http.MethodGet, p, nil), 200, "")
		found := false
		for _, r := range m["resources"].([]any) {
			if r.(map[string]any)["name"] == "events" {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s has no events: %v", p, m)
		}
	}
}

func TestEventValidation(t *testing.T) {
	s, h := testServer(t)
	now := s.now()
	for name, c := range map[string]struct {
		path  string
		event func() map[string]any
	}{
		"core: involved object in another namespace": {coreEventsPath, func() map[string]any {
			e := coreEvent("x", "Pulled", now)
			e["involvedObject"].(map[string]any)["namespace"] = "other"
			return e
		}},
		"core: new event without a reporter": {coreEventsPath, func() map[string]any {
			e := coreEvent("x", "Pulled", now)
			e["eventTime"] = now.Format(microFormat)
			delete(e, "reportingComponent")
			return e
		}},
		"core: name with a slash": {coreEventsPath, func() map[string]any { return coreEvent("a%2Fb", "Pulled", now) }},
		"v1: no eventTime": {v1EventsPath, func() map[string]any {
			e := v1Event("x", "Scheduled", now)
			delete(e, "eventTime")
			return e
		}},
		"v1: no action": {v1EventsPath, func() map[string]any {
			e := v1Event("x", "Scheduled", now)
			delete(e, "action")
			return e
		}},
		"v1: bad type": {v1EventsPath, func() map[string]any {
			e := v1Event("x", "Scheduled", now)
			e["type"] = "Info"
			return e
		}},
		"v1: deprecated count": {v1EventsPath, func() map[string]any {
			e := v1Event("x", "Scheduled", now)
			e["deprecatedCount"] = 2
			return e
		}},
		"v1: series of one": {v1EventsPath, func() map[string]any {
			e := v1Event("x", "Scheduled", now)
			e["series"] = map[string]any{"count": 1, "lastObservedTime": now.Format(microFormat)}
			return e
		}},
		"v1: long note": {v1EventsPath, func() map[string]any {
			e := v1Event("x", "Scheduled", now)
			e["note"] = strings.Repeat("n", 1025)
			return e
		}},
		"v1: name not a subdomain": {v1EventsPath, func() map[string]any { return v1Event("Not_A_Name", "Scheduled", now) }},
	} {
		t.Run(name, func(t *testing.T) {
			expect(t, do(t, h, http.MethodPost, c.path, c.event()), 422, metav1.StatusReasonInvalid)
		})
	}
	// core/v1 takes what events.k8s.io/v1 refuses: an old event without
	// an eventTime, and a type of its own
	e := coreEvent("lenient", "Pulled", now)
	e["type"] = "Info"
	expect(t, do(t, h, http.MethodPost, coreEventsPath, e), 201, "")
	// through v1, only the series changes
	expect(t, do(t, h, http.MethodPost, v1EventsPath, v1Event("fixed", "Scheduled", now)), 201, "")
	changed := v1Event("fixed", "Scheduled", now)
	changed["note"] = "something else"
	expect(t, do(t, h, http.MethodPut, v1EventsPath+"/fixed", changed), 422, metav1.StatusReasonInvalid)
	// through core/v1, a recorder's count bump is an update
	bumped := coreEvent("lenient", "Pulled", now)
	bumped["type"], bumped["count"] = "Info", 4
	expect(t, do(t, h, http.MethodPut, coreEventsPath+"/lenient", bumped), 200, "")
}

func TestEventFieldSelectors(t *testing.T) {
	s, h := testServer(t)
	now := s.now()
	expect(t, do(t, h, http.MethodPost, coreEventsPath, coreEvent("web-1.a", "Pulled", now)), 201, "")
	warn := coreEvent("web-1.b", "BackOff", now)
	warn["type"] = "Warning"
	expect(t, do(t, h, http.MethodPost, coreEventsPath, warn), 201, "")
	expect(t, do(t, h, http.MethodPost, v1EventsPath, v1Event("web-2.c", "Scheduled", now)), 201, "")
	for _, c := range []struct {
		path, selector string
		want           int
	}{
		{coreEventsPath, "involvedObject.kind=Pod,involvedObject.name=web-1,involvedObject.namespace=default,involvedObject.uid=u-1", 2},
		{coreEventsPath, "reason=Scheduled", 1},
		{coreEventsPath, "type=Warning", 1},
		{coreEventsPath, "source=kubelet", 2},
		{coreEventsPath, "source=default-scheduler", 1}, // the reporting controller, without a source
		{coreEventsPath, "reportingComponent=default-scheduler", 1},
		{coreEventsPath, "involvedObject.fieldPath=spec.containers{web}", 2},
		{v1EventsPath, "regarding.name=web-2,regarding.kind=Pod", 1},
		{v1EventsPath, "reportingController=kubelet", 2},
		{v1EventsPath, "type=Normal,reason=Pulled", 1},
	} {
		m := expect(t, do(t, h, http.MethodGet, c.path+"?fieldSelector="+url.QueryEscape(c.selector), nil), 200, "")
		if got := names(m); len(got) != c.want {
			t.Errorf("%s %s: %v, want %d", c.path, c.selector, got, c.want)
		}
	}
	// each version has its own field names, as Kubernetes'
	expect(t, do(t, h, http.MethodGet, v1EventsPath+"?fieldSelector=involvedObject.name%3Dweb-1", nil), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodGet, coreEventsPath+"?fieldSelector=regarding.name%3Dweb-1", nil), 400, metav1.StatusReasonBadRequest)
}

func TestEventTable(t *testing.T) {
	s, h := testServer(t)
	now := s.now()
	expect(t, do(t, h, http.MethodPost, coreEventsPath, coreEvent("web-1.a", "Pulled", now.Add(-2*time.Minute))), 201, "")
	expect(t, do(t, h, http.MethodPost, v1EventsPath, v1Event("web-2.c", "Scheduled", now.Add(-5*time.Second))), 201, "")
	for _, p := range []string{coreEventsPath, v1EventsPath} {
		tbl := expect(t, do(t, h, http.MethodGet, p, nil, "Accept", tableAccept), 200, "")
		var cols []string
		for _, c := range tbl["columnDefinitions"].([]any) {
			if p, _ := c.(map[string]any)["priority"].(float64); p == 0 {
				cols = append(cols, c.(map[string]any)["name"].(string))
			}
		}
		if strings.Join(cols, ",") != "Last Seen,Type,Reason,Object,Message" {
			t.Fatalf("%s columns %v", p, cols)
		}
		rows := tbl["rows"].([]any)
		pulled := rows[0].(map[string]any)["cells"].([]any)
		if pulled[0] != "2m" || pulled[2] != "Pulled" || pulled[3] != "pod/web-1" || pulled[5] != "kubelet, node-a" ||
			pulled[8] != 3.0 || pulled[9] != "web-1.a" {
			t.Fatalf("%s pulled %v", p, pulled)
		}
		scheduled := rows[1].(map[string]any)["cells"].([]any)
		if scheduled[0] != "5s" || scheduled[7] != "5s" || scheduled[8] != 1.0 || scheduled[5] != "default-scheduler, default-scheduler-server-a" {
			t.Fatalf("%s scheduled %v", p, scheduled)
		}
	}
}

func TestEventCellsEdgeCases(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	seen := metav1.NewMicroTime(now.Add(-time.Minute))
	v1 := &eventsv1.Event{Regarding: corev1.ObjectReference{Kind: "Node"}, DeprecatedCount: 2,
		Series: &eventsv1.EventSeries{Count: 7, LastObservedTime: seen}, Related: &corev1.ObjectReference{Name: "r"}}
	e := eventToCore(eventToV1(eventToCore(v1)))
	cells := eventCells(e, now)
	if cells[0] != "60s" || cells[7] != "<unknown>" || cells[3] != "node" || cells[5] != "" || cells[8] != int64(7) || e.Related.Name != "r" {
		t.Fatalf("cells %v", cells)
	}
	if !lastSeen(e).Equal(seen.Time) {
		t.Fatalf("last seen %v", lastSeen(e))
	}
	if expired([]byte("not json"), now) {
		t.Fatal("an event that doesn't decode expired")
	}
}

func TestEventExpiry(t *testing.T) {
	s, h := testServer(t)
	now := s.now()
	later := now.Add(2 * time.Hour)
	expect(t, do(t, h, http.MethodPost, coreEventsPath, coreEvent("old.a", "Pulled", now)), 201, "")
	expect(t, do(t, h, http.MethodPost, coreEventsPath, coreEvent("old.b", "Pulled", now)), 201, "")
	// seen again lately: kept, though first seen long ago
	again := coreEvent("again", "BackOff", now)
	again["lastTimestamp"] = later.Add(-time.Minute).Format(time.RFC3339)
	expect(t, do(t, h, http.MethodPost, coreEventsPath, again), 201, "")
	expect(t, do(t, h, http.MethodPost, v1EventsPath, v1Event("new", "Scheduled", later.Add(-time.Minute))), 201, "")
	s.now = func() time.Time { return later }
	// one per sweep at most: a backlog goes over several
	n, err := s.expireEvents(context.Background(), time.Hour, 1)
	if err != nil || n != 1 {
		t.Fatalf("first sweep: %d %v", n, err)
	}
	if n, err = s.expireEvents(context.Background(), time.Hour, 10); err != nil || n != 1 {
		t.Fatalf("second sweep: %d %v", n, err)
	}
	if got := names(expect(t, do(t, h, http.MethodGet, coreEventsPath, nil), 200, "")); strings.Join(got, ",") != "again,new" {
		t.Fatalf("kept %v", got)
	}
}

func TestExpireEventsLoop(t *testing.T) {
	s, h := testServer(t)
	expect(t, do(t, h, http.MethodPost, coreEventsPath, coreEvent("old", "Pulled", s.now())), 201, "")
	later := s.now().Add(2 * time.Hour)
	s.now = func() time.Time { return later }
	var leads atomic.Bool // a follower leaves it to the leader
	s.SetLeader(leads.Load)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.ExpireEvents(ctx, time.Hour, 5*time.Millisecond, t.Logf); close(done) }()
	defer func() { cancel(); <-done }()
	time.Sleep(50 * time.Millisecond)
	expect(t, do(t, h, http.MethodGet, coreEventsPath+"/old", nil), 200, "")
	leads.Store(true)
	deadline := time.Now().Add(5 * time.Second)
	for do(t, h, http.MethodGet, coreEventsPath+"/old", nil).Code != http.StatusNotFound {
		if time.Now().After(deadline) {
			t.Fatal("the leader did not expire the event")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A node's agent writes events for its pods and itself, in any namespace,
// through both APIs, as kubelets do; it doesn't read them.
func TestNodesWriteEvents(t *testing.T) {
	s, _, as := rbacServer(t)
	n1 := asNode(as, "n1")
	now := s.now()
	expect(t, do(t, n1, http.MethodPost, coreEventsPath, coreEvent("web-1.a", "Pulled", now)), 201, "")
	expect(t, do(t, n1, http.MethodPatch, coreEventsPath+"/web-1.a", `{"count":4}`, "Content-Type", "application/strategic-merge-patch+json"), 200, "")
	nodeEvent := coreEvent("n1.b", "NodeReady", now)
	nodeEvent["involvedObject"] = map[string]any{"kind": "Node", "name": "n1"}
	expect(t, do(t, n1, http.MethodPost, coreEventsPath, nodeEvent), 201, "")
	expect(t, do(t, n1, http.MethodPost, v1EventsPath, v1Event("web-2.c", "Started", now)), 201, "")
	expect(t, do(t, n1, http.MethodGet, coreEventsPath, nil), 403, metav1.StatusReasonForbidden)
}

func TestEventsWatchAcrossVersions(t *testing.T) {
	s, h := testServer(t)
	c := expect(t, do(t, h, http.MethodPost, coreEventsPath, coreEvent("web-1.a", "Pulled", s.now())), 201, "")
	expect(t, do(t, h, http.MethodPost, coreEventsPath, coreEvent("other", "Killing", s.now())), 201, "")
	rv := dig(c, "metadata", "resourceVersion")
	sel := url.QueryEscape("regarding.name=web-1,reason=Killing")
	rec := do(t, h, http.MethodGet, fmt.Sprintf("%s?watch=1&resourceVersion=%v&timeoutSeconds=1&fieldSelector=%s", v1EventsPath, rv, sel), nil)
	if body := rec.Body.String(); !strings.Contains(body, `"type":"ADDED"`) || !strings.Contains(body, `"apiVersion":"events.k8s.io/v1"`) ||
		!strings.Contains(body, `"note":"pulled image example.com/web"`) || strings.Contains(body, "web-1.a") {
		t.Fatalf("watch: %s", body)
	}
}
