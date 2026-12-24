package cmmonitor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// Delivery is how alerts are posted: per-attempt timeout, attempts, and
// the wait before the first retry (doubling after each).
type Delivery struct {
	Timeout  time.Duration
	Attempts int
	Backoff  time.Duration
	Client   *http.Client // nil: a default client
}

// DefaultDelivery: 10 s per attempt, 4 attempts, 2 s then 4 s then 8 s.
var DefaultDelivery = Delivery{Timeout: 10 * time.Second, Attempts: 4, Backoff: 2 * time.Second}

// errPermanent marks a refusal retrying won't fix (4xx but 408/429).
var errPermanent = errors.New("refused")

// Send posts a to w, retrying failures; it gives up when ctx ends.
func (d Delivery) Send(ctx context.Context, w Webhook, a Alert) error {
	attempts, wait := max(d.Attempts, 1), d.Backoff
	var err error
	for i := 0; i < attempts; i++ {
		if i > 0 {
			if serr := sleepCtx(ctx, wait); serr != nil {
				return fmt.Errorf("%s: %w (last: %v)", w, serr, err)
			}
			wait *= 2
		}
		if err = d.post(ctx, w, a); err == nil || errors.Is(err, errPermanent) {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("%s: %w", w, err)
	}
	return nil
}

// post makes one attempt.
func (d Delivery) post(ctx context.Context, w Webhook, a Alert) error {
	ctx, cancel := context.WithTimeout(ctx, d.Timeout)
	defer cancel()
	req, err := w.request(ctx, a)
	if err != nil {
		return err
	}
	client := d.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return scrubURLError(err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	switch c := resp.StatusCode; {
	case c >= 200 && c < 300:
		return nil
	case c >= 400 && c < 500 && c != http.StatusRequestTimeout && c != http.StatusTooManyRequests:
		return fmt.Errorf("%w: %s", errPermanent, resp.Status)
	default:
		return fmt.Errorf("HTTP %s", resp.Status)
	}
}

// scrubURLError drops the URL (and its token) from a client error.
func scrubURLError(err error) error {
	var ue interface{ Unwrap() error }
	if errors.As(err, &ue) {
		if inner := ue.Unwrap(); inner != nil {
			return inner
		}
	}
	return errors.New("request failed")
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Notifier delivers alerts to webhooks in the background: each webhook
// has its own queue and worker, so a slow one holds back neither the
// monitor nor the others. A full queue drops the alert (and counts it).
type Notifier struct {
	hooks    []Webhook
	delivery Delivery
	logf     func(string, ...any)
	queues   []chan Alert
	wg       sync.WaitGroup

	sent, failed, dropped atomic.Int64
}

// queueLen is how many alerts wait per webhook before new ones drop.
const queueLen = 64

// NewNotifier makes the notifier; Start runs its workers.
func NewNotifier(hooks []Webhook, d Delivery, logf func(string, ...any)) *Notifier {
	qs := make([]chan Alert, len(hooks))
	for i := range qs {
		qs[i] = make(chan Alert, queueLen)
	}
	return &Notifier{hooks: append([]Webhook(nil), hooks...), delivery: d, logf: logf, queues: qs}
}

// Start runs one worker per webhook until ctx ends.
func (n *Notifier) Start(ctx context.Context) {
	for i, w := range n.hooks {
		n.wg.Add(1)
		go n.work(ctx, w, n.queues[i])
	}
}

// Wait returns once the workers have stopped.
func (n *Notifier) Wait() { n.wg.Wait() }

func (n *Notifier) work(ctx context.Context, w Webhook, q <-chan Alert) {
	defer n.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case a := <-q:
			if err := n.delivery.Send(ctx, w, a); err != nil {
				n.failed.Add(1)
				n.logf("alert %s not delivered: %v", a.Kind, err)
				continue
			}
			n.sent.Add(1)
		}
	}
}

// Notify queues a for every webhook without waiting.
func (n *Notifier) Notify(a Alert) {
	n.logf("alert: %s: %s", a.Title, a.body())
	for i, q := range n.queues {
		select {
		case q <- a:
		default:
			n.dropped.Add(1)
			n.logf("alert %s dropped: the queue of %s is full", a.Kind, n.hooks[i])
		}
	}
}

// Counts returns alerts delivered, failed after retries, and dropped.
func (n *Notifier) Counts() (sent, failed, dropped int64) {
	return n.sent.Load(), n.failed.Load(), n.dropped.Load()
}
