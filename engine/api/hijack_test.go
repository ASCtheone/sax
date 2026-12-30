package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/errs"
)

func (f *fakeContainers) AttachContainer(ctx context.Context, ref string, o AttachOptions, open OpenStreams) error {
	if ref == "halfclose" {
		st, err := open(true)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, st.Stdin) // client half-closes
		select {
		case <-ctx.Done():
			_, _ = io.WriteString(st.Stdout, "cancelled")
		case <-time.After(100 * time.Millisecond):
			_, _ = io.WriteString(st.Stdout, "still-attached")
		}
		return nil
	}
	if ref == "stopped" {
		return errs.Conflict("You cannot attach to a stopped container, start it first")
	}
	st, err := open(f.tty)
	if err != nil {
		return err
	}
	f.record(fmt.Sprintf("attach %s stdin=%v stream=%v", ref, o.Stdin, o.Stream))
	line, _ := bufio.NewReader(st.Stdin).ReadString('\n')
	_, _ = io.WriteString(st.Stdout, "echo:"+line)
	_, _ = io.WriteString(st.Stderr, "err\n")
	return nil
}

func (f *fakeContainers) ResizeContainer(_ context.Context, ref string, h, w uint) error {
	f.record(fmt.Sprintf("resize %s %dx%d", ref, h, w))
	return nil
}

func (f *fakeContainers) CreateExec(_ context.Context, ref string, req container.ExecCreateRequest) (container.ExecCreateResponse, error) {
	if len(req.Cmd) == 0 {
		return container.ExecCreateResponse{}, errs.Invalid("No exec command specified")
	}
	f.record("exec-create " + ref + " " + strings.Join(req.Cmd, " "))
	return container.ExecCreateResponse{ID: "e1"}, nil
}

func (f *fakeContainers) StartExec(_ context.Context, id string, o ExecStartOptions, open OpenStreams) error {
	if id == "missing" {
		return errs.NotFound("No such exec instance: missing")
	}
	if o.Detach {
		f.record("exec-start-detached " + id)
		return nil
	}
	st, err := open(true)
	if err != nil {
		return err
	}
	_, _ = io.WriteString(st.Stdout, "exec-out\n")
	return nil
}

func (f *fakeContainers) InspectExec(_ context.Context, id string) (container.ExecInspectResponse, error) {
	code := 3
	return container.ExecInspectResponse{ID: id, ExitCode: &code}, nil
}

func (f *fakeContainers) ResizeExec(_ context.Context, id string, h, w uint) error {
	f.record(fmt.Sprintf("exec-resize %s %dx%d", id, h, w))
	return nil
}

// rawRequest sends an upgrade request and returns the status line and the
// connection positioned after the headers.
func rawRequest(t *testing.T, addr, method, path, body string) (string, *bufio.Reader, net.Conn) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nContent-Length: %d\r\n\r\n%s", method, path, len(body), body)
	br := bufio.NewReader(conn)
	status, _ := br.ReadString('\n')
	for {
		l, err := br.ReadString('\n')
		if err != nil || l == "\r\n" {
			break
		}
	}
	return strings.TrimSpace(status), br, conn
}

func TestAttachHijack(t *testing.T) {
	fc := &fakeContainers{}
	srv := httptest.NewServer(containersServer(fc))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	status, br, conn := rawRequest(t, addr, http.MethodPost, "/v1.56/containers/web/attach?stream=1&stdin=1&stdout=1&stderr=1", "")
	if status != "HTTP/1.1 101 UPGRADED" {
		t.Fatalf("status = %q", status)
	}
	fmt.Fprint(conn, "hi\n")
	rest, _ := io.ReadAll(br)
	frames := demux(t, rest)
	if len(frames) != 2 || frames[0] != "1:echo:hi\n" || frames[1] != "2:err\n" {
		t.Fatalf("frames = %q", frames)
	}
	if fc.calls[0] != "attach web stdin=true stream=true" {
		t.Fatalf("calls = %v", fc.calls)
	}

	fc.tty = true
	_, br, conn = rawRequest(t, addr, http.MethodPost, "/containers/web/attach?stream=1&stdin=1&stdout=1", "")
	fmt.Fprint(conn, "yo\n")
	if rest, _ := io.ReadAll(br); string(rest) != "echo:yo\nerr\n" {
		t.Fatalf("tty stream = %q", rest)
	}

	resp, err := http.Post(srv.URL+"/containers/stopped/attach?stream=1", "", nil)
	if err != nil || resp.StatusCode != http.StatusConflict {
		t.Fatalf("attach stopped = %v %v", resp.StatusCode, err)
	}
}

func TestExecEndpoints(t *testing.T) {
	fc := &fakeContainers{}
	srv := httptest.NewServer(containersServer(fc))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	resp, err := http.Post(srv.URL+"/containers/web/exec", "application/json", strings.NewReader(`{"Cmd":["ls","-l"],"Tty":true}`))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("exec create = %v %v", resp.StatusCode, err)
	}
	var created container.ExecCreateResponse
	_ = json.NewDecoder(resp.Body).Decode(&created)
	if created.ID != "e1" {
		t.Fatalf("id = %q", created.ID)
	}
	if resp, _ := http.Post(srv.URL+"/containers/web/exec", "application/json", strings.NewReader(`{}`)); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("exec without cmd = %d", resp.StatusCode)
	}
	if resp, _ := http.Post(srv.URL+"/containers/web/exec", "application/json", strings.NewReader(`{`)); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad exec json = %d", resp.StatusCode)
	}

	status, br, _ := rawRequest(t, addr, http.MethodPost, "/exec/e1/start", `{"Tty":true}`)
	if rest, _ := io.ReadAll(br); status != "HTTP/1.1 101 UPGRADED" || string(rest) != "exec-out\n" {
		t.Fatalf("exec start = %q %q", status, rest)
	}
	if resp, _ := http.Post(srv.URL+"/exec/e1/start", "application/json", strings.NewReader(`{"Detach":true}`)); resp.StatusCode != http.StatusOK {
		t.Fatalf("detached start = %d", resp.StatusCode)
	}
	if resp, _ := http.Post(srv.URL+"/exec/missing/start", "application/json", strings.NewReader(`{}`)); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing exec = %d", resp.StatusCode)
	}
	if resp, _ := http.Post(srv.URL+"/exec/e1/start", "application/json", strings.NewReader(`{`)); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad start json = %d", resp.StatusCode)
	}
	r, _ := http.Get(srv.URL + "/exec/e1/json")
	var insp container.ExecInspectResponse
	_ = json.NewDecoder(r.Body).Decode(&insp)
	if insp.ExitCode == nil || *insp.ExitCode != 3 {
		t.Fatalf("exec inspect = %+v", insp)
	}
	for path, code := range map[string]int{
		"/exec/e1/resize?h=40&w=120":       http.StatusOK,
		"/exec/e1/resize?h=x&w=1":          http.StatusBadRequest,
		"/containers/web/resize?h=24&w=80": http.StatusOK,
		"/containers/web/resize?h=24":      http.StatusBadRequest,
		"/exec/e1/bogus":                   http.StatusNotFound,
	} {
		if resp, _ := http.Post(srv.URL+path, "", nil); resp.StatusCode != code {
			t.Errorf("POST %s = %d, want %d", path, resp.StatusCode, code)
		}
	}
	want := []string{"exec-create web ls -l", "exec-start-detached e1", "exec-resize e1 40x120", "resize web 24x80"}
	for _, w := range want {
		found := false
		for _, c := range fc.calls {
			found = found || c == w
		}
		if !found {
			t.Errorf("missing call %q in %v", w, fc.calls)
		}
	}
}

func TestPathCut(t *testing.T) {
	if id, act, ok := pathCut("/exec/abc/start", "/exec/"); id != "abc" || act != "start" || !ok {
		t.Fatalf("got %q %q %v", id, act, ok)
	}
	if id, act, ok := pathCut("/exec/abc", "/exec/"); id != "abc" || act != "" || ok {
		t.Fatalf("got %q %q %v", id, act, ok)
	}
}

func TestAttachHalfCloseKeepsContext(t *testing.T) {
	srv := httptest.NewServer(containersServer(&fakeContainers{}))
	defer srv.Close()
	_, br, conn := rawRequest(t, strings.TrimPrefix(srv.URL, "http://"), http.MethodPost, "/containers/halfclose/attach?stream=1&stdout=1", "")
	_ = conn.(*net.TCPConn).CloseWrite()
	if rest, _ := io.ReadAll(br); string(rest) != "still-attached" {
		t.Fatalf("half-close cancelled the session: %q", rest)
	}
}

// A declared request body is not the container's stdin: a client that
// sends one (a JSON null, say) must not have it read by the process.
func TestAttachDiscardsRequestBody(t *testing.T) {
	fc := &fakeContainers{tty: true}
	srv := httptest.NewServer(containersServer(fc))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	for _, body := range []string{"null", "{}\n"} {
		_, br, conn := rawRequest(t, addr, http.MethodPost, "/containers/web/attach?stream=1&stdin=1&stdout=1", body)
		fmt.Fprint(conn, "hi\n")
		if rest, _ := io.ReadAll(br); string(rest) != "echo:hi\nerr\n" {
			t.Fatalf("body %q: stream = %q", body, rest)
		}
	}
}

func TestAttachRejectsLargeBody(t *testing.T) {
	srv := httptest.NewServer(containersServer(&fakeContainers{tty: true}))
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/containers/web/attach?stream=1", "text/plain", strings.NewReader(strings.Repeat("x", maxAuthBody+1)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}
