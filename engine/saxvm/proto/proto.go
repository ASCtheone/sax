// Package proto is the wire format between the saxvm shim on the host and
// the agent in the guest, over Cloud Hypervisor's hybrid vsock.
//
// Every message is a frame: type (1 byte) | length (4 bytes, big endian) |
// payload. The guest dials the host on HelloPort once it is up: that
// connection is the control channel (Setup, then PowerOff). The host dials
// the guest's ProcessPort once per process.
package proto

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	specs "github.com/opencontainers/runtime-spec/specs-go"
	"io"
	"path"
	"strings"
)

const (
	// HelloPort is the host port the guest dials when it is ready.
	HelloPort = 1024
	// ProcessPort is the guest port the host dials to run one process.
	ProcessPort = 1025
	// MaxFrame bounds a frame's payload, so neither side can be made to
	// allocate without limit.
	MaxFrame = 1 << 20
	// ShareTag is the virtio-fs tag of the directory the host shares.
	ShareTag = "sax"
	// RootfsDir is the container's root inside the shared directory.
	RootfsDir = "rootfs"
)

// Frame types.
const (
	TypeSetup    byte = 1  // host->guest, control: JSON Setup
	TypeOK       byte = 2  // guest->host: success (Started carries the pid)
	TypeError    byte = 3  // guest->host: failure text
	TypePowerOff byte = 4  // host->guest, control: shut down
	TypeRequest  byte = 5  // host->guest, process: JSON Request
	TypeStdin    byte = 6  // host->guest: raw bytes; empty payload is EOF
	TypeStdout   byte = 7  // guest->host: raw bytes (or the pty)
	TypeStderr   byte = 8  // guest->host: raw bytes
	TypeResize   byte = 9  // host->guest: JSON Size
	TypeSignal   byte = 10 // host->guest: 4-byte signal number
	TypeExit     byte = 11 // guest->host: 4-byte exit code, then (optional) 8-byte OOM kill count
	TypeOOM      byte = 12 // guest->host, control: 4-byte count of OOM kills so far
	TypeOnline   byte = 13 // host->guest, control: bring hotplugged CPUs and memory online
)

// Setup prepares the container's root in the guest.
type Setup struct {
	Hostname string  `json:"hostname,omitempty"`
	Readonly bool    `json:"readonly,omitempty"`
	Mounts   []Mount `json:"mounts,omitempty"`
	Net      []Link  `json:"net,omitempty"`
	// paths hidden (masked) or made read-only in the container
	Masked        []string `json:"masked,omitempty"`
	ReadonlyPaths []string `json:"readonlyPaths,omitempty"`
	// the container's seccomp profile, for every process in it
	Seccomp *specs.LinuxSeccomp `json:"seccomp,omitempty"`
	// Pod: the VM is a pod's and other containers join it (TypeAdd); the
	// guest keeps the share and runs each container chrooted in its root
	Pod bool `json:"pod,omitempty"`
}

// Mount is one OCI mount. A bind mount's Source is a path inside the shared
// directory; any other mount's Source is the device name (proc, tmpfs...).
type Mount struct {
	Dest    string   `json:"dest"`
	Type    string   `json:"type,omitempty"`
	Source  string   `json:"source,omitempty"`
	Options []string `json:"options,omitempty"`
	Bind    bool     `json:"bind,omitempty"`
}

// Link is one network interface the guest configures. MAC picks the
// virtio-net device; Name is what the container sees (eth0).
type Link struct {
	Name   string   `json:"name"`
	MAC    string   `json:"mac"`
	MTU    int      `json:"mtu,omitempty"`
	Addrs  []string `json:"addrs,omitempty"`  // CIDR, e.g. 172.18.0.2/16
	Routes []Route  `json:"routes,omitempty"` // in order
}

// Route is a route on a Link. An empty Dst is the default route.
type Route struct {
	Dst string `json:"dst,omitempty"`
	Gw  string `json:"gw,omitempty"`
}

// Request starts one process in the container.
type Request struct {
	ID string `json:"id"`
	// Container is the pod member the process runs in; "" is the VM's
	// own container (the sandbox's, in a pod VM)
	Container string   `json:"container,omitempty"`
	Args      []string `json:"args"`
	Env       []string `json:"env,omitempty"`
	Cwd       string   `json:"cwd,omitempty"`
	UID       uint32   `json:"uid"`
	GID       uint32   `json:"gid"`
	Groups    []uint32 `json:"groups,omitempty"`
	TTY       bool     `json:"tty,omitempty"`
	Size      Size     `json:"size"`

	// the process's limits, from the OCI spec
	Caps       *Caps    `json:"caps,omitempty"` // nil: every capability
	NoNewPrivs bool     `json:"noNewPrivs,omitempty"`
	Rlimits    []Rlimit `json:"rlimits,omitempty"`
	Umask      *uint32  `json:"umask,omitempty"`
}

// Caps are capability sets, by name (CAP_CHOWN...).
type Caps struct {
	Bounding    []string `json:"bounding,omitempty"`
	Effective   []string `json:"effective,omitempty"`
	Permitted   []string `json:"permitted,omitempty"`
	Inheritable []string `json:"inheritable,omitempty"`
	Ambient     []string `json:"ambient,omitempty"`
}

// Rlimit is a resource limit by name (RLIMIT_NOFILE...).
type Rlimit struct {
	Type string `json:"type"`
	Hard uint64 `json:"hard"`
	Soft uint64 `json:"soft"`
}

// Size is a terminal size.
type Size struct {
	Rows uint16 `json:"rows"`
	Cols uint16 `json:"cols"`
}

// Validate refuses a Setup the guest must not act on: relative destinations
// and bind sources that leave the shared directory.
func (s Setup) Validate() error {
	for _, m := range s.Mounts {
		if !path.IsAbs(m.Dest) {
			return fmt.Errorf("mount destination %q is not absolute", m.Dest)
		}
		if m.Bind {
			if !localPath(m.Source) {
				return fmt.Errorf("bind source %q is outside the shared directory", m.Source)
			}
			continue
		}
		if m.Type == "" {
			return fmt.Errorf("mount at %s has no type", m.Dest)
		}
	}
	for _, p := range append(append([]string{}, s.Masked...), s.ReadonlyPaths...) {
		if !path.IsAbs(p) {
			return fmt.Errorf("masked or read-only path %q is not absolute", p)
		}
	}
	for _, l := range s.Net {
		if l.Name == "" || l.MAC == "" {
			return errors.New("network link needs a name and a MAC")
		}
	}
	return nil
}

// within reports whether the relative path p is dir or under it.
func within(p, dir string) bool {
	c := path.Clean(p)
	return c == dir || strings.HasPrefix(c, dir+"/")
}

func localPath(p string) bool {
	if p == "" || path.IsAbs(p) {
		return false
	}
	c := path.Clean(p)
	return c != ".." && !strings.HasPrefix(c, "../")
}

// WriteFrame writes one frame.
func WriteFrame(w io.Writer, typ byte, payload []byte) error {
	if len(payload) > MaxFrame {
		return fmt.Errorf("frame of %d bytes is too large", len(payload))
	}
	hdr := make([]byte, 5, 5+len(payload))
	hdr[0] = typ
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(payload)))
	_, err := w.Write(append(hdr, payload...))
	return err
}

// ReadFrame reads one frame. A clean EOF before the header is io.EOF.
func ReadFrame(r io.Reader) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:])
	if n > MaxFrame {
		return 0, nil, fmt.Errorf("frame of %d bytes is too large", n)
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(r, p); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return 0, nil, err
	}
	return hdr[0], p, nil
}

// WriteJSON writes v as a JSON frame.
func WriteJSON(w io.Writer, typ byte, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return WriteFrame(w, typ, b)
}

// DecodeJSON decodes a JSON payload.
func DecodeJSON(p []byte, v any) error {
	if err := json.Unmarshal(p, v); err != nil {
		return fmt.Errorf("decode frame: %w", err)
	}
	return nil
}

// WriteCode writes a 4-byte number (an exit code or a signal).
func WriteCode(w io.Writer, typ byte, n int32) error {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(n))
	return WriteFrame(w, typ, b[:])
}

// Code decodes a 4-byte number.
// ExitBytes is an exit frame's payload: the exit code and the guest's OOM
// kills so far, so the host knows of an OOM kill before it reports the exit.
func ExitBytes(code int32, oomKills int64) []byte {
	b := make([]byte, 12)
	binary.BigEndian.PutUint32(b, uint32(code))
	binary.BigEndian.PutUint64(b[4:], uint64(oomKills))
	return b
}

// Exit reads an exit frame's payload (a bare code too).
func Exit(p []byte) (code int32, oomKills int64, err error) {
	switch len(p) {
	case 4:
		code, err = Code(p)
		return code, 0, err
	case 12:
		n := int64(binary.BigEndian.Uint64(p[4:]))
		if n < 0 {
			n = 0
		}
		return int32(binary.BigEndian.Uint32(p)), n, nil
	}
	return 0, 0, fmt.Errorf("exit frame of %d bytes", len(p))
}

func Code(p []byte) (int32, error) {
	if len(p) != 4 {
		return 0, fmt.Errorf("code frame of %d bytes", len(p))
	}
	return int32(binary.BigEndian.Uint32(p)), nil
}
