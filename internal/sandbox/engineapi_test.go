package sandbox

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func rawTo(t *testing.T, h http.HandlerFunc) rawAPI {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return rawAPI{dial: func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}}
}

func TestRawEgressLog(t *testing.T) {
	var query string
	a := rawTo(t, func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Path + "?" + r.URL.RawQuery
		if strings.Contains(r.URL.Path, "gone") {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"message": "network gone not found"})
			return
		}
		enc := json.NewEncoder(w)
		enc.Encode(Decision{Action: "allow", Target: "a.test:443"})
		enc.Encode(Decision{Action: "deny", Target: "b.test:443"})
	})
	var got []Decision
	err := a.EgressLog(context.Background(), "sax-sandbox-sb", 7, true, func(d Decision) error { got = append(got, d); return nil })
	if err != nil || len(got) != 2 || got[1].Action != "deny" || query != "/sax/networks/sax-sandbox-sb/egress/log?follow=1&tail=7" {
		t.Fatalf("%+v %v %q", got, err, query)
	}
	err = a.EgressLog(context.Background(), "gone", 0, false, func(Decision) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "network gone not found") {
		t.Errorf("a missing network is not a missing endpoint: %v", err)
	}
}

func TestRawSetEgressPolicy(t *testing.T) {
	a := rawTo(t, func(w http.ResponseWriter, r *http.Request) {
		var p struct{ Allow string }
		json.NewDecoder(r.Body).Decode(&p)
		if r.Method != http.MethodPut || r.URL.Path != "/sax/networks/n/egress" {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"message": "PUT /x: not implemented by sax yet"})
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"Allow": p.Allow + ",kept"})
	})
	got, err := a.SetEgressPolicy(context.Background(), "n", "a.test")
	if err != nil || got != "a.test,kept" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := a.SetEgressPolicy(context.Background(), "other", ""); err == nil || !strings.Contains(err.Error(), "update sax") {
		t.Errorf("old engine: %v", err)
	}
}

func TestApiOfNeedsSax(t *testing.T) {
	type plain struct{ Engine }
	if _, err := apiOf(plain{}, "x"); err == nil {
		t.Error("an engine without a connection")
	}
}

func TestRawErrorWithoutMessage(t *testing.T) {
	a := rawTo(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", http.StatusBadGateway) })
	if _, err := a.SetEgressPolicy(context.Background(), "n", ""); err == nil || !strings.Contains(err.Error(), "502") {
		t.Errorf("%v", err)
	}
}
