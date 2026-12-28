package cmmonitor

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// receiver is a fake webhook: it records what it gets and answers with
// the next status of codes (then 200).
type receiver struct {
	mu     sync.Mutex
	bodies []string
	heads  []http.Header
	codes  []int
	delay  time.Duration
	srv    *httptest.Server
}

func newReceiver(t *testing.T, codes ...int) *receiver {
	r := &receiver{codes: codes}
	r.srv = httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *receiver) serve(w http.ResponseWriter, req *http.Request) {
	b, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	r.bodies = append(r.bodies, string(b))
	r.heads = append(r.heads, req.Header.Clone())
	code := http.StatusOK
	if len(r.codes) > 0 {
		code, r.codes = r.codes[0], r.codes[1:]
	}
	delay := r.delay
	r.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-req.Context().Done():
		}
	}
	w.WriteHeader(code)
}

func (r *receiver) got() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.bodies...)
}

// url is the receiver's URL with a token-like path.
func (r *receiver) url() string { return r.srv.URL + "/hooks/T000/secret-token?key=k" }

var fastDelivery = Delivery{Timeout: time.Second, Attempts: 3, Backoff: 10 * time.Millisecond}

func TestDeliverySend(t *testing.T) {
	tests := []struct {
		name    string
		codes   []int
		wantErr bool
		calls   int
	}{
		{"ok", nil, false, 1},
		{"retry 500", []int{500, 502}, false, 3},
		{"retry 429", []int{429}, false, 2},
		{"gives up", []int{500, 500, 500}, true, 3},
		{"no retry on 404", []int{404}, true, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newReceiver(t, tt.codes...)
			w := Webhook{URL: r.url(), Format: FormatJSON}
			err := fastDelivery.Send(context.Background(), w, newAlert(KindDie, t0, "die: web", "boom"))
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v", err)
			}
			if err != nil && strings.Contains(err.Error(), "secret-token") {
				t.Fatalf("error leaks the URL: %v", err)
			}
			if n := len(r.got()); n != tt.calls {
				t.Fatalf("%d calls, want %d", n, tt.calls)
			}
		})
	}
}

func TestDeliveryTimeoutAndCancel(t *testing.T) {
	r := newReceiver(t)
	r.delay = time.Second
	d := Delivery{Timeout: 50 * time.Millisecond, Attempts: 2, Backoff: 10 * time.Millisecond}
	w := Webhook{URL: r.url(), Format: FormatJSON}
	err := d.Send(context.Background(), w, newAlert(KindDie, t0, "", ""))
	if err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("err = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := d.Send(ctx, w, newAlert(KindDie, t0, "", "")); err == nil {
		t.Fatal("cancelled send succeeded")
	}
	// nothing listening: a dial error, without the URL's path
	err = fastDelivery.Send(context.Background(), Webhook{URL: "http://127.0.0.1:1/x/secret-token", Format: FormatJSON}, newAlert(KindDie, t0, "", ""))
	if err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("err = %v", err)
	}
}

func TestNotifierDoesNotBlock(t *testing.T) {
	slow, fast := newReceiver(t), newReceiver(t)
	slow.delay = 2 * time.Second
	var logs atomic.Int64
	n := NewNotifier([]Webhook{{URL: slow.url(), Format: FormatJSON}, {URL: fast.url(), Format: FormatSlack}},
		Delivery{Timeout: 3 * time.Second, Attempts: 1}, func(string, ...any) { logs.Add(1) })
	ctx, cancel := context.WithCancel(context.Background())
	n.Start(ctx)
	start := time.Now()
	for i := 0; i < queueLen+5; i++ { // the slow queue fills up and drops
		n.Notify(newAlert(KindDie, t0, "die", "x"))
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatal("Notify waited for a webhook")
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(fast.got()) < queueLen && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(fast.got()) < queueLen {
		t.Fatalf("fast webhook got %d", len(fast.got()))
	}
	cancel()
	n.Wait()
	sent, _, dropped := n.Counts()
	if sent < int64(queueLen) || dropped == 0 {
		t.Fatalf("sent %d dropped %d", sent, dropped)
	}
}

func TestNotifierCountsFailures(t *testing.T) {
	r := newReceiver(t, 400)
	n := NewNotifier([]Webhook{{URL: r.url(), Format: FormatNtfy}}, fastDelivery, func(string, ...any) {})
	ctx, cancel := context.WithCancel(context.Background())
	n.Start(ctx)
	n.Notify(newAlert(KindOOM, t0, "oom", "x"))
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, failed, _ := n.Counts(); failed == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("failure not counted")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	n.Wait()
}

func TestSendTest(t *testing.T) {
	ok, bad := newReceiver(t), newReceiver(t, 403)
	res, err := SendTest(context.Background(), []Webhook{{URL: ok.url(), Format: FormatJSON}, {URL: bad.url(), Format: FormatJSON}}, fastDelivery, "srv1", t0)
	if err == nil || len(res) != 2 || res[0].Err != nil || res[1].Err == nil {
		t.Fatalf("%+v %v", res, err)
	}
	var a Alert
	if err := json.Unmarshal([]byte(ok.got()[0]), &a); err != nil || a.Kind != KindTest || a.Host != "srv1" {
		t.Fatalf("%+v %v", a, err)
	}
	if _, err := SendTest(context.Background(), nil, fastDelivery, "", t0); err != ErrNoWebhooks {
		t.Fatal(err)
	}
}

func TestSendUnitFailed(t *testing.T) {
	ok := newReceiver(t)
	res, err := SendUnitFailed(context.Background(), []Webhook{{URL: ok.url(), Format: FormatJSON}}, fastDelivery, "srv1", "sax-cmm-shop-backup.service", t0)
	if err != nil || len(res) != 1 || res[0].Err != nil {
		t.Fatalf("%+v %v", res, err)
	}
	var a Alert
	if err := json.Unmarshal([]byte(ok.got()[0]), &a); err != nil {
		t.Fatal(err)
	}
	if a.Kind != KindUnitFailed || a.Severity != SevCritical || a.Host != "srv1" ||
		!strings.Contains(a.Title, "sax-cmm-shop-backup.service") || !strings.Contains(a.Text, "journalctl -u sax-cmm-shop-backup.service") {
		t.Fatalf("%+v", a)
	}
	if _, err := SendUnitFailed(context.Background(), nil, fastDelivery, "", "x.service", t0); err != ErrNoWebhooks {
		t.Fatal(err)
	}
}
