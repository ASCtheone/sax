// Package proto is the spike's host<->guest wire format over vsock.
//
// Every message is a frame: type (1 byte) | length (4 bytes, big endian) | payload.
// One vsock connection carries one process.
package proto

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"strings"
)

const (
	// HelloPort is the host port the guest dials once it is up (readiness signal).
	HelloPort = 1024
	// ExecPort is the guest port the host dials to run one process.
	ExecPort = 1025
	// ForwardPort is the guest port the host dials to reach a guest TCP port.
	// After a TypeConnect frame and an "ok" TypeOutput reply the stream is raw bytes.
	ForwardPort = 1026

	maxFrame = 1 << 20
)

// Frame types.
const (
	TypeRequest  byte = 1 // host->guest: JSON Request
	TypeStdin    byte = 2 // host->guest: raw bytes; empty payload = EOF
	TypeResize   byte = 3 // host->guest: JSON Size
	TypeOutput   byte = 4 // guest->host: raw bytes (stdout+stderr, or the pty)
	TypeExit     byte = 5 // guest->host: 4-byte exit code
	TypePowerOff byte = 6 // host->guest: shut the VM down
	TypeError    byte = 7 // guest->host: start failure text
	TypeConnect  byte = 8 // host->guest: JSON Connect, on ForwardPort
)

// Connect asks the guest to open a TCP connection to one of its own loopback
// ports, or (Path set) to a unix socket under /run.
type Connect struct {
	Port uint16 `json:"port,omitempty"`
	Path string `json:"path,omitempty"`
}

// Request starts one process in the guest.
type Request struct {
	Argv []string          `json:"argv"`
	Env  map[string]string `json:"env,omitempty"`
	Dir  string            `json:"dir,omitempty"`
	TTY  bool              `json:"tty"`
	Size Size              `json:"size"`
}

// Size is a terminal size.
type Size struct {
	Rows uint16 `json:"rows"`
	Cols uint16 `json:"cols"`
}

// Write sends one frame.
func Write(w io.Writer, typ byte, payload []byte) error {
	var hdr [5]byte
	hdr[0] = typ
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(payload) == 0 {
		return nil
	}
	_, err := w.Write(payload)
	return err
}

// WriteJSON sends v as a JSON frame.
func WriteJSON(w io.Writer, typ byte, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return Write(w, typ, b)
}

// Read receives one frame.
func Read(r io.Reader) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:])
	if n > maxFrame {
		return 0, nil, fmt.Errorf("frame too large: %d", n)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return 0, nil, err
	}
	return hdr[0], buf, nil
}

// ExitPayload encodes an exit code.
func ExitPayload(code int) []byte {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(int32(code)))
	return b[:]
}

// ExitCode decodes an exit code.
func ExitCode(b []byte) int {
	if len(b) < 4 {
		return -1
	}
	return int(int32(binary.BigEndian.Uint32(b)))
}

// SockRoot is the only guest directory a forwarded unix socket may live in.
const SockRoot = "/run/"

// ValidSockPath reports whether p is a clean absolute path under SockRoot.
func ValidSockPath(p string) bool {
	return path.IsAbs(p) && path.Clean(p) == p && strings.HasPrefix(p, SockRoot) && len(p) > len(SockRoot)
}
