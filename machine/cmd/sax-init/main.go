//go:build linux

// sax-init is PID 1 inside the spike VM. It mounts the basics, mounts the
// host workspace over virtio-fs at the same absolute path, tells the host it
// is ready over vsock, then runs one process per incoming vsock connection.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/mdlayher/vsock"
	"golang.org/x/sys/unix"

	"github.com/asc/sax/machine/proto"
)

const hostCID = 2

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "serve":
			serveMain(os.Args[2:])
			return
		case "wsl":
			os.Exit(wslMain(os.Args[2:]))
		case "dial":
			os.Exit(dialMain(os.Args[2:]))
		case "stop":
			os.Exit(stopMain())
		case "settime":
			os.Exit(settimeMain(os.Args[2:]))
		}
	}
	logf("sax-init starting (pid %d)", os.Getpid())
	_ = os.Setenv("PATH", guestPath) // the kernel starts PID 1 without one
	if os.Getpid() == 1 && os.Getenv(rootMovedEnv) == "" {
		if name := earlyCmdline("sax.root"); name != "" {
			if err := enterImage(name); err != nil {
				logf("enter root image %s (falling back): %v", name, err)
			}
		}
		if err := moveRootToTmpfs(); err != nil {
			logf("move root to tmpfs (continuing on initramfs): %v", err)
		}
	}
	if err := setup(); err != nil {
		logf("setup: %v", err)
	}
	steps := []struct {
		name string
		fn   func() error
	}{
		{"clock", setClock},
		{"etc", writeEtc},
		{"loopback", loopbackUp},
		{"cgroups", mountCgroups},
		{"data", mountData},
		{"network", setupNetwork},
		{"emulation", setupEmulation},
		{"docker", startDocker},
		{"cm", startCM},
		{"services", startServices},
	}
	for _, st := range steps {
		if err := st.fn(); err != nil {
			logf("%s: %v", st.name, err)
		}
	}
	go serveReaper() // after the steps: their one-shot commands are waited for already
	go serveForwards()
	ln, err := vsock.Listen(proto.ExecPort, nil)
	if err != nil {
		logf("listen vsock: %v", err)
		halt()
	}
	if err := hello(); err != nil {
		logf("hello: %v", err)
	}
	for {
		conn, err := ln.Accept()
		if err != nil {
			logf("accept: %v", err)
			continue
		}
		go serve(conn)
	}
}

func logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "[sax-init] "+format+"\n", args...)
}

type mount struct{ src, dst, fstype, data string }

func setup() error {
	mounts := []mount{
		{"proc", "/proc", "proc", ""},
		{"sysfs", "/sys", "sysfs", ""},
		{"devtmpfs", "/dev", "devtmpfs", ""},
		{"devpts", "/dev/pts", "devpts", "newinstance,ptmxmode=0666"},
		{"tmpfs", "/tmp", "tmpfs", ""},
		{"tmpfs", "/run", "tmpfs", ""},
	}
	for _, m := range mounts {
		if err := os.MkdirAll(m.dst, 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", m.dst, err)
		}
		if err := unix.Mount(m.src, m.dst, m.fstype, 0, m.data); err != nil {
			return fmt.Errorf("mount %s: %w", m.dst, err)
		}
	}
	_ = os.Remove("/dev/ptmx")
	_ = os.Symlink("pts/ptmx", "/dev/ptmx")
	_ = unix.Sethostname([]byte("saxvm"))
	return mountWorkspace()
}

// mountWorkspace mounts each virtio-fs share listed in the kernel cmdline as
// sax.mnt=ws0=/guest/path,ws1=/other:ro
func mountWorkspace() error {
	spec := cmdlineValue("sax.mnt")
	if spec == "" {
		return nil
	}
	var errs []error
	for _, entry := range strings.Split(spec, ",") {
		if err := mountShare(entry); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func mountShare(entry string) error {
	tag, target, ok := strings.Cut(entry, "=")
	if !ok || tag == "" || !strings.HasPrefix(target, "/") {
		return fmt.Errorf("bad sax.mnt entry %q", entry)
	}
	var flags uintptr
	if t, ro := strings.CutSuffix(target, ":ro"); ro {
		target, flags = t, unix.MS_RDONLY
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", target, err)
	}
	if err := unix.Mount(tag, target, "virtiofs", flags, ""); err != nil {
		return fmt.Errorf("mount %s at %s: %w", tag, target, err)
	}
	logf("mounted %s at %s (ro=%v)", tag, target, flags != 0)
	return nil
}

func cmdlineValue(key string) string {
	b, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return ""
	}
	for _, f := range strings.Fields(string(b)) {
		if v, ok := strings.CutPrefix(f, key+"="); ok {
			return v
		}
	}
	return ""
}

// hello dials the host so it can measure boot time and knows exec is ready.
func hello() error {
	var lastErr error
	for i := 0; i < 50; i++ {
		c, err := vsock.Dial(hostCID, proto.HelloPort, nil)
		if err == nil {
			defer c.Close()
			return proto.Write(c, proto.TypeOutput, []byte("ready"))
		}
		lastErr = err
		time.Sleep(20 * time.Millisecond)
	}
	return lastErr
}

func serve(conn io.ReadWriteCloser) {
	defer conn.Close()
	typ, payload, err := proto.Read(conn)
	if err != nil {
		return
	}
	switch typ {
	case proto.TypePowerOff:
		logf("power off requested")
		halt()
	case proto.TypeRequest:
		runProcess(conn, payload)
	}
}

func halt() {
	unix.Sync()
	_ = unix.Reboot(unix.LINUX_REBOOT_CMD_POWER_OFF)
	select {}
}

func runProcess(conn io.ReadWriteCloser, payload []byte) {
	req, err := decodeRequest(payload)
	if err != nil {
		_ = proto.Write(conn, proto.TypeError, []byte(err.Error()))
		return
	}
	cmd := buildCmd(req)
	var wmu sync.Mutex
	send := func(typ byte, b []byte) {
		wmu.Lock()
		defer wmu.Unlock()
		_ = proto.Write(conn, typ, b)
	}
	if req.TTY {
		err = runTTY(conn, cmd, req, send)
	} else {
		err = runPipes(conn, cmd, send)
	}
	if err != nil {
		send(proto.TypeError, []byte(err.Error()))
		return
	}
	send(proto.TypeExit, proto.ExitPayload(exitCode(cmd)))
}

func buildCmd(req proto.Request) *exec.Cmd {
	cmd := exec.Command(req.Argv[0], req.Argv[1:]...)
	env := map[string]string{"PATH": guestPath, "HOME": "/root", "TERM": "xterm-256color"}
	for k, v := range req.Env {
		env[k] = v
	}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Dir = req.Dir
	return cmd
}

func runTTY(conn io.Reader, cmd *exec.Cmd, req proto.Request, send func(byte, []byte)) error {
	size := &pty.Winsize{Rows: req.Size.Rows, Cols: req.Size.Cols}
	var ptmx *os.File
	err := startTracked(cmd, func() (err error) {
		ptmx, err = pty.StartWithSize(cmd, size)
		return err
	})
	if err != nil {
		return fmt.Errorf("start %v: %w", req.Argv, err)
	}
	defer ptmx.Close()
	go pumpInput(conn, ptmx, func(s proto.Size) {
		_ = pty.Setsize(ptmx, &pty.Winsize{Rows: s.Rows, Cols: s.Cols})
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		copyOut(ptmx, send)
	}()
	_ = cmd.Wait()
	untrack(cmd)
	_ = ptmx.Close()
	<-done
	return nil
}

func runPipes(conn io.Reader, cmd *exec.Cmd, send func(byte, []byte)) error {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("stdin pipe: %w", err)
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("output pipe: %w", err)
	}
	cmd.Stdout, cmd.Stderr = pw, pw
	err = startTracked(cmd, cmd.Start)
	pw.Close()
	if err != nil {
		pr.Close()
		return fmt.Errorf("start %v: %w", cmd.Args, err)
	}
	go pumpInput(conn, stdin, nil)
	copyOut(pr, send)
	_ = cmd.Wait()
	untrack(cmd)
	return nil
}

// pumpInput forwards stdin and resize frames from the host.
func pumpInput(conn io.Reader, w io.WriteCloser, resize func(proto.Size)) {
	for {
		typ, b, err := proto.Read(conn)
		if err != nil {
			_ = w.Close()
			return
		}
		switch typ {
		case proto.TypeStdin:
			if len(b) == 0 {
				_ = w.Close()
				continue
			}
			_, _ = w.Write(b)
		case proto.TypeResize:
			if s, err := decodeSize(b); err == nil && resize != nil {
				resize(s)
			}
		}
	}
}

func copyOut(r io.Reader, send func(byte, []byte)) {
	buf := make([]byte, 32*1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			send(proto.TypeOutput, append([]byte(nil), buf[:n]...))
		}
		if err != nil {
			return
		}
	}
}

func exitCode(cmd *exec.Cmd) int {
	if cmd.ProcessState == nil {
		return -1
	}
	if st, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && st.Signaled() {
		return 128 + int(st.Signal())
	}
	return cmd.ProcessState.ExitCode()
}
