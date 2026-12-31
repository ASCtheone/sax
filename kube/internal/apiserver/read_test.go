package apiserver

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const tableAccept = "application/json;as=Table;v=v1;g=meta.k8s.io,application/json;as=Table;v=v1beta1;g=meta.k8s.io,application/json"

// seed makes ConfigMaps c0..c4 in default (label n=i, tier=odd|even) and
// one in kube-system.
func seed(t *testing.T, h http.Handler) {
	t.Helper()
	for i := range 5 {
		tier := "even"
		if i%2 == 1 {
			tier = "odd"
		}
		obj := cm(fmt.Sprintf("c%d", i), map[string]string{"k": "v"})
		obj["metadata"].(map[string]any)["labels"] = map[string]string{"tier": tier}
		expect(t, do(t, h, http.MethodPost, cms, obj), 201, "")
	}
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/kube-system/configmaps", cm("sys", nil)), 201, "")
}

func names(m map[string]any) []string {
	out := []string{}
	for _, it := range m["items"].([]any) {
		out = append(out, dig(it.(map[string]any), "metadata", "name").(string))
	}
	return out
}

func TestList(t *testing.T) {
	_, h := testServer(t)
	seed(t, h)
	for _, c := range []struct {
		query string
		path  string
		want  []string
	}{
		{"", cms, []string{"c0", "c1", "c2", "c3", "c4"}},
		{"", "/api/v1/configmaps", []string{"c0", "c1", "c2", "c3", "c4", "sys"}},
		{"labelSelector=tier%3Dodd", cms, []string{"c1", "c3"}},
		{"labelSelector=tier+in+(even)", cms, []string{"c0", "c2", "c4"}},
		{"fieldSelector=metadata.name%3Dc2", cms, []string{"c2"}},
		{"fieldSelector=metadata.namespace%3Dkube-system", "/api/v1/configmaps", []string{"sys"}},
		{"resourceVersion=8&resourceVersionMatch=Exact", cms, []string{"c0", "c1"}},
		{"resourceVersion=0", cms, []string{"c0", "c1", "c2", "c3", "c4"}},
	} {
		m := expect(t, do(t, h, http.MethodGet, c.path+"?"+c.query, nil), 200, "")
		if got := names(m); !reflect.DeepEqual(got, c.want) || m["kind"] != "ConfigMapList" {
			t.Errorf("%s?%s = %v %v", c.path, c.query, got, m["kind"])
		}
	}
	m := expect(t, do(t, h, http.MethodGet, "/api/v1/namespaces", nil), 200, "")
	if got := names(m); !reflect.DeepEqual(got, []string{"default", "kube-node-lease", "kube-public", "kube-system"}) || dig(m, "metadata", "resourceVersion") != "12" {
		t.Errorf("namespaces = %v %v", got, m["metadata"])
	}
	for name, q := range map[string]string{
		"labels":     "labelSelector=a%3D%3D%3Db",
		"fields":     "fieldSelector=x",
		"field name": "fieldSelector=data.k%3Dv",
		"limit":      "limit=x",
		"continue":   "continue=nope",
		"rv":         "resourceVersion=x&resourceVersionMatch=Exact",
	} {
		t.Run(name, func(t *testing.T) {
			expect(t, do(t, h, http.MethodGet, cms+"?"+q, nil), 400, metav1.StatusReasonBadRequest)
		})
	}
	expect(t, do(t, h, http.MethodGet, cms+"?resourceVersion=99&resourceVersionMatch=Exact", nil), 504, metav1.StatusReasonTimeout)
}

// pages lists with limit, following continue tokens.
func pages(t *testing.T, h http.Handler, query string, limit int) [][]string {
	t.Helper()
	var out [][]string
	cont := ""
	for {
		q := fmt.Sprintf("%s&limit=%d", query, limit)
		if cont != "" {
			q += "&continue=" + url.QueryEscape(cont)
		}
		m := expect(t, do(t, h, http.MethodGet, cms+"?"+q, nil), 200, "")
		out = append(out, names(m))
		c, _ := dig(m, "metadata", "continue").(string)
		if c == "" {
			return out
		}
		cont = c
	}
}

func TestListPages(t *testing.T) {
	s, h := testServer(t)
	seed(t, h)
	if got := pages(t, h, "", 2); !reflect.DeepEqual(got, [][]string{{"c0", "c1"}, {"c2", "c3"}, {"c4"}}) {
		t.Errorf("pages = %v", got)
	}
	if got := pages(t, h, "labelSelector=tier%3Deven", 2); !reflect.DeepEqual(got, [][]string{{"c0", "c2"}, {"c4"}}) {
		t.Errorf("selected pages = %v", got)
	}
	if got := pages(t, h, "", 5); !reflect.DeepEqual(got, [][]string{{"c0", "c1", "c2", "c3", "c4"}}) {
		t.Errorf("one page = %v", got)
	}
	// pages stay at the first page's revision
	first := expect(t, do(t, h, http.MethodGet, cms+"?limit=2", nil), 200, "")
	expect(t, do(t, h, http.MethodDelete, cms+"/c3", nil), 200, "")
	cont := dig(first, "metadata", "continue").(string)
	next := expect(t, do(t, h, http.MethodGet, cms+"?limit=5&continue="+url.QueryEscape(cont), nil), 200, "")
	if got := names(next); !reflect.DeepEqual(got, []string{"c2", "c3", "c4"}) {
		t.Errorf("consistent page = %v", got)
	}
	// until that revision is compacted
	rev, _ := s.st.Revision()
	if err := s.st.Compact(rev); err != nil {
		t.Fatal(err)
	}
	gone := expect(t, do(t, h, http.MethodGet, cms+"?limit=1&continue="+url.QueryEscape(cont), nil), 410, metav1.StatusReasonExpired)
	expect(t, do(t, h, http.MethodGet, cms+"?resourceVersion=8&resourceVersionMatch=Exact", nil), 410, metav1.StatusReasonExpired)
	// the error's token continues, inconsistently, at the current revision
	inconsistent, _ := dig(gone, "metadata", "continue").(string)
	if inconsistent == "" {
		t.Fatalf("no inconsistent token: %v", gone)
	}
	m := expect(t, do(t, h, http.MethodGet, cms+"?limit=1&continue="+url.QueryEscape(inconsistent), nil), 200, "")
	if got := names(m); !reflect.DeepEqual(got, []string{"c2"}) || dig(m, "metadata", "resourceVersion") != strconv.FormatInt(rev, 10) {
		t.Errorf("inconsistent page = %v at %v", got, dig(m, "metadata", "resourceVersion"))
	}
	if n := dig(m, "metadata", "remainingItemCount"); n != float64(1) {
		t.Errorf("remainingItemCount = %v, want 1", n)
	}
}

func TestListRemainingItemCount(t *testing.T) {
	_, h := testServer(t)
	seed(t, h)
	m := expect(t, do(t, h, http.MethodGet, cms+"?limit=2", nil), 200, "")
	if n := dig(m, "metadata", "remainingItemCount"); n != float64(3) {
		t.Errorf("remainingItemCount = %v, want 3", n)
	}
	m = expect(t, do(t, h, http.MethodGet, cms+"?limit=1&labelSelector=tier%3Deven", nil), 200, "")
	if n := dig(m, "metadata", "remainingItemCount"); n != nil {
		t.Errorf("remainingItemCount with a selector = %v, want none", n)
	}
	m = expect(t, do(t, h, http.MethodGet, cms+"?limit=5", nil), 200, "")
	if n := dig(m, "metadata", "remainingItemCount"); n != nil {
		t.Errorf("remainingItemCount on the last page = %v, want none", n)
	}
}

func TestTables(t *testing.T) {
	_, h := testServer(t)
	seed(t, h)
	m := expect(t, do(t, h, http.MethodGet, cms+"?limit=2", nil, "Accept", tableAccept), 200, "")
	if m["kind"] != "Table" || dig(m, "metadata", "continue") == "" || dig(m, "metadata", "resourceVersion") != "12" {
		t.Fatalf("table %v", m)
	}
	var cols []string
	for _, c := range m["columnDefinitions"].([]any) {
		cols = append(cols, c.(map[string]any)["name"].(string))
	}
	rows := m["rows"].([]any)
	row := rows[0].(map[string]any)
	if !reflect.DeepEqual(cols, []string{"Name", "Data", "Age"}) || len(rows) != 2 ||
		!reflect.DeepEqual(row["cells"], []any{"c0", "1", "0s"}) || dig(row, "object", "kind") != "PartialObjectMetadata" ||
		dig(row, "object", "metadata", "namespace") != "default" {
		t.Fatalf("columns %v, row %v", cols, row)
	}
	ns := expect(t, do(t, h, http.MethodGet, "/api/v1/namespaces/default", nil, "Accept", tableAccept), 200, "")
	nrow := ns["rows"].([]any)[0].(map[string]any)
	if !reflect.DeepEqual(nrow["cells"], []any{"default", "Active", "0s"}) || dig(ns, "metadata", "resourceVersion") != "1" {
		t.Fatalf("namespace table %v", ns)
	}
	full := expect(t, do(t, h, http.MethodGet, cms+"/c0?includeObject=Object", nil, "Accept", tableAccept), 200, "")
	if dig(full["rows"].([]any)[0].(map[string]any), "object", "data", "k") != "v" {
		t.Fatalf("includeObject=Object %v", full)
	}
	none := expect(t, do(t, h, http.MethodGet, cms+"?includeObject=None", nil, "Accept", tableAccept), 200, "")
	if obj := none["rows"].([]any)[0].(map[string]any)["object"]; obj != nil {
		t.Fatalf("includeObject=None %v", none)
	}
	expect(t, do(t, h, http.MethodGet, cms+"?includeObject=All", nil, "Accept", tableAccept), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodGet, cms+"/c0?includeObject=All", nil, "Accept", tableAccept), 400, metav1.StatusReasonBadRequest)
	// a v1beta1 table, or a malformed Accept, is plain JSON
	if m := expect(t, do(t, h, http.MethodGet, cms+"/c0", nil, "Accept", "application/json;as=Table;v=v1beta1;g=meta.k8s.io, ;;"), 200, ""); m["kind"] != "ConfigMap" {
		t.Fatalf("v1beta1 table %v", m)
	}
}

func TestAge(t *testing.T) {
	s, _ := testServer(t)
	if got := s.age(metav1.Time{}); got != "<unknown>" {
		t.Errorf("zero age %q", got)
	}
	if got := s.age(metav1.NewTime(s.now().Add(-90 * 60e9))); got != "90m" {
		t.Errorf("age %q", got)
	}
}
