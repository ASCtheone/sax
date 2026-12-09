//go:build darwin

package main

import (
	"bufio"
	"encoding/json"
	"io"
	"log"
	"net"
	"strings"
	"testing"

	"github.com/asc/sax/machine/proto"
)

func TestParsePort(t *testing.T) {
	tests := []struct {
		in      string
		want    portSpec
		wantErr bool
	}{
		{in: "8080", want: portSpec{"127.0.0.1", 8080, 8080}},
		{in: "8080:80", want: portSpec{"127.0.0.1", 8080, 80}},
		{in: "0.0.0.0:8080:80", want: portSpec{"0.0.0.0", 8080, 80}},
		{in: "[::1]:8080:80", want: portSpec{"::1", 8080, 80}},
		{in: "[::1]:8080", want: portSpec{"::1", 8080, 8080}},
		{in: "0", wantErr: true},
		{in: "70000", wantErr: true},
		{in: "8080:0", wantErr: true},
		{in: "abc", wantErr: true},
		{in: "host:8080:80", wantErr: true},
		{in: "1:2:3:4", wantErr: true},
		{in: "[::1:8080", wantErr: true},
		{in: "", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := parsePort(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && got != tt.want {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestPortListRejectsDuplicateHostPort(t *testing.T) {
	var l portList
	if err := l.Set("8080:80"); err != nil {
		t.Fatal(err)
	}
	if err := l.Set("8080:81"); err == nil {
		t.Fatal("duplicate host port accepted")
	}
	if err := l.Set("0.0.0.0:8080:81"); err != nil {
		t.Fatalf("same port on another IP rejected: %v", err)
	}
}

// fakeGuest plays sax-init's forward service over net.Pipe, echoing upper-cased bytes.
type fakeGuest struct{ refuse bool }

func (g fakeGuest) dialGuest() (net.Conn, error) {
	host, guest := net.Pipe()
	go func() {
		defer guest.Close()
		typ, b, err := proto.Read(guest)
		if err != nil || typ != proto.TypeConnect {
			return
		}
		var c proto.Connect
		if json.Unmarshal(b, &c) != nil || c.Port != 80 || g.refuse {
			_ = proto.Write(guest, proto.TypeError, []byte("connection refused"))
			return
		}
		_ = proto.Write(guest, proto.TypeOutput, []byte("ok"))
		line, _ := bufio.NewReader(guest).ReadString('\n')
		_, _ = io.WriteString(guest, strings.ToUpper(line))
	}()
	return host, nil
}

func TestForwarderEndToEnd(t *testing.T) {
	ports := portList{{HostIP: "127.0.0.1", HostPort: freePort(t), GuestPort: 80}}
	f, err := startForwards(ports, fakeGuest{}, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	defer f.close()
	c, err := net.Dial("tcp", ports[0].hostAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := io.WriteString(c, "hello vm\n"); err != nil {
		t.Fatal(err)
	}
	got, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if got != "HELLO VM\n" {
		t.Fatalf("got %q", got)
	}
}

func TestForwarderGuestRefusesClosesClient(t *testing.T) {
	ports := portList{{HostIP: "127.0.0.1", HostPort: freePort(t), GuestPort: 80}}
	f, err := startForwards(ports, fakeGuest{refuse: true}, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	defer f.close()
	c, err := net.Dial("tcp", ports[0].hostAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if n, err := c.Read(make([]byte, 1)); err == nil {
		t.Fatalf("expected EOF, read %d bytes", n)
	}
}

func TestStartForwardsFailsOnBusyPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	busy := uint16(ln.Addr().(*net.TCPAddr).Port)
	ports := portList{{HostIP: "127.0.0.1", HostPort: busy, GuestPort: 80}}
	if _, err := startForwards(ports, fakeGuest{}, log.New(io.Discard, "", 0)); err == nil {
		t.Fatal("expected bind error on busy port")
	}
}

func freePort(t *testing.T) uint16 {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return uint16(ln.Addr().(*net.TCPAddr).Port)
}
