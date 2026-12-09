//go:build darwin

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"golang.org/x/term"

	"github.com/asc/sax/machine/proto"
)

// execDialer opens one stream to sax-init's exec service: vsock directly,
// or the daemon's agent.sock relay.
type execDialer func() (net.Conn, error)

func (m *machine) dialExec() (net.Conn, error) { return m.sock.Connect(proto.ExecPort) }

func (m *machine) run(argv []string, dir string, in io.Reader, out io.Writer) (int, error) {
	return runExec(m.dialExec, argv, dir, in, out)
}

func (m *machine) interactive(argv []string, dir string) int {
	return interactiveExec(m.dialExec, argv, dir)
}

// runExec executes argv in the guest without a TTY, streaming output to out.
func runExec(dial execDialer, argv []string, dir string, in io.Reader, out io.Writer) (int, error) {
	c, err := dial()
	if err != nil {
		return -1, fmt.Errorf("connect exec: %w", err)
	}
	defer c.Close()
	var wmu sync.Mutex
	if err := proto.WriteJSON(c, proto.TypeRequest, proto.Request{Argv: argv, Dir: dir}); err != nil {
		return -1, fmt.Errorf("send request: %w", err)
	}
	go forwardStdin(c, &wmu, in)
	return readUntilExit(c, out)
}

// interactiveExec runs argv in a guest PTY wired to the local terminal.
func interactiveExec(dial execDialer, argv []string, dir string) int {
	c, err := dial()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sax-machine: connect exec:", err)
		return 1
	}
	defer c.Close()
	fd := int(os.Stdin.Fd())
	req := proto.Request{Argv: argv, Dir: dir, TTY: true, Size: termSize(fd),
		Env: map[string]string{"TERM": envOr("TERM", "xterm-256color")}}
	var wmu sync.Mutex
	if err := proto.WriteJSON(c, proto.TypeRequest, req); err != nil {
		fmt.Fprintln(os.Stderr, "sax-machine:", err)
		return 1
	}
	if term.IsTerminal(fd) {
		if old, err := term.MakeRaw(fd); err == nil {
			defer term.Restore(fd, old)
		}
		go forwardResize(c, &wmu, fd)
	}
	go forwardStdin(c, &wmu, os.Stdin)
	code, err := readUntilExit(c, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sax-machine:", err)
		return 1
	}
	return code
}

func readUntilExit(c io.Reader, out io.Writer) (int, error) {
	for {
		typ, b, err := proto.Read(c)
		if err != nil {
			return -1, fmt.Errorf("read from guest: %w", err)
		}
		switch typ {
		case proto.TypeOutput:
			_, _ = out.Write(b)
		case proto.TypeExit:
			return proto.ExitCode(b), nil
		case proto.TypeError:
			return -1, fmt.Errorf("guest: %s", b)
		}
	}
}

func forwardStdin(c io.Writer, mu *sync.Mutex, in io.Reader) {
	buf := make([]byte, 32*1024)
	for {
		n, err := in.Read(buf)
		if n > 0 {
			mu.Lock()
			werr := proto.Write(c, proto.TypeStdin, buf[:n])
			mu.Unlock()
			if werr != nil {
				return
			}
		}
		if err != nil {
			mu.Lock()
			_ = proto.Write(c, proto.TypeStdin, nil)
			mu.Unlock()
			return
		}
	}
}

func forwardResize(c io.Writer, mu *sync.Mutex, fd int) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGWINCH)
	for range ch {
		b, _ := json.Marshal(termSize(fd))
		mu.Lock()
		err := proto.Write(c, proto.TypeResize, b)
		mu.Unlock()
		if err != nil {
			return
		}
	}
}

func termSize(fd int) proto.Size {
	w, h, err := term.GetSize(fd)
	if err != nil {
		return proto.Size{Rows: 24, Cols: 80}
	}
	return proto.Size{Rows: uint16(h), Cols: uint16(w)}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
