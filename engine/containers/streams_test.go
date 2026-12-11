package containers

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"time"
)

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("gone") }

func TestFanout(t *testing.T) {
	var f fanout
	var a, b bytes.Buffer
	ra := f.add(&a)
	f.add(&b)
	f.add(failWriter{})
	_, _ = f.Write([]byte("x"))
	ra()
	if n, err := f.Write([]byte("y")); n != 1 || err != nil {
		t.Fatal("fanout writes never fail")
	}
	if a.String() != "x" || b.String() != "xy" || len(f.subs) != 1 {
		t.Fatalf("a=%q b=%q subs=%d", a.String(), b.String(), len(f.subs))
	}
}

func TestHubStdin(t *testing.T) {
	var h hub
	got := make(chan string, 1)
	go func() {
		_ = h.writeStdin([]byte("early")) // before the container reads
		h.closeStdin()
	}()
	time.Sleep(10 * time.Millisecond)
	r := h.stdinReader()
	go func() { b, _ := io.ReadAll(r); got <- string(b) }()
	if s := <-got; s != "early" {
		t.Fatalf("stdin = %q", s)
	}
	if !h.stdinClosed() {
		t.Fatal("stdin should be closed")
	}
	h.resetStdin()
	if h.stdinClosed() {
		t.Fatal("reset must give a fresh pipe")
	}
	h.closeStdin()
	if b, _ := io.ReadAll(h.stdinReader()); len(b) != 0 {
		t.Fatal("closed before start: reader must see EOF at once")
	}
}

func TestParseDetachKeys(t *testing.T) {
	tests := map[string][]byte{"": {16, 17}, "ctrl-a,x": {1, 'x'}, "ctrl-@": {0}, "ctrl-[": {27}}
	for in, want := range tests {
		got, err := parseDetachKeys(in)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("parseDetachKeys(%q) = %v %v", in, got, err)
		}
	}
	for _, bad := range []string{"ctrl-1", "abc", "ctrl-"} {
		if _, err := parseDetachKeys(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestDetachScanner(t *testing.T) {
	d := &detachScanner{keys: []byte{16, 17}}
	out, det := d.scan([]byte("ab\x10"))
	if string(out) != "ab" || det {
		t.Fatalf("partial = %q %v", out, det)
	}
	out, det = d.scan([]byte("c"))
	if string(out) != "\x10c" || det {
		t.Fatalf("broken sequence must be forwarded: %q %v", out, det)
	}
	out, det = d.scan([]byte("x\x10\x10\x11"))
	if string(out) != "x\x10" || !det {
		t.Fatalf("detach = %q %v", out, det)
	}
}

func TestDetachScannerNoKeys(t *testing.T) {
	d := &detachScanner{}
	if out, det := d.scan([]byte("a\x10\x11b")); det || string(out) != "a\x10\x11b" {
		t.Fatalf("no keys = %q %v", out, det)
	}
}

func TestDetachScannerRepeatedPrefix(t *testing.T) {
	d := &detachScanner{keys: []byte("aab")}
	out, det := d.scan([]byte("xaaab"))
	if string(out) != "xa" || !det {
		t.Fatalf("got %q %v", out, det)
	}
}
