package buildkit

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	controlapi "github.com/moby/buildkit/api/services/control"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// fakeBuildkitd answers ListWorkers, records Solve and echoes sessions.
type fakeBuildkitd struct {
	controlapi.UnimplementedControlServer
	mu      sync.Mutex
	solved  *controlapi.SolveRequest
	session metadata.MD
	held    bool
}

func (f *fakeBuildkitd) ListWorkers(context.Context, *controlapi.ListWorkersRequest) (*controlapi.ListWorkersResponse, error) {
	return &controlapi.ListWorkersResponse{Record: nil}, nil
}

func (f *fakeBuildkitd) Solve(_ context.Context, r *controlapi.SolveRequest) (*controlapi.SolveResponse, error) {
	f.mu.Lock()
	f.solved = r
	f.mu.Unlock()
	if r.Ref == "fail" {
		return nil, status.Error(codes.InvalidArgument, "bad dockerfile")
	}
	return &controlapi.SolveResponse{ExporterResponse: map[string]string{"containerimage.digest": "sha256:abc"}}, nil
}

// Status streams three updates and fails (with a trailer), or for ref
// "hold" streams until the client goes, recording that it noticed.
func (f *fakeBuildkitd) Status(r *controlapi.StatusRequest, s controlapi.Control_StatusServer) error {
	if r.Ref == "hold" {
		_ = s.Send(&controlapi.StatusResponse{})
		<-s.Context().Done()
		f.mu.Lock()
		f.held = true
		f.mu.Unlock()
		return s.Context().Err()
	}
	for i := 0; i < 3; i++ {
		if err := s.Send(&controlapi.StatusResponse{}); err != nil {
			return err
		}
	}
	s.SetTrailer(metadata.Pairs("why", "gone"))
	return status.Error(codes.NotFound, "no such job")
}

func (f *fakeBuildkitd) Session(s controlapi.Control_SessionServer) error {
	md, _ := metadata.FromIncomingContext(s.Context())
	f.mu.Lock()
	f.session = md
	f.mu.Unlock()
	for {
		m, err := s.Recv()
		if err != nil {
			return nil
		}
		if err := s.Send(m); err != nil {
			return err
		}
	}
}

func startFake(t *testing.T) (*fakeBuildkitd, string) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "bk.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeBuildkitd{}
	srv := grpc.NewServer()
	controlapi.RegisterControlServer(srv, f)
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(srv.Stop)
	return f, "unix://" + sock
}

// grpcClient is a Control client whose connection the proxy serves, as a
// hijacked /grpc connection would be.
func grpcClient(t *testing.T, p *Proxy) controlapi.ControlClient {
	t.Helper()
	conn, err := grpc.NewClient("passthrough:///grpc", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			a, b := net.Pipe()
			go p.ServeGRPC(b)
			return a, nil
		}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return controlapi.NewControlClient(conn)
}

func TestProxyForwardsAndRewrites(t *testing.T) {
	f, addr := startFake(t)
	p, err := New(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	c := grpcClient(t, p)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := c.ListWorkers(ctx, &controlapi.ListWorkersRequest{}); err != nil {
		t.Fatalf("ListWorkers: %v", err)
	}
	resp, err := c.Solve(ctx, &controlapi.SolveRequest{Ref: "r1", Exporters: []*controlapi.Exporter{{Type: "moby", Attrs: map[string]string{"name": "app"}}}})
	if err != nil || resp.ExporterResponse["containerimage.digest"] != "sha256:abc" {
		t.Fatalf("Solve = %v %v", resp, err)
	}
	f.mu.Lock()
	got := f.solved
	f.mu.Unlock()
	if got.Ref != "r1" || got.Exporters[0].Type != "image" || got.Exporters[0].Attrs["unpack"] != "true" {
		t.Fatalf("buildkitd saw %v", got)
	}
	_, err = c.Solve(ctx, &controlapi.SolveRequest{Ref: "fail"})
	if st, _ := status.FromError(err); st.Code() != codes.InvalidArgument || st.Message() != "bad dockerfile" {
		t.Fatalf("status = %v", err)
	}
	pr, err := c.Prune(ctx, &controlapi.PruneRequest{}) // a server stream: the status comes on Recv
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pr.Recv(); status.Code(err) != codes.Unimplemented {
		t.Fatalf("unimplemented = %v", err)
	}
}

func TestProxySession(t *testing.T) {
	f, addr := startFake(t)
	p, err := New(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	a, b := net.Pipe()
	h := http.Header{}
	h.Set("X-Docker-Expose-Session-Uuid", "s1")
	h.Set("X-Docker-Expose-Session-Grpc-Method", "/m")
	h.Set("Connection", "Upgrade")
	done := make(chan error, 1)
	go func() { done <- p.ServeSession(context.Background(), b, h) }()
	if _, err := a.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 5)
	_ = a.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(a, buf); err != nil || !bytes.Equal(buf, []byte("hello")) {
		t.Fatalf("echo = %q %v", buf, err)
	}
	a.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	md := f.session
	f.mu.Unlock()
	if md.Get("x-docker-expose-session-uuid")[0] != "s1" || len(md.Get("connection")) != 0 {
		t.Fatalf("session metadata = %v", md)
	}
	if m := SessionMeta(h); len(m) != 2 {
		t.Fatalf("SessionMeta = %v", m)
	}
}

func TestProxyStreams(t *testing.T) {
	f, addr := startFake(t)
	p, err := New(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	c := grpcClient(t, p)
	ctx := context.Background()
	st, err := c.Status(ctx, &controlapi.StatusRequest{Ref: "r"})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for {
		if _, err = st.Recv(); err != nil {
			break
		}
		n++
	}
	if n != 3 || status.Code(err) != codes.NotFound || st.Trailer().Get("why")[0] != "gone" {
		t.Fatalf("status stream: %d msgs, %v, trailer %v", n, err, st.Trailer())
	}

	before := runtime.NumGoroutine()
	for i := 0; i < 5; i++ { // a client that goes mid-stream ends buildkitd's side too
		cctx, cancel := context.WithCancel(ctx)
		hold, err := c.Status(cctx, &controlapi.StatusRequest{Ref: "hold"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hold.Recv(); err != nil {
			t.Fatal(err)
		}
		cancel()
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		f.mu.Lock()
		held := f.held
		f.mu.Unlock()
		if held && runtime.NumGoroutine() <= before+2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("held=%v goroutines %d, were %d", held, runtime.NumGoroutine(), before)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestProxyOnBuilt(t *testing.T) {
	_, addr := startFake(t)
	p, err := New(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	var mu sync.Mutex
	var got []string
	p.OnBuilt = func(names []string, digest string) {
		mu.Lock()
		got = append(got, fmt.Sprintf("%v %s", names, digest))
		mu.Unlock()
	}
	c := grpcClient(t, p)
	ctx := context.Background()
	_, _ = c.Solve(ctx, &controlapi.SolveRequest{Exporters: []*controlapi.Exporter{{Type: "moby", Attrs: map[string]string{"name": "app"}}}})
	_, _ = c.Solve(ctx, &controlapi.SolveRequest{Exporters: []*controlapi.Exporter{{Type: "local"}}}) // not stored
	_, _ = c.Solve(ctx, &controlapi.SolveRequest{Ref: "fail", Exporters: []*controlapi.Exporter{{Type: "moby"}}})
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got[0] != "[docker.io/library/app:latest] sha256:abc" {
		t.Fatalf("OnBuilt = %v", got)
	}
}
