package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBackupRestore(t *testing.T) {
	e, out, errOut := testEnv(t, "sxk")
	ready := make(chan string, 1)
	e.Ready = func(url string) { ready <- url }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- Run(ctx, []string{"server", "--controllers=false"}, e) }()
	var url string
	select {
	case url = <-ready:
	case code := <-done:
		t.Fatalf("server exited %d: %s", code, errOut.String())
	case <-time.After(10 * time.Second):
		t.Fatal("server not ready")
	}
	// the admin's kubeconfig, at the port the test server got
	kc := filepath.Join(e.DataDir, kubeconfigFile)
	data, err := os.ReadFile(kc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kc, []byte(strings.ReplaceAll(string(data), "https://127.0.0.1:6443", url)), 0o600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "backup.db")
	if code := Run(context.Background(), []string{"backup", file}, e); code != 0 || !strings.Contains(out.String(), "backed up the store at revision") {
		t.Fatalf("backup: %d %q %q", code, out.String(), errOut.String())
	}
	// a kubeconfig that isn't the admin's is refused; so is no file
	e2, _, errOut2 := testEnv(t, "sxk")
	if code := Run(context.Background(), []string{"backup", "--kubeconfig", "/nonexistent", file}, e2); code != 1 || !strings.Contains(errOut2.String(), "no kubeconfig") {
		t.Fatalf("no kubeconfig: %d %q", code, errOut2.String())
	}
	if code := Run(context.Background(), []string{"backup"}, e2); code != 2 {
		t.Fatalf("no file: %d", code)
	}
	// not while the server runs
	if code := Run(context.Background(), []string{"restore", file}, e); code != 1 || !strings.Contains(errOut.String(), "stop it first") {
		t.Fatalf("restore while running: %d %q", code, errOut.String())
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("server did not stop")
	}
	if code := Run(context.Background(), []string{"restore", file}, e); code != 0 || !strings.Contains(out.String(), "the one it replaced is") ||
		!strings.Contains(out.String(), "a control plane of one") {
		t.Fatalf("restore: %d %q %q", code, out.String(), errOut.String())
	}
	// the server starts again on the restored store, with a new Raft log
	ctx, cancel = context.WithCancel(context.Background())
	done = make(chan int, 1)
	go func() { done <- Run(ctx, []string{"server", "--controllers=false"}, e) }()
	select {
	case <-ready:
	case code := <-done:
		t.Fatalf("server exited after the restore %d: %s", code, errOut.String())
	case <-time.After(15 * time.Second):
		t.Fatal("server not ready after the restore")
	}
	cancel()
	<-done
	if code := Run(context.Background(), []string{"restore", "/nonexistent"}, e); code != 1 {
		t.Fatalf("restore of nothing: %d", code)
	}
	if code := Run(context.Background(), []string{"restore"}, e); code != 2 {
		t.Fatal("restore without a file")
	}
}
