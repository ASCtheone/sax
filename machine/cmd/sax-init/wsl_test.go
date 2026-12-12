//go:build linux

package main

import (
	"bytes"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
)

func TestRelay(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() { // echoes everything back in upper case after the client's EOF
		c, err := ln.Accept()
		if err != nil {
			return
		}
		b, _ := io.ReadAll(c)
		_, _ = c.Write([]byte(strings.ToUpper(string(b))))
		c.Close()
	}()
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := relay(conn.(*net.UnixConn), strings.NewReader("ping"), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "PING" {
		t.Fatalf("got %q", out.String())
	}
}

func TestBridgeName(t *testing.T) {
	if got := bridgeName("default"); got != "sax-default" {
		t.Fatal(got)
	}
	long := bridgeName("a-very-long-machine-name")
	if len(long) > 15 || long[:5] != "saxh-" || long == bridgeName("a-very-long-machine-nam3") {
		t.Fatalf("%q", long)
	}
}
