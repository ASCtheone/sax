package apiserver

import (
	"context"
	"net/http"
	"strconv"
	"sync"

	"k8s.io/apiserver/pkg/warning"
)

// headerWarnings records warnings (k8s.io/apiserver/pkg/warning's, as
// admission adds them) as the response's Warning headers, once each.
// Admission runs before the response is written, so the headers still
// go out.
type headerWarnings struct {
	mu   sync.Mutex
	h    http.Header
	seen map[string]bool
}

func (w *headerWarnings) AddWarning(agent, text string) {
	if text == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.seen[text] {
		return
	}
	w.seen[text] = true
	if agent == "" {
		agent = "-"
	}
	w.h.Add("Warning", "299 "+agent+" "+strconv.Quote(text))
}

// withWarnings is ctx with warnings recorded as w's headers.
func withWarnings(ctx context.Context, w http.ResponseWriter) context.Context {
	return warning.WithWarningRecorder(ctx, &headerWarnings{h: w.Header(), seen: map[string]bool{}})
}
