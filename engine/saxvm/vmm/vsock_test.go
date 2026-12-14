package vmm

import (
	"bufio"
	"context"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
)

// fakeVMM answers one CONNECT with reply, then echoes.
func fakeVMM(t *testing.T, reply string) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "v.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		line, _ := bufio.NewReader(io.LimitReader(c, 32)).ReadString('\n')
		if !strings.HasPrefix(line, "CONNECT 1025") {
			return
		}
		_, _ = io.WriteString(c, reply)
		_, _ = io.Copy(c, c)
	}()
	return sock
}

func TestDial(t *testing.T) {
	sock := fakeVMM(t, "OK 1073741824\nhello")
	c, err := Dial(context.Background(), sock, 1025)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	buf := make([]byte, 5)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "hello" {
		t.Fatalf("bytes after the handshake: %q %v", buf, err)
	}
}

func TestDialRefused(t *testing.T) {
	if _, err := Dial(context.Background(), fakeVMM(t, "NO\n"), 1025); err == nil {
		t.Fatal("refused handshake accepted")
	}
	if _, err := Dial(context.Background(), fakeVMM(t, strings.Repeat("x", 100)), 1025); err == nil {
		t.Fatal("endless handshake line accepted")
	}
	if _, err := Dial(context.Background(), filepath.Join(t.TempDir(), "none"), 1025); err == nil {
		t.Fatal("missing socket accepted")
	}
}

func TestListen(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "v.sock")
	l, err := Listen(sock, 1024)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if got := l.Addr().String(); got != sock+"_1024" {
		t.Fatalf("addr %s", got)
	}
}
