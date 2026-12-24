package cmm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// EnginePorts is PortMover over a sax engine's API.
type EnginePorts struct {
	base string // http://host or http://sax (unix socket)
	http *http.Client
}

// NewEnginePorts talks to the engine at host (unix:///… or tcp://…).
func NewEnginePorts(host string) (*EnginePorts, error) {
	u, err := url.Parse(host)
	if err != nil {
		return nil, fmt.Errorf("engine host %q: %w", host, err)
	}
	tr := &http.Transport{}
	base := ""
	switch u.Scheme {
	case "unix":
		path := u.Path
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		}
		base = "http://sax"
	case "tcp", "http":
		base = "http://" + u.Host
	default:
		return nil, fmt.Errorf("engine host %q: port takeover needs unix:// or tcp://", host)
	}
	return &EnginePorts{base: base, http: &http.Client{Transport: tr, Timeout: time.Minute}}, nil
}

// TakeoverPorts implements PortMover.
func (e *EnginePorts) TakeoverPorts(ctx context.Context, id, from string) error {
	u := e.base + "/sax/containers/" + url.PathEscape(id) + "/ports/takeover?from=" + url.QueryEscape(from)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
	if err != nil {
		return err
	}
	resp, err := e.http.Do(req)
	if err != nil {
		return fmt.Errorf("port takeover: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	var body struct{ Message string }
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if json.Unmarshal(raw, &body) != nil || body.Message == "" {
		body.Message = strings.TrimSpace(string(raw))
	}
	if resp.StatusCode == http.StatusNotFound && strings.Contains(body.Message, "not implemented") {
		return fmt.Errorf("port takeover: this engine has none (update sax on it)")
	}
	return fmt.Errorf("port takeover: %s (%d)", body.Message, resp.StatusCode)
}
