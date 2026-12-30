package failover

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"k8s.io/client-go/rest"
)

// Probe settings: how often the server in use is asked whether it is
// ready, and how long one that is not is set aside.
var (
	ProbeEvery  = 5 * time.Second
	SetAsideFor = 30 * time.Second
)

// Check is whether the server at addr (host:port) is ready.
type Check func(ctx context.Context, addr string) error

// Probe asks the server in use whether it is ready, every ProbeEvery,
// and sets one that is not aside, until ctx ends: a server that still
// answers but lost its quorum would otherwise keep its clients.
func Probe(ctx context.Context, d *Dialer, check Check, logf func(string, ...any)) {
	t := time.NewTicker(ProbeEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		addr := d.current()
		if addr == "" || len(d.Servers()) < 2 {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, ProbeEvery)
		err := check(cctx, addr)
		cancel()
		if err != nil && ctx.Err() == nil {
			logf("API server %s isn't ready (%v): trying another", addr, err)
			d.SetAside(addr, d.now().Add(SetAsideFor))
		}
	}
}

type addrKey struct{}

// ReadyCheck asks a server's /readyz with conf's credentials, over a
// connection of its own to that server.
func ReadyCheck(conf *rest.Config) Check {
	return func(ctx context.Context, addr string) error {
		c := rest.CopyConfig(conf)
		c.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: dialTimeout}).DialContext(ctx, network, addr)
		}
		if c.TLSClientConfig.ServerName == "" {
			c.TLSClientConfig.ServerName = ServerName
		}
		rt, err := rest.TransportFor(c)
		if err != nil {
			return err
		}
		if t, ok := rt.(interface{ CloseIdleConnections() }); ok {
			defer t.CloseIdleConnections()
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(conf.Host, "/")+"/readyz", nil)
		if err != nil {
			return err
		}
		resp, err := (&http.Client{Transport: rt}).Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(body)))
		}
		return nil
	}
}
