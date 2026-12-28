package cmmonitor

import (
	"context"
	"errors"
	"time"
)

// TestResult is one webhook's answer to a test alert.
type TestResult struct {
	Webhook Webhook
	Err     error
}

// ErrNoWebhooks: there is nothing to send a test alert to.
var ErrNoWebhooks = errors.New("no webhook configured: --webhook URL or SAX_MONITOR_WEBHOOK")

// SendTest posts a test alert to each webhook, one after the other.
func SendTest(ctx context.Context, hooks []Webhook, d Delivery, host string, now time.Time) ([]TestResult, error) {
	if len(hooks) == 0 {
		return nil, ErrNoWebhooks
	}
	a := newAlert(KindTest, now, "test: sax cm monitor", "This is a test alert from sax cm monitor; alerts will arrive here.").withHost(host)
	res := sendAll(ctx, hooks, d, a)
	return res, joinErrs(res)
}

// SendUnitFailed posts to each webhook that the systemd unit failed: a
// unit's OnFailure=sax-alert@%n.service runs it, e.g. for a backup that
// failed after its retries.
func SendUnitFailed(ctx context.Context, hooks []Webhook, d Delivery, host, unit string, now time.Time) ([]TestResult, error) {
	if len(hooks) == 0 {
		return nil, ErrNoWebhooks
	}
	a := newAlert(KindUnitFailed, now, "failed: "+unit,
		unit+" failed. See journalctl -u "+unit+" for why.").withHost(host)
	res := sendAll(ctx, hooks, d, a)
	return res, joinErrs(res)
}

// sendAll posts a to each webhook, one after the other.
func sendAll(ctx context.Context, hooks []Webhook, d Delivery, a Alert) []TestResult {
	out := make([]TestResult, 0, len(hooks))
	for _, w := range hooks {
		out = append(out, TestResult{Webhook: w, Err: d.Send(ctx, w, a)})
	}
	return out
}

// joinErrs is the webhooks' errors joined (nil if all succeeded).
func joinErrs(res []TestResult) error {
	errs := make([]error, 0, len(res))
	for _, r := range res {
		errs = append(errs, r.Err)
	}
	return errors.Join(errs...)
}
