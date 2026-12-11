package ports

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/rootless-containers/rootlesskit/v3/pkg/api/client"
	"github.com/rootless-containers/rootlesskit/v3/pkg/port"
)

// Exposer makes a port the engine listens on reachable on the host: under
// rootlesskit the engine's listeners are in rootlesskit's network
// namespace, and its port driver forwards host ports to them.
type Exposer interface {
	// Expose forwards hostIP:port on the host to the same port here; the
	// returned function withdraws it.
	Expose(hostIP string, port uint16) (remove func() error, err error)
}

// WithExposer wraps listen so every listener is also exposed by x, and
// withdrawn when it closes.
func WithExposer(listen func(network, addr string) (net.Listener, error), x Exposer) func(network, addr string) (net.Listener, error) {
	return func(network, addr string) (net.Listener, error) {
		ln, err := listen(network, addr)
		if err != nil {
			return nil, err
		}
		host, p, err := net.SplitHostPort(ln.Addr().String())
		if err == nil {
			var n int
			if n, err = strconv.Atoi(p); err == nil {
				if hostIP, _, splitErr := net.SplitHostPort(addr); splitErr == nil && hostIP != "" {
					host = hostIP // the address asked for, not what the listener reports (::)
				}
				var remove func() error
				if remove, err = x.Expose(host, uint16(n)); err == nil {
					return &exposed{Listener: ln, remove: remove}, nil
				}
			}
		}
		ln.Close()
		return nil, err
	}
}

type exposed struct {
	net.Listener
	remove func() error
	once   sync.Once
}

func (e *exposed) Close() error {
	err := e.Listener.Close()
	e.once.Do(func() {
		if rerr := e.remove(); err == nil {
			err = rerr
		}
	})
	return err
}

// Rootlesskit exposes ports through rootlesskit's API socket
// ($ROOTLESSKIT_STATE_DIR/api.sock), whose port driver listens on the host.
type Rootlesskit struct{ c client.Client }

// NewRootlesskit connects to the API socket of the rootlesskit the engine
// runs under.
func NewRootlesskit(apiSock string) (*Rootlesskit, error) {
	c, err := client.New(apiSock)
	if err != nil {
		return nil, fmt.Errorf("rootlesskit API %s: %w", apiSock, err)
	}
	return &Rootlesskit{c: c}, nil
}

// Expose implements Exposer.
func (r *Rootlesskit) Expose(hostIP string, p uint16) (func() error, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st, err := r.c.PortManager().AddPort(ctx, port.Spec{Proto: "tcp", ParentIP: hostIP, ParentPort: int(p), ChildPort: int(p)})
	if err != nil {
		return nil, fmt.Errorf("port %s:%d on the host: %w", hostIP, p, err)
	}
	return func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return r.c.PortManager().RemovePort(ctx, st.ID)
	}, nil
}

// Exposes reports whether ports must be exposed through rootlesskit's API:
// with its builtin (or slirp4netns) port driver; pasta's implicit driver,
// or none, forwards them without the engine.
func (r *Rootlesskit) Exposes() (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	info, err := r.c.Info(ctx)
	if err != nil {
		return false, fmt.Errorf("rootlesskit info: %w", err)
	}
	if info.PortDriver == nil {
		return false, nil
	}
	switch info.PortDriver.Driver {
	case "", "none", "implicit":
		return false, nil
	}
	return true, nil
}
