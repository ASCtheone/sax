package shim

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/asc/sax/engine/saxvm/plan"
	"github.com/asc/sax/engine/saxvm/proto"
)

// agentEnd answers each control request with answer(typ, payload), routed
// the way readControl does.
func newCaller(t *testing.T, answer func(typ byte, b []byte) (byte, []byte, bool)) (*ctlCaller, chan struct{}) {
	t.Helper()
	host, guest := net.Pipe()
	t.Cleanup(func() { host.Close(); guest.Close() })
	replies := make(chan ctlReply, 1)
	done := make(chan struct{})
	go func() {
		for {
			typ, b, err := proto.ReadFrame(guest)
			if err != nil {
				return
			}
			if rt, rb, ok := answer(typ, b); ok {
				routeReply(replies, rt, rb)
			}
		}
	}()
	return &ctlCaller{ctl: host, wmu: &sync.Mutex{}, replies: replies, done: done, timeout: 200 * time.Millisecond}, done
}

func TestCtlCaller(t *testing.T) {
	var got []proto.Member
	c, _ := newCaller(t, func(typ byte, b []byte) (byte, []byte, bool) {
		var m proto.Member
		_ = json.Unmarshal(b, &m)
		got = append(got, m)
		switch m.ID {
		case "bad":
			return proto.TypeError, []byte("no such root"), true
		case "silent":
			return 0, nil, false
		}
		return proto.TypeOK, nil, true
	})
	ctx := context.Background()
	if err := c.call(ctx, proto.TypeAdd, proto.Member{ID: "m1", Dir: "c/0"}); err != nil {
		t.Fatal(err)
	}
	if err := c.call(ctx, proto.TypeAdd, proto.Member{ID: "bad"}); err == nil || err.Error() != "no such root" {
		t.Fatal(err)
	}
	if err := c.call(ctx, proto.TypeAdd, proto.Member{ID: "silent"}); err == nil || !strings.Contains(err.Error(), "didn't answer") {
		t.Fatal(err)
	}
	// a stale answer (here: one sent unasked) isn't taken for the next one's
	routeReply(c.replies, proto.TypeError, []byte("stale"))
	if err := c.call(ctx, proto.TypeRemove, proto.Member{ID: "m1"}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got[0].Dir != "c/0" {
		t.Fatalf("got %+v", got)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := c.call(cctx, proto.TypeAdd, proto.Member{ID: "silent"}); err != context.Canceled {
		t.Fatal(err)
	}
}

func TestCtlCallerVMGone(t *testing.T) {
	c, done := newCaller(t, func(byte, []byte) (byte, []byte, bool) { return 0, nil, false })
	close(done)
	if err := c.call(context.Background(), proto.TypeAdd, proto.Member{ID: "m"}); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Fatal(err)
	}
	c.ctl.Close()
	if err := c.call(context.Background(), proto.TypeAdd, proto.Member{ID: "m"}); err == nil || !strings.Contains(err.Error(), "reach") {
		t.Fatal(err)
	}
}

func TestRouteReplyDropsUnasked(t *testing.T) {
	replies := make(chan ctlReply, 1)
	routeReply(replies, proto.TypeOK, nil)
	routeReply(replies, proto.TypeError, []byte("x")) // dropped, never blocks
	if r := <-replies; r.typ != proto.TypeOK {
		t.Fatal(r)
	}
}

func TestGroupID(t *testing.T) {
	write := func(ann map[string]string) string {
		dir := t.TempDir()
		b, _ := json.Marshal(specs.Spec{Annotations: ann})
		if err := os.WriteFile(filepath.Join(dir, "config.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	if got := groupID(write(nil), "c1"); got != "c1" {
		t.Error(got)
	}
	if got := groupID(write(map[string]string{plan.SandboxAnnotation: "c1"}), "c1"); got != "c1" {
		t.Error(got)
	}
	if got := groupID(write(map[string]string{plan.SandboxAnnotation: "sb"}), "c2"); got != "sb" {
		t.Error(got)
	}
	if got := groupID(t.TempDir(), "c3"); got != "c3" {
		t.Error(got)
	}
}
