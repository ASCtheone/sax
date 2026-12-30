package apiserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const nodesPath = "/api/v1/nodes"

func node(name string, ready string, labels map[string]string) map[string]any {
	return map[string]any{
		"metadata": map[string]any{"name": name, "labels": labels},
		"status": map[string]any{
			"conditions": []any{map[string]any{"type": "Ready", "status": ready}},
			"nodeInfo":   map[string]any{"kubeletVersion": "v1.37.0-sax.1"},
		},
	}
}

func TestNodes(t *testing.T) {
	_, h := testServer(t)
	// the agent creates its node with a status, which stays
	m := expect(t, do(t, h, http.MethodPost, nodesPath, node("n1", "True", map[string]string{"node-role.kubernetes.io/control-plane": "", "node-role.kubernetes.io/worker": ""})), 201, "")
	if dig(m, "status", "nodeInfo", "kubeletVersion") != "v1.37.0-sax.1" {
		t.Fatalf("node %v", m)
	}
	expect(t, do(t, h, http.MethodPost, nodesPath, node("n2", "False", nil)), 201, "")
	expect(t, do(t, h, http.MethodPost, nodesPath, map[string]any{"metadata": map[string]any{"name": "n3"}, "spec": map[string]any{"unschedulable": true}}), 201, "")
	rows := map[string]string{}
	tbl := expect(t, do(t, h, http.MethodGet, nodesPath, nil, "Accept", tableAccept), 200, "")
	for _, r := range tbl["rows"].([]any) {
		cells := strs(r.(map[string]any)["cells"].([]any))
		rows[cells[0]] = cells[1] + " " + cells[2] + " " + cells[3]
	}
	for name, want := range map[string]string{"n1": "Ready control-plane,worker v1.37.0-sax.1", "n2": "NotReady <none> v1.37.0-sax.1", "n3": "Unknown,SchedulingDisabled <none> "} {
		if rows[name] != want {
			t.Errorf("%s: %q, want %q", name, rows[name], want)
		}
	}
	if l := expect(t, do(t, h, http.MethodGet, nodesPath+"?fieldSelector=spec.unschedulable%3Dtrue", nil), 200, ""); strings.Join(names(l), ",") != "n3" {
		t.Errorf("unschedulable %v", names(l))
	}
	expect(t, do(t, h, http.MethodPost, nodesPath, map[string]any{"metadata": map[string]any{"name": "bad"},
		"spec": map[string]any{"taints": []any{map[string]any{"effect": "Sometimes"}}}}), 422, metav1.StatusReasonInvalid)
	// a write to the node keeps its status; /status changes it
	m = expect(t, do(t, h, http.MethodPatch, nodesPath+"/n2", `{"status":{"conditions":[{"type":"Ready","status":"True"}]},"spec":{"taints":[{"key":"k","effect":"NoSchedule"}]}}`, "Content-Type", mergePatch), 200, "")
	if dig(m, "status", "conditions").([]any)[0].(map[string]any)["status"] != "False" || len(dig(m, "spec", "taints").([]any)) != 1 {
		t.Fatalf("node write %v", m)
	}
	m = expect(t, do(t, h, http.MethodPatch, nodesPath+"/n2/status", `{"status":{"conditions":[{"type":"Ready","status":"True"}]}}`, "Content-Type", mergePatch), 200, "")
	if dig(m, "status", "conditions").([]any)[0].(map[string]any)["status"] != "True" {
		t.Fatalf("node status %v", m)
	}
}

func TestBinding(t *testing.T) {
	_, h := testServer(t)
	expect(t, do(t, h, http.MethodPost, podsPath, pod("p")), 201, "")
	for name, c := range map[string]struct {
		body string
		code int
	}{
		"no target":  {`{"target":{}}`, 422},
		"not a node": {`{"target":{"kind":"Pod","name":"x"}}`, 422},
		"other name": {`{"metadata":{"name":"q"},"target":{"name":"n1"}}`, 400},
		"other uid":  {`{"metadata":{"uid":"x"},"target":{"name":"n1"}}`, 409},
		"not json":   {`{`, 400},
	} {
		t.Run(name, func(t *testing.T) {
			if rec := do(t, h, http.MethodPost, podsPath+"/p/binding", c.body); rec.Code != c.code {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
		})
	}
	expect(t, do(t, h, http.MethodPost, podsPath+"/p/binding?dryRun=All", `{"target":{"name":"n1"}}`), 201, "")
	if m := expect(t, do(t, h, http.MethodGet, podsPath+"/p", nil), 200, ""); dig(m, "spec", "nodeName") != nil {
		t.Fatalf("a dry run bound it: %v", m)
	}
	expect(t, do(t, h, http.MethodPost, podsPath+"/p/binding", `{"metadata":{"name":"p"},"target":{"kind":"Node","name":"n1"}}`), 201, "")
	m := expect(t, do(t, h, http.MethodGet, podsPath+"/p", nil), 200, "")
	cond := dig(m, "status", "conditions").([]any)[0].(map[string]any)
	if dig(m, "spec", "nodeName") != "n1" || cond["type"] != "PodScheduled" || cond["status"] != "True" {
		t.Fatalf("bound %v", m)
	}
	expect(t, do(t, h, http.MethodPost, podsPath+"/p/binding", `{"target":{"name":"n2"}}`), 409, metav1.StatusReasonConflict)
	expect(t, do(t, h, http.MethodPost, podsPath+"/p/binding?dryRun=x", `{"target":{"name":"n2"}}`), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodGet, podsPath+"/p/binding", nil), 405, metav1.StatusReasonMethodNotAllowed)
	expect(t, do(t, h, http.MethodPost, podsPath+"/nope/binding", `{"target":{"name":"n2"}}`), 404, metav1.StatusReasonNotFound)
	// the binding's condition replaces an earlier one of its type
	expect(t, do(t, h, http.MethodPost, podsPath, `{"metadata":{"name":"q"},"spec":{"containers":[{"name":"c","image":"i"}]}}`), 201, "")
	expect(t, do(t, h, http.MethodPatch, podsPath+"/q/status", `{"status":{"conditions":[{"type":"PodScheduled","status":"False","reason":"Unschedulable"}]}}`, "Content-Type", mergePatch), 200, "")
	expect(t, do(t, h, http.MethodPost, podsPath+"/q/binding", `{"target":{"name":"n2"}}`), 201, "")
	conds := dig(expect(t, do(t, h, http.MethodGet, podsPath+"/q", nil), 200, ""), "status", "conditions").([]any)
	if len(conds) != 1 || conds[0].(map[string]any)["status"] != "True" {
		t.Fatalf("conditions %v", conds)
	}
	// pods by node and phase
	l := expect(t, do(t, h, http.MethodGet, "/api/v1/pods?fieldSelector=spec.nodeName%3Dn1,status.phase%3DPending", nil), 200, "")
	if strings.Join(names(l), ",") != "p" {
		t.Fatalf("by node %v", names(l))
	}
	expect(t, do(t, h, http.MethodGet, "/api/v1/pods?fieldSelector=spec.bogus%3Dx", nil), 400, metav1.StatusReasonBadRequest)
}

// TestWatchSelection: a filtered watch sees an object enter its selection
// as ADDED and leave it as DELETED, from now or from a resourceVersion.
func TestWatchSelection(t *testing.T) {
	_, h := testServer(t)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	expect(t, do(t, h, http.MethodPost, podsPath, pod("a")), 201, "")
	m := expect(t, do(t, h, http.MethodPost, podsPath, pod("b")), 201, "")
	rv := dig(m, "metadata", "resourceVersion").(string)
	expect(t, do(t, h, http.MethodPost, podsPath+"/b/binding", `{"target":{"name":"n1"}}`), 201, "")
	now := startWatchAt(t, srv, "/api/v1/pods", "fieldSelector=spec.nodeName%3Dn1")
	if ev := now.next(); !strings.HasPrefix(ev, "ADDED b@") {
		t.Fatalf("initial %s", ev)
	}
	// from before b was bound: b comes in as ADDED
	from := startWatchAt(t, srv, "/api/v1/pods", "fieldSelector=spec.nodeName%3Dn1&resourceVersion="+rv)
	if ev := from.next(); !strings.HasPrefix(ev, "ADDED b@") {
		t.Fatalf("from rv %s", ev)
	}
	expect(t, do(t, h, http.MethodPost, podsPath+"/a/binding", `{"target":{"name":"n1"}}`), 201, "")
	for _, w := range []*watcher{now, from} {
		if ev := w.next(); !strings.HasPrefix(ev, "ADDED a@") {
			t.Fatalf("bound %s", ev)
		}
	}
	// by phase: leaving the selection is DELETED
	phase := startWatchAt(t, srv, "/api/v1/pods", "fieldSelector=status.phase%3DPending")
	phase.next()
	phase.next()
	expect(t, do(t, h, http.MethodPatch, podsPath+"/a/status", `{"status":{"phase":"Running"}}`, "Content-Type", mergePatch), 200, "")
	if ev := phase.next(); !strings.HasPrefix(ev, "DELETED a@") {
		t.Fatalf("left %s", ev)
	}
	expect(t, do(t, h, http.MethodPatch, podsPath+"/b", `{"metadata":{"labels":{"x":"y"}}}`, "Content-Type", mergePatch), 200, "")
	if ev := phase.next(); !strings.HasPrefix(ev, "MODIFIED b@") {
		t.Fatalf("changed %s", ev)
	}
	expect(t, do(t, h, http.MethodDelete, podsPath+"/b?gracePeriodSeconds=0", nil), 200, "")
	if ev := phase.next(); !strings.HasPrefix(ev, "DELETED b@") {
		t.Fatalf("deleted %s", ev)
	}
	// a's change is no news to a watch it already left
	expect(t, do(t, h, http.MethodPatch, podsPath+"/a", `{"metadata":{"labels":{"x":"z"}}}`, "Content-Type", mergePatch), 200, "")
	expect(t, do(t, h, http.MethodPost, podsPath, pod("c")), 201, "")
	if ev := phase.next(); !strings.HasPrefix(ev, "ADDED c@") {
		t.Fatalf("after a's change %s", ev)
	}
	// from before both existed: the stream starts with b's binding
	rec := do(t, h, http.MethodGet, "/api/v1/pods?watch=true&fieldSelector=spec.nodeName%3Dn1&resourceVersion=1&timeoutSeconds=1", nil)
	if first, _, _ := strings.Cut(rec.Body.String(), "\n"); rec.Code != 200 || !strings.Contains(first, `"type":"ADDED"`) || !strings.Contains(first, `"name":"b"`) {
		t.Fatalf("from the start: %d %s", rec.Code, first)
	}
}
