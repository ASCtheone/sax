package cli

import (
	"bytes"
	"strings"
	"sync"
	"testing"

	"k8s.io/klog/v2"
)

func TestLogKlogTo(t *testing.T) {
	var a, b bytes.Buffer
	var wg sync.WaitGroup
	for range 4 { // concurrent commands: no race on klog's logger
		wg.Add(1)
		go func() { defer wg.Done(); logKlogTo(&a); klog.Background().Info("quiet") }()
	}
	wg.Wait()
	logKlogTo(&a)
	klog.Background().Error(nil, "first")
	logKlogTo(&b)
	klog.Background().Error(nil, "second")
	if !strings.Contains(a.String(), "first") || strings.Contains(a.String(), "second") || !strings.Contains(b.String(), "second") || strings.Contains(a.String(), "quiet") {
		t.Fatalf("a %q b %q", a.String(), b.String())
	}
}
