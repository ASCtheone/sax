package apiserver

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// kindCase is a stored kind's lifecycle: obj (named "one") is created,
// read, listed, watched, patched, its status written, and deleted.
type kindCase struct {
	path string         // the collection (a namespaced kind's in default)
	obj  map[string]any // valid, without its name
	// cells are the table's cells after the name, as fmt.Sprint prints them
	cells []string
	// invalid are objects create refuses (422), by what is wrong
	invalid map[string]map[string]any
	update  string // a merge patch that is taken
	refused string // a merge patch that is refused (an immutable field), if any
	// status is a merge patch to /status, statusAt what it sets, want its value
	status   string
	statusAt []string
	want     any
	// fieldSelector matches obj, if the kind has fields to select by
	fieldSelector string
	// scope: namespaced, for discovery
	namespaced bool
}

func named(name string, obj map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range obj {
		out[k] = v
	}
	md := map[string]any{"name": name}
	if m, ok := obj["metadata"].(map[string]any); ok {
		for k, v := range m {
			md[k] = v
		}
	}
	out["metadata"] = md
	return out
}

func runKind(t *testing.T, h http.Handler, c kindCase) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	list := expect(t, do(t, h, http.MethodGet, c.path, nil), 200, "")
	w := startWatchAt(t, srv, c.path, "resourceVersion="+dig(list, "metadata", "resourceVersion").(string))
	created := expect(t, do(t, h, http.MethodPost, c.path, named("one", c.obj)), 201, "")
	if ev := w.next(); !strings.HasPrefix(ev, "ADDED one@") {
		t.Fatalf("watch: %s", ev)
	}
	ns, _ := dig(created, "metadata", "namespace").(string)
	if c.namespaced != (ns == "default") {
		t.Fatalf("namespace %q, namespaced %v", ns, c.namespaced)
	}
	one := c.path + "/one"
	expect(t, do(t, h, http.MethodGet, one, nil), 200, "")
	expect(t, do(t, h, http.MethodPost, c.path, named("one", c.obj)), 409, metav1.StatusReasonAlreadyExists)
	for what, bad := range c.invalid {
		rec := do(t, h, http.MethodPost, c.path, named("bad", bad))
		if rec.Code != 422 {
			t.Fatalf("%s: %d %s", what, rec.Code, rec.Body)
		}
	}
	tbl := expect(t, do(t, h, http.MethodGet, one, nil, "Accept", tableAccept), 200, "")
	row := tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any)
	if len(row) != len(c.cells)+2 {
		t.Fatalf("table %v, want one %v age", row, c.cells)
	}
	for i, want := range c.cells {
		if got := fmt.Sprint(row[i+1]); got != want {
			t.Fatalf("cell %d (%s) %q, want %q", i+1, dig(tbl, "columnDefinitions").([]any)[i+1].(map[string]any)["name"], got, want)
		}
	}
	if c.fieldSelector != "" {
		if got := names(expect(t, do(t, h, http.MethodGet, c.path+"?fieldSelector="+c.fieldSelector, nil), 200, "")); len(got) != 1 {
			t.Fatalf("field selector %s: %v", c.fieldSelector, got)
		}
		if got := names(expect(t, do(t, h, http.MethodGet, c.path+"?fieldSelector="+c.fieldSelector+"x", nil), 200, "")); len(got) != 0 {
			t.Fatalf("field selector %sx: %v", c.fieldSelector, got)
		}
	}
	if c.update != "" {
		expect(t, do(t, h, http.MethodPatch, one, c.update, "Content-Type", mergePatch), 200, "")
	}
	if c.refused != "" {
		expect(t, do(t, h, http.MethodPatch, one, c.refused, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	}
	if c.status != "" {
		// a write to the object keeps the status; one to /status sets it
		expect(t, do(t, h, http.MethodPatch, one, c.status, "Content-Type", mergePatch), 200, "")
		if got := dig(expect(t, do(t, h, http.MethodGet, one, nil), 200, ""), c.statusAt...); got == c.want {
			t.Fatalf("a write to the object set %v", c.statusAt)
		}
		m := expect(t, do(t, h, http.MethodPatch, one+"/status", c.status, "Content-Type", mergePatch), 200, "")
		if got := dig(m, c.statusAt...); fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Fatalf("status %v = %v, want %v", c.statusAt, got, c.want)
		}
		expect(t, do(t, h, http.MethodGet, one+"/status", nil), 200, "")
	}
	if got := names(expect(t, do(t, h, http.MethodGet, c.path, nil), 200, "")); !contains(got, "one") {
		t.Fatalf("list %v", got)
	}
	expect(t, do(t, h, http.MethodDelete, one, nil), 200, "")
	expect(t, do(t, h, http.MethodGet, one, nil), 404, metav1.StatusReasonNotFound)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// discovered is discovery's entry for plural in gv's resource list.
func discovered(t *testing.T, h http.Handler, gvPath, plural string) map[string]any {
	t.Helper()
	rl := expect(t, do(t, h, http.MethodGet, gvPath, nil), 200, "")
	for _, r := range rl["resources"].([]any) {
		if m := r.(map[string]any); m["name"] == plural {
			return m
		}
	}
	t.Fatalf("%s lists no %s", gvPath, plural)
	return nil
}
