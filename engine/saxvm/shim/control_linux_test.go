//go:build linux

package shim

import (
	"net"
	"testing"
	"time"

	"github.com/asc/sax/engine/saxvm/proto"
)

// The host acts only on rising OOM counts from the guest, and the reader
// ends when the connection closes.
func TestReadControl(t *testing.T) {
	host, guest := net.Pipe()
	g := &vmGuest{ctl: host, oom: make(chan struct{}, 1)}
	done := make(chan struct{})
	go func() { g.readControl(); close(done) }()
	for _, f := range []struct {
		typ byte
		b   []byte
	}{
		{proto.TypeOOM, codeBytes(3)},
		{proto.TypeOOM, codeBytes(1)},    // lower: ignored
		{proto.TypeOOM, []byte{1}},       // malformed: ignored
		{proto.TypeStdout, codeBytes(9)}, // other types: ignored
	} {
		if err := proto.WriteFrame(guest, f.typ, f.b); err != nil {
			t.Fatal(err)
		}
	}
	guest.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("reader did not end")
	}
	if n := g.oomCount.Load(); n != 3 {
		t.Fatalf("count %d", n)
	}
	select {
	case <-g.oom:
	default:
		t.Fatal("no OOM notice")
	}
}

func codeBytes(n int32) []byte { return []byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)} }
