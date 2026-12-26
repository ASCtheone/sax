//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asc/sax/internal/cmmonitor"
)

func TestCMMonitorHelpAndErrors(t *testing.T) {
	var out, errb bytes.Buffer
	if code := doCMMonitor([]string{"--help"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "--webhook") {
		t.Fatalf("help: %d %s", code, out.String())
	}
	if code := doCMMonitor([]string{"--format", "xml"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "xml") {
		t.Fatalf("bad flag: %d %s", code, errb.String())
	}
}

func TestCMMonitorTest(t *testing.T) {
	t.Setenv("SAX_MONITOR_WEBHOOK", "")
	var got atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Add(1)
		if strings.Contains(r.URL.Path, "bad") {
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer srv.Close()
	var out, errb bytes.Buffer
	if code := doCMMonitor([]string{"test", "--webhook", srv.URL + "/ok-token"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "ok ") {
		t.Fatalf("test: %d %s %s", code, out.String(), errb.String())
	}
	out.Reset()
	code := doCMMonitor([]string{"test", "--webhook", "slack+" + srv.URL + "/ok-token", "--webhook", srv.URL + "/bad-token"}, &out, &errb)
	if code != 1 || !strings.Contains(out.String(), "FAIL") || strings.Contains(out.String(), "token") {
		t.Fatalf("failing webhook: %d %s", code, out.String())
	}
	if got.Load() != 3 {
		t.Fatalf("%d posts", got.Load())
	}
	errb.Reset()
	if code := doCMMonitor([]string{"test"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "no webhook") {
		t.Fatalf("no webhooks: %d %s", code, errb.String())
	}
}

func TestCMMonitorUnitFailed(t *testing.T) {
	t.Setenv("SAX_MONITOR_WEBHOOK", "")
	var body atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body.Store(string(b))
	}))
	defer srv.Close()
	var out, errb bytes.Buffer
	code := doCMMonitor([]string{"unit-failed", "--webhook", srv.URL, "sax-cmm-shop-backup.service"}, &out, &errb)
	if code != 0 {
		t.Fatalf("unit-failed: %d %s %s", code, out.String(), errb.String())
	}
	if b, _ := body.Load().(string); !strings.Contains(b, "unit_failed") || !strings.Contains(b, "sax-cmm-shop-backup.service") {
		t.Fatalf("posted %q", b)
	}
	// no webhook: logged, and success (OnFailure has nobody else to tell)
	errb.Reset()
	if code := doCMMonitor([]string{"unit-failed", "x.service"}, &out, &errb); code != 0 || !strings.Contains(errb.String(), "no webhook") {
		t.Fatalf("no webhook: %d %s", code, errb.String())
	}
	// a failing webhook: exit 1, so systemd shows the alert unit failed
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	defer bad.Close()
	errb.Reset()
	if code := doCMMonitor([]string{"unit-failed", "--webhook=" + bad.URL, "x.service"}, &out, &errb); code != 1 {
		t.Fatalf("bad webhook: %d %s", code, errb.String())
	}
	for _, args := range [][]string{{"unit-failed"}, {"unit-failed", "--webhook", srv.URL}, {"unit-failed", "a.service", "b.service"}} {
		errb.Reset()
		if code := doCMMonitor(args, &out, &errb); code != 2 || !strings.Contains(errb.String(), "one unit") {
			t.Fatalf("%v: %d %s", args, code, errb.String())
		}
	}
}

func TestCMMonitorRun(t *testing.T) {
	cfg, err := cmmonitor.ParseConfig([]string{"--engine", "/tmp/no-such-sax-engine.sock", "--listen", "", "--root", t.TempDir()},
		func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	var errb bytes.Buffer
	if code := cmMonitorRun(ctx, cfg, "h", &errb); code != 0 || !strings.Contains(errb.String(), "no webhook configured") {
		t.Fatalf("%d %s", code, errb.String())
	}
	cfg.Listen = "256.0.0.1:1"
	cfg.Webhooks = []cmmonitor.Webhook{{URL: "https://h.example.test/secret", Format: cmmonitor.FormatJSON}}
	errb.Reset()
	if code := cmMonitorRun(context.Background(), cfg, "h", &errb); code != 1 || strings.Contains(errb.String(), "secret") {
		t.Fatalf("%d %s", code, errb.String())
	}
}
