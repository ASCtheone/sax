package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/asc/sax/engine/errs"
)

type fakeEgress struct {
	fakeBackend
	log   []EgressDecision
	watch chan EgressDecision
	allow string
	tail  int
}

func (f *fakeEgress) EgressLog(_ context.Context, ref string, tail int) ([]EgressDecision, error) {
	if ref != "sbx" {
		return nil, errs.NotFound("network " + ref + " not found")
	}
	f.tail = tail
	return f.log, nil
}

func (f *fakeEgress) WatchEgress(_ context.Context, ref string) (<-chan EgressDecision, func(), error) {
	return f.watch, func() {}, nil
}

func (f *fakeEgress) SetEgressPolicy(_ context.Context, ref, allow string) (string, error) {
	if allow == "bad" {
		return "", errs.Invalid("bad rule")
	}
	f.allow = allow
	return allow + ",kept", nil
}

func TestEgressLogEndpoint(t *testing.T) {
	f := &fakeEgress{log: []EgressDecision{{Action: "allow", Target: "a.test:443"}, {Action: "deny", Target: "b.test:443"}}}
	s := newTestServer(f)
	rec := do(t, s, http.MethodGet, "/v1.47/sax/networks/sbx/egress/log?tail=5")
	if rec.Code != 200 || f.tail != 5 {
		t.Fatalf("%d tail %d", rec.Code, f.tail)
	}
	sc := bufio.NewScanner(rec.Body)
	var n int
	for sc.Scan() {
		var d EgressDecision
		if err := json.Unmarshal(sc.Bytes(), &d); err != nil {
			t.Fatal(err)
		}
		n++
	}
	if n != 2 {
		t.Errorf("%d lines", n)
	}
	if rec := do(t, s, http.MethodGet, "/sax/networks/nope/egress/log"); rec.Code != 404 {
		t.Errorf("unknown: %d", rec.Code)
	}
	if rec := do(t, s, http.MethodGet, "/sax/networks/sbx/egress/log?tail=x"); rec.Code != 400 {
		t.Errorf("bad tail: %d", rec.Code)
	}
}

func TestEgressLogFollow(t *testing.T) {
	f := &fakeEgress{log: []EgressDecision{{Action: "allow"}}, watch: make(chan EgressDecision, 1)}
	srv := httptest.NewServer(newTestServer(f))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/sax/networks/sbx/egress/log?follow=1")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	if !sc.Scan() {
		t.Fatal("no backlog")
	}
	f.watch <- EgressDecision{Action: "deny", Target: "late.test:443"}
	done := make(chan string, 1)
	go func() {
		if sc.Scan() {
			done <- sc.Text()
		}
	}()
	select {
	case line := <-done:
		var d EgressDecision
		if json.Unmarshal([]byte(line), &d); d.Target != "late.test:443" {
			t.Errorf("%q", line)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no followed decision")
	}
}

func TestEgressPolicyEndpoint(t *testing.T) {
	f := &fakeEgress{}
	s := newTestServer(f)
	rec := put(t, s, "/sax/networks/sbx/egress", `{"Allow":"a.test"}`)
	var resp EgressPolicy
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &resp) != nil || resp.Allow != "a.test,kept" || f.allow != "a.test" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := put(t, s, "/sax/networks/sbx/egress", `{"Allow":"bad"}`); rec.Code != 400 {
		t.Errorf("bad: %d", rec.Code)
	}
	if rec := put(t, s, "/sax/networks/sbx/egress", `{`); rec.Code != 400 {
		t.Errorf("bad body: %d", rec.Code)
	}
	plain := newTestServer(fakeBackend{})
	if rec := put(t, plain, "/sax/networks/sbx/egress", `{}`); rec.Code != 404 {
		t.Errorf("no backend: %d", rec.Code)
	}
}
