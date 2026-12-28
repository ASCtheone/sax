// Package fdstore keeps descriptors in systemd's file descriptor store
// (sd_notify FDSTORE=1), so they outlive the process: after a crash or a
// restart systemd passes them back (LISTEN_FDS, LISTEN_FDNAMES). The
// engine keeps its published ports' listening sockets there, so the
// kernel queues connections while it restarts instead of refusing them.
//
// Outside systemd (no NOTIFY_SOCKET) the store is disabled: Keep and
// Remove do nothing and Take finds nothing.
package fdstore

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// listenFDsStart is the first descriptor systemd passes (SD_LISTEN_FDS_START).
const listenFDsStart = 3

// maxName is systemd's limit on FDNAME.
const maxName = 255

// Store is the service's descriptor store.
type Store struct {
	sock string // NOTIFY_SOCKET; "" disables the store

	mu        sync.Mutex
	inherited map[string][]*os.File // passed back by systemd, not yet taken
}

// Open is the store of this process, with the descriptors systemd passed
// back. It clears LISTEN_* so children don't inherit them.
func Open() *Store {
	s := open(os.Getenv, os.Getpid(), func(fd int) *os.File {
		syscall.CloseOnExec(fd)
		return os.NewFile(uintptr(fd), "fdstore")
	})
	for _, k := range []string{"LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES"} {
		_ = os.Unsetenv(k)
	}
	return s
}

// open reads the environment: getenv, this process's pid, and file to
// wrap a passed descriptor.
func open(getenv func(string) string, pid int, file func(fd int) *os.File) *Store {
	s := &Store{sock: getenv("NOTIFY_SOCKET"), inherited: map[string][]*os.File{}}
	if getenv("LISTEN_PID") != strconv.Itoa(pid) {
		return s
	}
	n, err := strconv.Atoi(getenv("LISTEN_FDS"))
	if err != nil || n <= 0 {
		return s
	}
	names := strings.Split(getenv("LISTEN_FDNAMES"), ":")
	for i := range n {
		name := "unknown" // systemd's name for an unnamed descriptor
		if i < len(names) && names[i] != "" {
			name = names[i]
		}
		if f := file(listenFDsStart + i); f != nil {
			s.inherited[name] = append(s.inherited[name], f)
		}
	}
	return s
}

// Enabled reports whether descriptors are kept (running under systemd).
func (s *Store) Enabled() bool { return s.sock != "" }

// Take hands over a descriptor systemd passed back under name (nil if
// none); the caller owns it.
func (s *Store) Take(name string) *os.File {
	s.mu.Lock()
	defer s.mu.Unlock()
	fs := s.inherited[name]
	if len(fs) == 0 {
		return nil
	}
	f := fs[0]
	if len(fs) == 1 {
		delete(s.inherited, name)
	} else {
		s.inherited[name] = fs[1:]
	}
	return f
}

// Release closes the descriptors nobody took and removes them from the
// store; it returns their names.
func (s *Store) Release() []string {
	s.mu.Lock()
	left := s.inherited
	s.inherited = map[string][]*os.File{}
	s.mu.Unlock()
	var names []string
	for name, fs := range left {
		for _, f := range fs {
			_ = f.Close()
		}
		_ = s.Remove(name)
		names = append(names, name)
	}
	return names
}

// Keep stores a duplicate of f under name; f stays the caller's.
func (s *Store) Keep(name string, f *os.File) error {
	if err := validName(name); err != nil {
		return err
	}
	if !s.Enabled() {
		return nil
	}
	return withFD(f, func(fd int) error { return s.notify("FDSTORE=1\nFDNAME="+name, fd) })
}

// withFD runs fn with f's descriptor. Unlike f.Fd, it leaves the
// descriptor non-blocking: the flag is shared with the socket's other
// descriptors, and a blocking listener would hang its Accept and Close.
func withFD(f *os.File, fn func(fd int) error) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return fmt.Errorf("fdstore: %w", err)
	}
	var ferr error
	if err := rc.Control(func(fd uintptr) { ferr = fn(int(fd)) }); err != nil {
		return fmt.Errorf("fdstore: %w", err)
	}
	return ferr
}

// Ready tells systemd the service is up (READY=1), for a Type=notify
// unit: units ordered after it start only once it serves. Outside
// systemd it does nothing.
func (s *Store) Ready() error { return s.state("READY=1") }

// Stopping tells systemd the service is shutting down (STOPPING=1).
func (s *Store) Stopping() error { return s.state("STOPPING=1") }

// state sends a state change, when running under systemd.
func (s *Store) state(msg string) error {
	if !s.Enabled() {
		return nil
	}
	return s.notify(msg, -1)
}

// Remove drops every descriptor stored under name.
func (s *Store) Remove(name string) error {
	if err := validName(name); err != nil {
		return err
	}
	if !s.Enabled() {
		return nil
	}
	return s.notify("FDSTOREREMOVE=1\nFDNAME="+name, -1)
}

// validName is systemd's rule for FDNAME: 1–255 printable characters, no
// colon (LISTEN_FDNAMES' separator).
func validName(name string) error {
	if name == "" || len(name) > maxName {
		return fmt.Errorf("fdstore: name %q: 1 to %d characters", name, maxName)
	}
	for _, c := range name {
		if c < ' ' || c > '~' || c == ':' {
			return fmt.Errorf("fdstore: name %q: printable ASCII without ':'", name)
		}
	}
	return nil
}

// notify sends msg to systemd, with fd when fd >= 0.
func (s *Store) notify(msg string, fd int) error {
	sock, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return fmt.Errorf("fdstore: socket: %w", err)
	}
	defer syscall.Close(sock)
	syscall.CloseOnExec(sock)
	name := s.sock
	if strings.HasPrefix(name, "@") { // the abstract namespace
		name = "\x00" + name[1:]
	}
	var oob []byte
	if fd >= 0 {
		oob = syscall.UnixRights(fd)
	}
	if err := syscall.Sendmsg(sock, []byte(msg), oob, &syscall.SockaddrUnix{Name: name}, 0); err != nil {
		return fmt.Errorf("fdstore: notify %s: %w", s.sock, err)
	}
	return nil
}
