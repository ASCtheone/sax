package proto

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteFrame(&buf, TypeStdout, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := WriteFrame(&buf, TypeStdin, nil); err != nil {
		t.Fatal(err)
	}
	typ, p, err := ReadFrame(&buf)
	if err != nil || typ != TypeStdout || string(p) != "hello" {
		t.Fatalf("got %d %q %v", typ, p, err)
	}
	typ, p, err = ReadFrame(&buf)
	if err != nil || typ != TypeStdin || len(p) != 0 {
		t.Fatalf("got %d %q %v", typ, p, err)
	}
	if _, _, err := ReadFrame(&buf); !errors.Is(err, io.EOF) {
		t.Fatalf("want EOF, got %v", err)
	}
}

func TestFrameTooBig(t *testing.T) {
	if err := WriteFrame(io.Discard, TypeStdout, make([]byte, MaxFrame+1)); err == nil {
		t.Fatal("write of an oversized frame succeeded")
	}
	hdr := []byte{TypeStdout, 0xff, 0xff, 0xff, 0xff}
	if _, _, err := ReadFrame(bytes.NewReader(hdr)); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("want too large, got %v", err)
	}
}

func TestFrameTruncated(t *testing.T) {
	var buf bytes.Buffer
	_ = WriteFrame(&buf, TypeStdout, []byte("hello"))
	short := buf.Bytes()[:buf.Len()-2]
	if _, _, err := ReadFrame(bytes.NewReader(short)); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("want unexpected EOF, got %v", err)
	}
}

func TestJSONAndCode(t *testing.T) {
	var buf bytes.Buffer
	req := Request{ID: "init", Args: []string{"/bin/sh", "-c", "true"}, TTY: true, Size: Size{Rows: 24, Cols: 80}}
	if err := WriteJSON(&buf, TypeRequest, req); err != nil {
		t.Fatal(err)
	}
	if err := WriteCode(&buf, TypeExit, 137); err != nil {
		t.Fatal(err)
	}
	typ, p, err := ReadFrame(&buf)
	if err != nil || typ != TypeRequest {
		t.Fatalf("got %d %v", typ, err)
	}
	var got Request
	if err := DecodeJSON(p, &got); err != nil || got.ID != "init" || len(got.Args) != 3 || !got.TTY || got.Size.Cols != 80 {
		t.Fatalf("got %+v %v", got, err)
	}
	typ, p, err = ReadFrame(&buf)
	if err != nil || typ != TypeExit {
		t.Fatalf("got %d %v", typ, err)
	}
	if c, err := Code(p); err != nil || c != 137 {
		t.Fatalf("code %d %v", c, err)
	}
	if _, err := Code([]byte{1, 2}); err == nil {
		t.Fatal("short code accepted")
	}
	if err := DecodeJSON([]byte("{"), &got); err == nil {
		t.Fatal("bad json accepted")
	}
}

func TestSetupValidate(t *testing.T) {
	ok := Setup{Mounts: []Mount{{Dest: "/data", Source: "m/0", Bind: true}, {Dest: "/proc", Type: "proc", Source: "proc"}}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := []Setup{
		{Mounts: []Mount{{Dest: "data", Source: "m/0", Bind: true}}},
		{Mounts: []Mount{{Dest: "/data", Source: "../etc", Bind: true}}},
		{Mounts: []Mount{{Dest: "/data", Source: "/etc", Bind: true}}},
		{Mounts: []Mount{{Dest: "/data", Type: ""}}},
		{Net: []Link{{MAC: "02:00:00:00:00:01"}}},
	}
	for i, s := range bad {
		if err := s.Validate(); err == nil {
			t.Errorf("case %d: invalid setup accepted", i)
		}
	}
}

func TestExitFrame(t *testing.T) {
	c, n, err := Exit(ExitBytes(137, 3))
	if err != nil || c != 137 || n != 3 {
		t.Fatalf("%d %d %v", c, n, err)
	}
	c, n, err = Exit([]byte{0, 0, 0, 7})
	if err != nil || c != 7 || n != 0 {
		t.Fatalf("bare code: %d %d %v", c, n, err)
	}
	if _, n, _ := Exit(ExitBytes(1, -5)); n != 0 {
		t.Fatalf("negative count %d", n)
	}
	if _, _, err := Exit([]byte{1, 2}); err == nil {
		t.Fatal("short frame accepted")
	}
}
