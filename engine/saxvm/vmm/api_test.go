package vmm

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type apiCall struct {
	path string
	body map[string]int64
}

func fakeAPI(t *testing.T, status int) (*API, func() []apiCall) {
	t.Helper()
	sock := filepath.Join(shortDir(t), "api.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var calls []apiCall
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := apiCall{path: r.Method + " " + r.URL.Path}
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			_ = json.Unmarshal(b, &c.body)
		}
		mu.Lock()
		calls = append(calls, c)
		mu.Unlock()
		w.WriteHeader(status)
		if status != http.StatusNoContent {
			_, _ = w.Write([]byte("VM is not running\n"))
		}
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { srv.Close() })
	return NewAPI(sock), func() []apiCall { mu.Lock(); defer mu.Unlock(); return append([]apiCall{}, calls...) }
}

func TestAPI(t *testing.T) {
	a, calls := fakeAPI(t, http.StatusNoContent)
	ctx := context.Background()
	for _, err := range []error{a.Pause(ctx), a.Resume(ctx), a.Resize(ctx, 3, 512), a.Resize(ctx, 0, 0), a.Resize(ctx, 0, 256)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	got := calls()
	want := []string{"PUT /api/v1/vm.pause", "PUT /api/v1/vm.resume", "PUT /api/v1/vm.resize", "PUT /api/v1/vm.resize"}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for i, w := range want {
		if got[i].path != w {
			t.Fatalf("call %d: %s", i, got[i].path)
		}
	}
	if got[2].body["desired_vcpus"] != 3 || got[2].body["desired_ram"] != 512<<20 {
		t.Fatalf("%+v", got[2].body)
	}
	if _, ok := got[3].body["desired_vcpus"]; ok || got[3].body["desired_ram"] != 256<<20 {
		t.Fatalf("%+v", got[3].body)
	}
}

func TestAPIError(t *testing.T) {
	a, _ := fakeAPI(t, http.StatusInternalServerError)
	err := a.Pause(context.Background())
	if err == nil || !strings.Contains(err.Error(), "VM is not running") {
		t.Fatalf("%v", err)
	}
	if err := NewAPI(filepath.Join(shortDir(t), "none")).Resume(context.Background()); err == nil {
		t.Fatal("no socket accepted")
	}
}

func TestMemoryArg(t *testing.T) {
	if got := memoryArg(Config{MemoryMiB: 512, MaxMemoryMiB: 4000}); got != "size=512M,shared=on,hotplug_method=virtio-mem,hotplug_size=3456M" {
		t.Fatal(got)
	}
	if got := memoryArg(Config{MemoryMiB: 512, MaxMemoryMiB: 600}); got != "size=512M,shared=on" {
		t.Fatal(got)
	}
}
