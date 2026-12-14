package shim

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/asc/sax/engine/saxvm/proto"
	"github.com/containerd/fifo"
)

// startTimeout bounds the guest's answer to a process request.
const startTimeout = 10 * time.Second

// rproc is one process in the guest: its request, its stdio fifos on the
// host, and once started its vsock connection and exit.
type rproc struct {
	id       string
	req      proto.Request
	stdin    string
	stdout   string
	stderr   string
	terminal bool

	mu       sync.Mutex
	conn     net.Conn
	started  bool
	wmu      sync.Mutex
	oomKills atomic.Int64 // the guest's count when the process exited
	status   int
	exitedAt time.Time
	exited   chan struct{}
	closers  []io.Closer
	stdinR   io.ReadCloser
	exitSent sync.Once
}

func newProc(id string, req proto.Request, stdin, stdout, stderr string, terminal bool) *rproc {
	return &rproc{id: id, req: req, stdin: stdin, stdout: stdout, stderr: stderr, terminal: terminal, exited: make(chan struct{})}
}

// start opens the fifos, asks the guest to run the process and relays its
// stdio until it exits; onExit runs once it has.
func (p *rproc) start(ctx context.Context, dial func(context.Context) (net.Conn, error), onExit func(*rproc)) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started {
		return errors.New("already started")
	}
	if _, _, done := p.exit(); done {
		return errors.New("the process was killed before it started")
	}
	out, errw, in, err := p.openFifos(ctx)
	if err != nil {
		p.closeAll()
		return err
	}
	conn, err := dial(ctx)
	if err != nil {
		p.closeAll()
		return fmt.Errorf("reach the VM: %w", err)
	}
	if err := requestStart(conn, p.req); err != nil {
		conn.Close()
		p.closeAll()
		return err
	}
	p.conn, p.started = conn, true
	if in != nil {
		go p.pumpStdin(in)
	} else if !p.terminal {
		// no stdin: the process reads end-of-file, as from /dev/null
		// (in its own goroutine: the guest may be writing output first)
		go func() { _ = p.send(proto.TypeStdin, nil) }()
	}
	go p.relay(out, errw, onExit)
	return nil
}

func requestStart(conn net.Conn, req proto.Request) error {
	_ = conn.SetDeadline(time.Now().Add(startTimeout))
	defer conn.SetDeadline(time.Time{})
	if err := proto.WriteJSON(conn, proto.TypeRequest, req); err != nil {
		return fmt.Errorf("send the process: %w", err)
	}
	typ, b, err := proto.ReadFrame(conn)
	if err != nil {
		return fmt.Errorf("start the process: %w", err)
	}
	switch typ {
	case proto.TypeOK:
		return nil
	case proto.TypeError:
		return errors.New(string(b))
	default:
		return fmt.Errorf("start the process: unexpected frame %d", typ)
	}
}

func (p *rproc) openFifos(ctx context.Context) (out, errw io.Writer, in io.ReadCloser, err error) {
	open := func(path string, flag int) (io.ReadWriteCloser, error) {
		if path == "" {
			return nil, nil
		}
		f, err := fifo.OpenFifo(ctx, path, flag, 0)
		if err != nil {
			return nil, fmt.Errorf("open %s: %w", path, err)
		}
		p.closers = append(p.closers, f)
		return f, nil
	}
	o, err := open(p.stdout, syscall.O_WRONLY)
	if err != nil {
		return nil, nil, nil, err
	}
	e, err := open(p.stderr, syscall.O_WRONLY)
	if err != nil {
		return nil, nil, nil, err
	}
	i, err := open(p.stdin, syscall.O_RDONLY|syscall.O_NONBLOCK)
	if err != nil {
		return nil, nil, nil, err
	}
	if o != nil {
		out = o
	}
	if e != nil {
		errw = e
	}
	if i != nil {
		in = i
		p.stdinR = i
	}
	return out, errw, in, nil
}

func (p *rproc) closeAll() {
	for _, c := range p.closers {
		c.Close()
	}
	p.closers = nil
}

func (p *rproc) send(typ byte, b []byte) error {
	p.wmu.Lock()
	defer p.wmu.Unlock()
	return proto.WriteFrame(p.conn, typ, b)
}

func (p *rproc) pumpStdin(in io.Reader) {
	buf := make([]byte, 32*1024)
	for {
		n, err := in.Read(buf)
		if n > 0 {
			if p.send(proto.TypeStdin, append([]byte(nil), buf[:n]...)) != nil {
				return
			}
		}
		if err != nil {
			// (in its own goroutine: the guest may be writing output first)
			go func() { _ = p.send(proto.TypeStdin, nil) }()
			return
		}
	}
}

// relay writes the guest's output to the fifos until the exit frame, or
// until the connection drops (the VM is gone: exit 255).
func (p *rproc) relay(out, errw io.Writer, onExit func(*rproc)) {
	status := 255
	for {
		typ, b, err := proto.ReadFrame(p.conn)
		if err != nil {
			break
		}
		switch typ {
		case proto.TypeStdout:
			if out != nil {
				_, _ = out.Write(b)
			}
		case proto.TypeStderr:
			if errw != nil {
				_, _ = errw.Write(b)
			}
		case proto.TypeExit:
			if c, n, err := proto.Exit(b); err == nil {
				status = int(c)
				p.oomKills.Store(n)
			}
		}
		if typ == proto.TypeExit {
			break
		}
	}
	p.finish(status)
	if onExit != nil {
		onExit(p)
	}
}

func (p *rproc) finish(status int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-p.exited:
		return
	default:
	}
	p.status, p.exitedAt = status, time.Now()
	p.closeAll()
	if p.conn != nil {
		p.conn.Close()
	}
	close(p.exited)
}

// exit is the status and time once exited, and whether it has.
func (p *rproc) exit() (int, time.Time, bool) {
	select {
	case <-p.exited:
		return p.status, p.exitedAt, true
	default:
		return 0, time.Time{}, false
	}
}

func (p *rproc) isStarted() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.started
}

// signal sends sig to the process, or to every process in the VM.
func (p *rproc) signal(sig uint32, all bool) error {
	if _, _, done := p.exit(); done || !p.isStarted() {
		return errProcessDone
	}
	n := int32(sig)
	if all {
		n = -n
	}
	var b [4]byte
	b[0], b[1], b[2], b[3] = byte(n>>24), byte(n>>16), byte(n>>8), byte(n)
	return p.send(proto.TypeSignal, b[:])
}

func (p *rproc) resize(rows, cols uint32) error {
	if !p.isStarted() {
		return errProcessDone
	}
	return proto.WriteJSON(lockedWriter{p}, proto.TypeResize, proto.Size{Rows: uint16(rows), Cols: uint16(cols)})
}

func (p *rproc) closeStdin() {
	if !p.isStarted() {
		return
	}
	if p.stdinR != nil {
		p.stdinR.Close() // ends pumpStdin, which sends EOF
		return
	}
	_ = p.send(proto.TypeStdin, nil)
}

// lockedWriter writes a whole frame under the process's write lock.
type lockedWriter struct{ p *rproc }

func (w lockedWriter) Write(b []byte) (int, error) {
	w.p.wmu.Lock()
	defer w.p.wmu.Unlock()
	return w.p.conn.Write(b)
}

var errProcessDone = errors.New("process already finished")
