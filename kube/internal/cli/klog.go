package cli

import (
	"io"
	"log/slog"
	"sync"
	"sync/atomic"

	"k8s.io/klog/v2"
)

// klogOut is where client-go's klog warnings and errors go. klog's logger
// is a global that client-go's goroutines read, so it is set once; each
// command points its output at its own writer.
var klogOut struct {
	once sync.Once
	w    atomic.Pointer[io.Writer]
}

type klogWriter struct{}

func (klogWriter) Write(b []byte) (int, error) {
	if w := klogOut.w.Load(); w != nil {
		return (*w).Write(b)
	}
	return len(b), nil
}

// logKlogTo sends klog's warnings and errors to w.
func logKlogTo(w io.Writer) {
	klogOut.w.Store(&w)
	klogOut.once.Do(func() {
		klog.SetSlogLogger(slog.New(slog.NewTextHandler(klogWriter{}, &slog.HandlerOptions{Level: slog.LevelWarn})))
	})
}
