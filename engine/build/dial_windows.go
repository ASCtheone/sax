//go:build windows

package build

import (
	"context"
	"net"

	"github.com/Microsoft/go-winio"
	"github.com/moby/buildkit/client"
)

// dialOpts: BuildKit's client dials only unix and tcp itself; a sax
// machine on Windows serves its BuildKit on a named pipe.
func dialOpts(addr string) []client.ClientOpt {
	p := pipePath(addr)
	if p == "" {
		return nil
	}
	return []client.ClientOpt{client.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
		return winio.DialPipeContext(ctx, p)
	})}
}
