package shim

import (
	"context"
	"net"
	"path/filepath"
	"testing"
	"time"

	taskv2 "github.com/containerd/containerd/api/runtime/task/v2"
	taskAPI "github.com/containerd/containerd/api/runtime/task/v3"
	"github.com/containerd/ttrpc"
)

// Both containerd 1.x (task v2) and 2.x (task v3) clients reach the service.
func TestRegisterTaskBothVersions(t *testing.T) {
	h := newHarness(t)
	h.create(&taskAPI.CreateTaskRequest{ID: "c1", Bundle: bundle(t, "sleep")})
	srv, err := ttrpc.NewServer()
	if err != nil {
		t.Fatal(err)
	}
	registerTask(srv, h.s)
	sock := filepath.Join(shortTemp(t), "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(context.Background(), l) }()
	defer srv.Close()
	dial := func() *ttrpc.Client {
		c, err := net.Dial("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		return ttrpc.NewClient(c)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c2 := dial()
	defer c2.Close()
	st, err := taskv2.NewTTRPCTaskClient(c2).State(ctx, &taskv2.StateRequest{ID: "c1"})
	if err != nil || st.Pid != 4242 {
		t.Fatalf("v2 state %v %v", st, err)
	}
	c3 := dial()
	defer c3.Close()
	p, err := taskAPI.NewTTRPCTaskClient(c3).Pids(ctx, &taskAPI.PidsRequest{ID: "c1"})
	if err != nil || p.Processes[0].Pid != 4242 {
		t.Fatalf("v3 pids %v %v", p, err)
	}
}
