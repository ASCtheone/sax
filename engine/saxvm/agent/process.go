//go:build linux

package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/asc/sax/engine/saxvm/proto"
	"github.com/asc/sax/engine/saxvm/seccomp"
	"github.com/containerd/console"
	securejoin "github.com/cyphar/filepath-securejoin"
	"golang.org/x/sys/unix"
)

const defaultPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// process runs one Request on conn: it answers TypeOK with the pid (or
// TypeError), relays stdin, resize and signal frames in, output frames out,
// and ends with TypeExit.
type process struct {
	conn    io.ReadWriter
	root    string
	filter  *seccomp.Filter
	lastCap int
	// closeAfterStart is the helper's end of the spec pipe
	closeAfterStart *os.File
	// init is the container's first process: when it exits, everything
	// else in the VM is killed, as the kernel does to a PID namespace
	init bool
	// sys is an init-mode container's namespaces: the init makes them,
	// an exec joins them
	sys *initNS
	// joined is set for an exec that starts in the init's namespaces
	joined bool
	// started is called once the helper has started (or failed to)
	afterStart func()
	wmu        sync.Mutex
}

// drainTimeout bounds reading output after the process has exited: a child
// it left running may hold the pipe.
const drainTimeout = 2 * time.Second

func (p *process) send(typ byte, b []byte) {
	p.wmu.Lock()
	defer p.wmu.Unlock()
	_ = proto.WriteFrame(p.conn, typ, b)
}

func (p *process) fail(err error) { p.send(proto.TypeError, []byte(err.Error())) }

// run serves the request; it returns once the process has exited and its
// output is sent.
func (p *process) run(req proto.Request) {
	cmd, err := p.command(req)
	if err != nil {
		p.fail(err)
		return
	}
	defer p.closeSpec() // if it never started
	defer p.startDone() // if the start never came
	if req.TTY {
		err = p.runTTY(cmd, req.Size)
	} else {
		err = p.runPipes(cmd)
	}
	if err != nil {
		p.fail(err)
	}
}

func (p *process) command(req proto.Request) (*exec.Cmd, error) {
	if len(req.Args) == 0 {
		return nil, errors.New("no command")
	}
	env := req.Env
	if !hasEnv(env, "PATH") {
		env = append(env, "PATH="+defaultPath)
	}
	exe, err := lookPath(p.root, req.Args[0], envValue(env, "PATH"))
	if err != nil {
		return nil, err
	}
	cwd := req.Cwd
	if cwd == "" {
		cwd = "/"
	}
	base := p.root
	if base == "" {
		base = "/"
	}
	if d, err := securejoin.SecureJoin(base, cwd); err == nil {
		_ = os.MkdirAll(d, 0o755)
	}
	if err := checkProc(); err != nil {
		return nil, err
	}
	req.Env, req.Cwd = env, cwd
	es := execSpec{Root: p.root, Path: exe, Req: req, LastCap: p.capLast(), Filter: p.filter}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	// the helper applies root, credentials and limits, then execs exe
	cmd := &exec.Cmd{Path: execSelf, Args: []string{execName}, ExtraFiles: []*os.File{r}}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	p.closeAfterStart = r
	if err := p.inNamespaces(cmd, &es); err != nil {
		r.Close()
		w.Close()
		p.closeAfterStart = nil
		return nil, err
	}
	spec, err := json.Marshal(es)
	if err != nil {
		r.Close()
		w.Close()
		p.closeAfterStart = nil
		p.startDone()
		return nil, err
	}
	go func() {
		_, _ = w.Write(spec) // EPIPE if the helper never starts
		w.Close()
	}()
	return cmd, nil
}

// inNamespaces makes cmd the init of an init-mode container, or an exec
// that joins its namespaces.
func (p *process) inNamespaces(cmd *exec.Cmd, es *execSpec) error {
	switch {
	case p.sys == nil:
		return nil
	case p.init:
		done, err := p.sys.prepareInit(cmd, es)
		if err != nil {
			return err
		}
		p.afterStart = done
		return nil
	default:
		if err := p.sys.prepareJoin(cmd, es); err != nil {
			return err
		}
		p.joined = true
		return nil
	}
}

// start starts the helper: an exec of an init-mode container in the
// init's PID namespace.
func (p *process) start(cmd *exec.Cmd) error {
	var err error
	if p.joined {
		err = p.sys.startIn(cmd)
	} else {
		err = startTracked(cmd)
	}
	p.startDone()
	return err
}

// startDone runs what waits for the helper's start (once).
func (p *process) startDone() {
	if p.afterStart != nil {
		p.afterStart()
		p.afterStart = nil
	}
}

// lookPath finds name in the container's root the way execvp would, and
// returns the path as the process will see it after chroot.
// closeSpec closes the agent's copy of the helper's spec pipe.
func (p *process) closeSpec() {
	if p.closeAfterStart != nil {
		p.closeAfterStart.Close()
		p.closeAfterStart = nil
	}
}

func (p *process) capLast() int {
	if p.lastCap > 0 {
		return p.lastCap
	}
	return lastCap()
}

// checkProc refuses to start a process unless /proc is procfs: the helper
// is /proc/self/exe, which a container could otherwise supply.
func checkProc() error {
	var st unix.Statfs_t
	if err := unix.Statfs("/proc/self", &st); err != nil {
		return fmt.Errorf("/proc: %w", err)
	}
	if st.Type != unix.PROC_SUPER_MAGIC {
		return errors.New("the container's /proc is not procfs")
	}
	return nil
}

func lookPath(root, name, pathEnv string) (string, error) {
	if strings.Contains(name, "/") {
		if !path.IsAbs(name) {
			return name, nil // relative to the working directory
		}
		return name, executable(root, name)
	}
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" || !path.IsAbs(dir) {
			continue
		}
		p := path.Join(dir, name)
		if executable(root, p) == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("exec: %q: executable file not found in $PATH", name)
}

func executable(root, p string) error {
	full, err := securejoin.SecureJoin(root, p)
	if err != nil {
		return err
	}
	fi, err := os.Stat(full)
	if err != nil {
		return fmt.Errorf("exec: %q: %w", p, errors.Unwrap(err))
	}
	if fi.IsDir() || fi.Mode()&0o111 == 0 {
		return fmt.Errorf("exec: %q: permission denied", p)
	}
	return nil
}

func (p *process) started(cmd *exec.Cmd) {
	p.send(proto.TypeOK, codeBytes(int32(cmd.Process.Pid)))
}

func (p *process) runPipes(cmd *exec.Cmd) error {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		outR.Close()
		outW.Close()
		return err
	}
	defer outR.Close()
	defer errR.Close()
	cmd.Stdout, cmd.Stderr = outW, errW
	err = p.start(cmd)
	p.closeSpec()
	outW.Close()
	errW.Close()
	if err != nil {
		return fmt.Errorf("start %s: %w", cmd.Args[0], err)
	}
	p.started(cmd)
	go p.pumpInput(cmd, stdin, nil)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); p.copyOut(outR, proto.TypeStdout) }()
	go func() { defer wg.Done(); p.copyOut(errR, proto.TypeStderr) }()
	status := p.reap(cmd)
	deadline := time.Now().Add(drainTimeout)
	_ = outR.SetReadDeadline(deadline)
	_ = errR.SetReadDeadline(deadline)
	wg.Wait()
	p.send(proto.TypeExit, proto.ExitBytes(int32(status), oomKills(vmstat)))
	return nil
}

// reap waits for cmd and, for the init, ends the rest of the VM's
// processes; it returns the exit code.
func (p *process) reap(cmd *exec.Cmd) int {
	_ = cmd.Wait()
	untrack(cmd)
	if p.init {
		killAll()
	}
	return exitCode(cmd.ProcessState)
}

// killAll ends every process in the VM but the agent (a variable for
// tests, which must not do that to the machine they run on).
var killAll = func() { _ = unix.Kill(-1, unix.SIGKILL) }

func (p *process) runTTY(cmd *exec.Cmd, size proto.Size) error {
	pty, slavePath, err := console.NewPty()
	if err != nil {
		return fmt.Errorf("pty: %w", err)
	}
	defer pty.Close()
	if size.Rows > 0 && size.Cols > 0 {
		_ = pty.Resize(console.WinSize{Height: size.Rows, Width: size.Cols})
	}
	slave, err := os.OpenFile(slavePath, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		return fmt.Errorf("pty: %w", err)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr.Setctty = true
	cmd.SysProcAttr.Ctty = 0
	err = p.start(cmd)
	p.closeSpec()
	slave.Close()
	if err != nil {
		return fmt.Errorf("start %s: %w", cmd.Args[0], err)
	}
	p.started(cmd)
	go p.pumpInput(cmd, ttyInput{pty}, func(s proto.Size) {
		_ = pty.Resize(console.WinSize{Height: s.Rows, Width: s.Cols})
	})
	done := make(chan struct{})
	go func() { defer close(done); p.copyOut(pty, proto.TypeStdout) }()
	status := p.reap(cmd)
	// the pty reads EIO once every holder of the slave is gone; a child
	// left holding it would keep it open, so stop reading after a drain
	select {
	case <-done:
	case <-time.After(drainTimeout):
	}
	_ = pty.Close()
	<-done
	p.send(proto.TypeExit, proto.ExitBytes(int32(status), oomKills(vmstat)))
	return nil
}

// ttyInput is a terminal's input: the end of stdin is an end-of-file
// character, as a terminal sends it, since closing the master would hang up
// the process and lose its output.
type ttyInput struct{ io.Writer }

func (t ttyInput) Close() error {
	_, err := t.Write([]byte{0x04})
	return err
}

// pumpInput relays the host's frames: stdin, resize, signals.
func (p *process) pumpInput(cmd *exec.Cmd, w io.WriteCloser, resize func(proto.Size)) {
	for {
		typ, b, err := proto.ReadFrame(p.conn)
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
			var s proto.Size
			if proto.DecodeJSON(b, &s) == nil && resize != nil {
				resize(s)
			}
		case proto.TypeSignal:
			if n, err := proto.Code(b); err == nil {
				if p.init && p.sys != nil {
					n = stopSignal(n, p.sys.runsSystemd())
				}
				deliver(cmd.Process.Pid, n)
			}
		}
	}
}

// deliver sends sig to pid, or to every process but the agent when sig is
// negative (a kill --all).
func deliver(pid int, sig int32) {
	if sig < 0 {
		_ = unix.Kill(-1, unix.Signal(-sig))
		return
	}
	_ = unix.Kill(pid, unix.Signal(sig))
}

func (p *process) copyOut(r io.Reader, typ byte) {
	buf := make([]byte, 32*1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			p.send(typ, append([]byte(nil), buf[:n]...))
		}
		if err != nil {
			return
		}
	}
}

func exitCode(ps *os.ProcessState) int {
	if ps == nil {
		return 255
	}
	if st, ok := ps.Sys().(syscall.WaitStatus); ok && st.Signaled() {
		return 128 + int(st.Signal())
	}
	return ps.ExitCode()
}

func codeBytes(n int32) []byte {
	return []byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}
}

func hasEnv(env []string, key string) bool {
	_, ok := lookupEnv(env, key)
	return ok
}

func envValue(env []string, key string) string {
	v, _ := lookupEnv(env, key)
	return v
}

func lookupEnv(env []string, key string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], key+"="); ok {
			return v, true
		}
	}
	return "", false
}
