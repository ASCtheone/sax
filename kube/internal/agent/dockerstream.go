package agent

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// multiplexed is the Content-Type of a stream that carries stdout and
// stderr in frames.
const multiplexed = "application/vnd.docker.multiplexed-stream"

func (d *dockerEngine) Logs(ctx context.Context, id string, o LogOptions) (io.ReadCloser, error) {
	q := url.Values{"stdout": {"1"}, "stderr": {"1"}, "follow": {boolStr(o.Follow)}, "timestamps": {boolStr(o.Timestamps)}}
	if o.Tail >= 0 {
		q.Set("tail", strconv.Itoa(o.Tail))
	}
	if !o.Since.IsZero() {
		q.Set("since", strconv.FormatInt(o.Since.Unix(), 10))
	}
	resp, err := d.do(ctx, http.MethodGet, "/containers/"+id+"/logs", q, nil, "")
	if err != nil {
		return nil, err
	}
	if resp.Header.Get("Content-Type") != multiplexed {
		return resp.Body, nil
	}
	pr, pw := io.Pipe()
	go func() {
		err := demux(resp.Body, pw, pw)
		resp.Body.Close()
		pw.CloseWithError(err)
	}()
	return readCloser{pr, func() error { pr.Close(); return resp.Body.Close() }}, nil
}

type readCloser struct {
	io.Reader
	close func() error
}

func (r readCloser) Close() error { return r.close() }

func boolStr(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// demux splits a multiplexed stream: each frame is a header (its stream,
// 3 zero bytes, its length) and its bytes.
func demux(r io.Reader, stdout, stderr io.Writer) error {
	var h [8]byte
	for {
		if _, err := io.ReadFull(r, h[:]); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		w := stdout
		if h[0] == 2 {
			w = stderr
		}
		if w == nil {
			w = io.Discard
		}
		if _, err := io.CopyN(w, r, int64(binary.BigEndian.Uint32(h[4:]))); err != nil {
			return err
		}
	}
}

// ExecStream creates the exec, starts it on a connection taken over from
// HTTP (as the docker CLI does), copies the streams, and reads its exit
// code.
func (d *dockerEngine) ExecStream(ctx context.Context, id string, x ExecRequest) (int, error) {
	var ex struct{ ID string }
	cfg := map[string]any{"Cmd": x.Cmd, "Tty": x.Tty, "AttachStdin": x.Stdin != nil,
		"AttachStdout": x.Stdout != nil, "AttachStderr": x.Stderr != nil}
	if err := d.call(ctx, http.MethodPost, "/containers/"+id+"/exec", nil, cfg, &ex); err != nil {
		return -1, err
	}
	conn, br, err := d.hijack(ctx, "/exec/"+ex.ID+"/start", map[string]any{"Detach": false, "Tty": x.Tty})
	if err != nil {
		return -1, err
	}
	if err := d.pipe(ctx, conn, br, x, "/exec/"+ex.ID+"/resize"); err != nil {
		return -1, err
	}
	return d.execExit(ctx, ex.ID)
}

// Attach takes over a connection to the container's own streams, as
// docker attach does, and copies them until the container ends.
func (d *dockerEngine) Attach(ctx context.Context, id string, x ExecRequest) error {
	q := url.Values{"stream": {"1"}, "stdin": {boolStr(x.Stdin != nil)}, "stdout": {boolStr(x.Stdout != nil)}, "stderr": {boolStr(x.Stderr != nil)}}
	conn, br, err := d.hijack(ctx, "/containers/"+id+"/attach?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	return d.pipe(ctx, conn, br, x, "/containers/"+id+"/resize")
}

// pipe copies x's streams over a taken-over connection, and passes its
// terminal's size changes to resize, until the output ends or ctx does.
func (d *dockerEngine) pipe(ctx context.Context, conn net.Conn, br *bufio.Reader, x ExecRequest, resize string) error {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if x.Resize != nil {
		go func() {
			for sz := range x.Resize {
				q := url.Values{"h": {strconv.Itoa(int(sz.Height))}, "w": {strconv.Itoa(int(sz.Width))}}
				_ = d.call(ctx, http.MethodPost, resize, q, nil, nil)
			}
		}()
	}
	if x.Stdin != nil {
		go func() {
			_, _ = io.Copy(conn, x.Stdin)
			if cw, ok := conn.(interface{ CloseWrite() error }); ok {
				_ = cw.CloseWrite()
			}
		}()
	}
	var err error
	if x.Tty {
		out := x.Stdout
		if out == nil {
			out = io.Discard
		}
		_, err = io.Copy(out, br)
	} else {
		err = demux(br, x.Stdout, x.Stderr)
	}
	if err != nil && ctx.Err() == nil && !isClosed(err) {
		return err
	}
	return nil
}

func isClosed(err error) bool { return errorsIs(err, net.ErrClosed) }

// execExit waits for the exec to end and is its exit code.
func (d *dockerEngine) execExit(ctx context.Context, id string) (int, error) {
	for {
		var st struct {
			Running  bool
			ExitCode int
		}
		if err := d.call(ctx, http.MethodGet, "/exec/"+id+"/json", nil, nil, &st); err != nil {
			return -1, err
		}
		if !st.Running {
			return st.ExitCode, nil
		}
		select {
		case <-ctx.Done():
			return -1, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// hijack posts body to path asking to take the connection over, and is
// the connection, with what was read past the answer.
func (d *dockerEngine) hijack(ctx context.Context, path string, body any) (net.Conn, *bufio.Reader, error) {
	// no body at all without one: the engine passes whatever follows the
	// request (a JSON null, say) on to the container's stdin
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return nil, nil, err
		}
	}
	conn, err := d.dial(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("engine: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://engine/"+apiVersion+path, bytesReader(data))
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	if data != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "tcp")
	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, nil, fmt.Errorf("engine: %w", err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		return nil, nil, fmt.Errorf("engine: %w", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols && resp.StatusCode != http.StatusOK {
		defer conn.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		e := &apiError{Status: resp.StatusCode}
		if json.Unmarshal(b, e) != nil || e.Message == "" {
			e.Message = string(b)
		}
		return nil, nil, e
	}
	return conn, br, nil
}
