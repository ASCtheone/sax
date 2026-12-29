package apiserver

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const leasesPath = "/apis/coordination.k8s.io/v1/namespaces/kube-system/leases"

func TestLeases(t *testing.T) {
	_, h := testServer(t)
	m := expect(t, do(t, h, http.MethodPost, leasesPath, `{"metadata":{"name":"l"},"spec":{"holderIdentity":"me","leaseDurationSeconds":15}}`), 201, "")
	if dig(m, "spec", "holderIdentity") != "me" {
		t.Fatalf("lease %v", m)
	}
	tbl := expect(t, do(t, h, http.MethodGet, leasesPath, nil, "Accept", tableAccept), 200, "")
	if cells := tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any); cells[1] != "me" {
		t.Fatalf("row %v", cells)
	}
	expect(t, do(t, h, http.MethodPost, leasesPath, `{"metadata":{"name":"free"}}`), 201, "")
	tbl = expect(t, do(t, h, http.MethodGet, leasesPath+"/free", nil, "Accept", tableAccept), 200, "")
	if cells := tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any); cells[1] != "" {
		t.Fatalf("unheld row %v", cells)
	}
	expect(t, do(t, h, http.MethodPost, leasesPath, `{"metadata":{"name":"bad"},"spec":{"leaseDurationSeconds":0}}`), 422, metav1.StatusReasonInvalid)
}

func TestOrphanDelete(t *testing.T) {
	_, h := testServer(t)
	rs := expect(t, do(t, h, http.MethodPost, rsPath, deployment("rs", "ReplicaSet", map[string]string{"app": "rs"}, "i")), 201, "")
	uid := dig(rs, "metadata", "uid")
	ref := func(uid any) map[string]any {
		return map[string]any{"apiVersion": "apps/v1", "kind": "ReplicaSet", "name": "rs", "uid": uid, "controller": uid != "other"}
	}
	for _, name := range []string{"a", "b"} {
		p := pod(name)
		p["metadata"].(map[string]any)["ownerReferences"] = []any{ref(uid), ref("other")}
		expect(t, do(t, h, http.MethodPost, podsPath, p), 201, "")
	}
	// in another namespace, its reference isn't to this ReplicaSet
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces", `{"metadata":{"name":"elsewhere"}}`), 201, "")
	far := pod("far")
	far["metadata"].(map[string]any)["ownerReferences"] = []any{ref(uid)}
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/elsewhere/pods", far), 201, "")
	expect(t, do(t, h, http.MethodDelete, rsPath+"/rs?propagationPolicy=Sideways", nil), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodDelete, rsPath+"/rs", `{"propagationPolicy":`), 400, metav1.StatusReasonBadRequest)
	// a dry run orphans nothing
	expect(t, do(t, h, http.MethodDelete, rsPath+"/rs?dryRun=All", `{"propagationPolicy":"Orphan"}`), 200, "")
	if refs := dig(expect(t, do(t, h, http.MethodGet, podsPath+"/a", nil), 200, ""), "metadata", "ownerReferences").([]any); len(refs) != 2 {
		t.Fatalf("a dry run orphaned: %v", refs)
	}
	expect(t, do(t, h, http.MethodDelete, rsPath+"/rs", `{"orphanDependents":true}`), 200, "")
	for _, name := range []string{"a", "b"} {
		refs := dig(expect(t, do(t, h, http.MethodGet, podsPath+"/"+name, nil), 200, ""), "metadata", "ownerReferences").([]any)
		if len(refs) != 1 || refs[0].(map[string]any)["uid"] != "other" {
			t.Fatalf("%s's references %v", name, refs)
		}
	}
	if refs := dig(expect(t, do(t, h, http.MethodGet, "/api/v1/namespaces/elsewhere/pods/far", nil), 200, ""), "metadata", "ownerReferences").([]any); len(refs) != 1 {
		t.Fatalf("another namespace's dependent changed: %v", refs)
	}
	expect(t, do(t, h, http.MethodGet, rsPath+"/rs", nil), 404, metav1.StatusReasonNotFound)
	// a cluster-scoped owner's dependents are anywhere
	ns := expect(t, do(t, h, http.MethodGet, "/api/v1/namespaces/elsewhere", nil), 200, "")
	cm := map[string]any{"metadata": map[string]any{"name": "cm", "ownerReferences": []any{
		map[string]any{"apiVersion": "v1", "kind": "Namespace", "name": "elsewhere", "uid": dig(ns, "metadata", "uid")}}}}
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps", cm), 201, "")
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces", `{"metadata":{"name":"owner"}}`), 201, "")
	// background (the default) leaves dependents to the garbage collector
	expect(t, do(t, h, http.MethodDelete, podsPath+"/b?propagationPolicy=Background", nil), 200, "")
}

func TestPipeListener(t *testing.T) {
	l := NewPipeListener()
	if l.Addr().Network() != "pipe" || l.Addr().String() != "sax-k-internal" {
		t.Fatalf("addr %v", l.Addr())
	}
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		_, _ = c.Write([]byte("hi"))
		c.Close()
	}()
	c, err := l.DialContext(context.Background(), "tcp", "x")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(c); string(b) != "hi" {
		t.Fatalf("read %q", b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := l.DialContext(ctx, "tcp", "x"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("dial with no one accepting: %v", err)
	}
	l.Close()
	l.Close()
	if _, err := l.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("accept after close: %v", err)
	}
	if _, err := l.DialContext(context.Background(), "tcp", "x"); err == nil {
		t.Fatal("dial after close")
	}
}
