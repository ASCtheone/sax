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
	out := make([]TestResult, 0, len(hooks))
	var errs []error
	for _, w := range hooks {
		err := d.Send(ctx, w, a)
		out = append(out, TestResult{Webhook: w, Err: err})
		errs = append(errs, err)
	}
	return out, errors.Join(errs...)
}
