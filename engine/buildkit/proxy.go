package buildkit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"

	controlapi "github.com/moby/buildkit/api/services/control"
	"github.com/moby/buildkit/session/grpchijack"
	"golang.org/x/net/http2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

// Proxy forwards BuildKit's control API and sessions to buildkitd.
type Proxy struct {
	conn   *grpc.ClientConn
	server *grpc.Server
	// OnBuilt, when set, hears of each image a build stored: its full
	// names (none when untagged) and its digest, the engine's image ID.
	OnBuilt func(names []string, digest string)
}

// New connects (lazily) to buildkitd at addr, such as
// unix:///run/buildkit/buildkitd.sock.
func New(addr string) (*Proxy, error) {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxMsg), grpc.MaxCallSendMsgSize(maxMsg)))
	if err != nil {
		return nil, fmt.Errorf("buildkit at %s: %w", addr, err)
	}
	p := &Proxy{conn: conn}
	p.server = grpc.NewServer(grpc.UnknownServiceHandler(p.forward), grpc.ForceServerCodec(rawCodec{}),
		grpc.MaxRecvMsgSize(maxMsg), grpc.MaxSendMsgSize(maxMsg))
	return p, nil
}

// maxMsg matches BuildKit's client: large LLB definitions are common.
const maxMsg = 16 << 20

// Close drops the connection to buildkitd.
func (p *Proxy) Close() error {
	p.server.Stop()
	return p.conn.Close()
}

// ServeGRPC serves BuildKit's API (HTTP/2, prior knowledge) on a hijacked
// /grpc connection until the client closes it.
func (p *Proxy) ServeGRPC(conn net.Conn) {
	(&http2.Server{}).ServeConn(conn, &http2.ServeConnOpts{Handler: p.server})
}

// ServeSession bridges a hijacked /session connection to a session on
// buildkitd; header carries the session's X-Docker-Expose-Session-*
// metadata. It returns when either side closes.
func (p *Proxy) ServeSession(ctx context.Context, conn net.Conn, header http.Header) error {
	// Cancelled when either side ends: closing the stream alone waits for
	// buildkitd to finish it, and a hijacked request's context never ends.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	upstream, err := grpchijack.Dialer(controlapi.NewControlClient(p.conn))(ctx, "h2c", SessionMeta(header))
	if err != nil {
		return fmt.Errorf("open buildkit session: %w", err)
	}
	pipe(conn, upstream, cancel)
	return nil
}

// SessionMeta keeps the headers that describe a session.
func SessionMeta(h http.Header) map[string][]string {
	meta := map[string][]string{}
	for k, v := range h {
		if strings.HasPrefix(http.CanonicalHeaderKey(k), "X-Docker-Expose-Session-") {
			meta[k] = v
		}
	}
	return meta
}

// pipe copies both ways until one side ends, then cancels and closes both.
func pipe(a, b net.Conn, cancel context.CancelFunc) {
	var once sync.Once
	closeBoth := func() { once.Do(func() { cancel(); _ = a.Close(); _ = b.Close() }) }
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _, _ = io.Copy(a, b); closeBoth() }()
	go func() { defer wg.Done(); _, _ = io.Copy(b, a); closeBoth() }()
	wg.Wait()
}

// streamAll is every RPC shape: a stream carries unary calls too.
var streamAll = &grpc.StreamDesc{ServerStreams: true, ClientStreams: true}

// forward relays one call of any method to buildkitd as raw frames,
// rewriting Solve's request.
func (p *Proxy) forward(_ any, ss grpc.ServerStream) error {
	method, ok := grpc.MethodFromServerStream(ss)
	if !ok {
		return errors.New("no method on stream")
	}
	ctx, cancel := context.WithCancel(ss.Context())
	defer cancel()
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		ctx = metadata.NewOutgoingContext(ctx, md.Copy())
	}
	cs, err := p.conn.NewStream(ctx, streamAll, method, grpc.ForceCodec(rawCodec{}))
	if err != nil {
		return err
	}
	c := &call{solve: method == solveMethod}
	upErr := make(chan error, 1)
	go func() {
		err := c.sendUp(ss, cs)
		upErr <- err // buffered: there before the cancel below wakes sendDown
		if err != nil {
			cancel() // the call cannot go on: end buildkitd's side too
		}
	}()
	// buildkitd's answer ends the call; the client's side may stay open.
	downErr := c.sendDown(cs, ss, p.OnBuilt)
	select {
	case err := <-upErr:
		if err != nil {
			return err
		}
	default:
	}
	return downErr // buildkitd's status, passed on as is
}

// call is one relayed RPC; for Solve it keeps what the build exports.
type call struct {
	solve bool
	mu    sync.Mutex
	image *built
}

// sendUp copies the client's messages to buildkitd.
func (c *call) sendUp(ss grpc.ServerStream, cs grpc.ClientStream) error {
	for {
		var f frame
		if err := ss.RecvMsg(&f); err != nil {
			_ = cs.CloseSend()
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if c.solve {
			b, img, err := rewriteSolve(f)
			if err != nil {
				return err
			}
			c.mu.Lock()
			c.image = img
			c.mu.Unlock()
			f = b
		}
		if err := cs.SendMsg(f); err != nil {
			return err
		}
	}
}

// sendDown copies buildkitd's headers, messages and trailer to the client.
func (c *call) sendDown(cs grpc.ClientStream, ss grpc.ServerStream, onBuilt func([]string, string)) error {
	md, err := cs.Header()
	if err != nil {
		return err
	}
	if err := ss.SendHeader(md); err != nil {
		return err
	}
	for {
		var f frame
		if err := cs.RecvMsg(&f); err != nil {
			ss.SetTrailer(cs.Trailer())
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if c.solve && onBuilt != nil {
			c.report(f, onBuilt)
		}
		if err := ss.SendMsg(f); err != nil {
			return err
		}
	}
}

// report passes a successful Solve's stored image to onBuilt.
func (c *call) report(f frame, onBuilt func([]string, string)) {
	c.mu.Lock()
	img := c.image
	c.mu.Unlock()
	if img == nil {
		return
	}
	var resp controlapi.SolveResponse
	if err := proto.Unmarshal(f, &resp); err != nil {
		return
	}
	if d := resp.ExporterResponse["containerimage.digest"]; d != "" {
		onBuilt(img.names, d)
	}
}

// frame is one message's bytes, untouched.
type frame []byte

// rawCodec passes frames through without decoding them.
type rawCodec struct{}

func (rawCodec) Name() string { return "proto" }

func (rawCodec) Marshal(v any) ([]byte, error) {
	switch f := v.(type) {
	case frame:
		return f, nil
	case *frame:
		return *f, nil
	}
	return nil, fmt.Errorf("raw codec: cannot marshal %T", v)
}

func (rawCodec) Unmarshal(data []byte, v any) error {
	f, ok := v.(*frame)
	if !ok {
		return fmt.Errorf("raw codec: cannot unmarshal into %T", v)
	}
	*f = append((*f)[:0], data...)
	return nil
}
