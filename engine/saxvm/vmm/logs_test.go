package vmm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCapLogs(t *testing.T) {
	dir := t.TempDir()
	defer func(c int64, i time.Duration) { logCap, logInterval = c, i }(logCap, logInterval)
	logCap, logInterval = 10, 10*time.Millisecond
	big := filepath.Join(dir, "console.log")
	if err := os.WriteFile(big, []byte(strings.Repeat("x", 100)+"tail end"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := consoleTail(dir); !strings.HasSuffix(got, "tail end)") {
		t.Fatalf("tail %q", got)
	}
	small := filepath.Join(dir, "virtiofsd.log")
	_ = os.WriteFile(small, []byte("ok"), 0o600)
	done := make(chan struct{})
	go capLogs(dir, done)
	deadline := time.Now().Add(2 * time.Second)
	for {
		fi, _ := os.Stat(big)
		if fi.Size() == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("log not capped")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(done)
	if fi, _ := os.Stat(small); fi.Size() != 2 {
		t.Fatal("small log changed")
	}
	if consoleTail(t.TempDir()) != "" {
		t.Fatal("tail of nothing")
	}
}
