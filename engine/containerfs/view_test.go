package containerfs

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// plainView serves functions without a namespace, to test the loop.
func plainView() *View {
	v := &View{todo: make(chan future), done: make(chan error)}
	go v.serve()
	return v
}

func TestViewLoop(t *testing.T) {
	v := plainView()
	ctx := context.Background()
	boom := errors.New("boom")
	if err := v.Run(ctx, func() error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("run = %v", err)
	}
	var ran atomic.Bool
	if err := v.Go(ctx, func() { time.Sleep(20 * time.Millisecond); ran.Store(true) }); err != nil {
		t.Fatal(err)
	}
	if err := v.Close(); err != nil || !ran.Load() {
		t.Fatalf("close = %v, Go done = %t", err, ran.Load())
	}
	if v.Root() != "/" {
		t.Fatalf("root = %q", v.Root())
	}
}

func TestViewCancelled(t *testing.T) {
	v := plainView()
	block := make(chan struct{})
	_ = v.Go(context.Background(), func() { <-block }) // the thread is busy
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := v.Run(ctx, func() error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("run cancelled = %v", err)
	}
	if err := v.Go(ctx, func() {}); !errors.Is(err, context.Canceled) {
		t.Fatalf("go cancelled = %v", err)
	}
	close(block)
	_ = v.Close()
}
