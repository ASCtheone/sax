package cmmonitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Engine is the part of the Docker API the monitor uses.
type Engine interface {
	// Ping fails when the engine doesn't answer GET /_ping.
	Ping(ctx context.Context) error
	// Events calls each for every container event after since (zero:
	// only new ones), until ctx ends or the stream breaks.
	Events(ctx context.Context, since time.Time, each func(Event)) error
	// Containers lists all containers.
	Containers(ctx context.Context) ([]Container, error)
}

// Container is an entry of GET /containers/json.
type Container struct {
	ID     string            `json:"Id"`
	Names  []string          `json:"Names"`
	State  string            `json:"State"`
	Status string            `json:"Status"`
	Labels map[string]string `json:"Labels"`
	Health *struct {
		Status string `json:"Status"`
	} `json:"Health,omitempty"`
}

// name is the container's name without the leading slash.
func (c Container) name() string {
	if len(c.Names) > 0 {
		return strings.TrimPrefix(c.Names[0], "/")
	}
	if len(c.ID) > 12 {
		return c.ID[:12]
	}
	return c.ID
}

// unhealthy reports a failing health check.
func (c Container) unhealthy() bool {
	if c.Health != nil && c.Health.Status != "" {
		return c.Health.Status == "unhealthy"
	}
	return strings.Contains(c.Status, "(unhealthy)")
}

// SocketEngine is an Engine on a unix socket.
type SocketEngine struct {
	client  *http.Client
	project string // filter events and containers to it
}

// NewSocketEngine is the engine serving the Docker API at socket path;
// project, when set, limits events and containers to that compose
// project.
func NewSocketEngine(path, project string) *SocketEngine {
	var d net.Dialer
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.DialContext(ctx, "unix", path)
		},
		MaxIdleConns:    2,
		IdleConnTimeout: 30 * time.Second,
	}
	return &SocketEngine{client: &http.Client{Transport: tr}, project: project}
}

const engineBase = "http://sax-engine"

// get sends GET path and checks for a 200.
func (s *SocketEngine) get(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, engineBase+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s: %s: %s", strings.SplitN(path, "?", 2)[0], resp.Status, strings.TrimSpace(string(b)))
	}
	return resp, nil
}

// Ping implements Engine.
func (s *SocketEngine) Ping(ctx context.Context) error {
	resp, err := s.get(ctx, "/_ping")
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64))
	return resp.Body.Close()
}

// filters is the Docker filters query value for the monitor's scope.
func (s *SocketEngine) filters(withType bool) string {
	f := map[string][]string{}
	if withType {
		f["type"] = []string{"container"}
	}
	if s.project != "" {
		f["label"] = []string{ProjectLabel + "=" + s.project}
	}
	b, _ := json.Marshal(f)
	return string(b)
}

// Events implements Engine.
func (s *SocketEngine) Events(ctx context.Context, since time.Time, each func(Event)) error {
	q := url.Values{"filters": {s.filters(true)}}
	if !since.IsZero() {
		q.Set("since", fmt.Sprintf("%d.%09d", since.Unix(), since.Nanosecond()))
	}
	resp, err := s.get(ctx, "/events?"+q.Encode())
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	dec := json.NewDecoder(resp.Body)
	for {
		var e Event
		if err := dec.Decode(&e); err != nil {
			if errors.Is(err, io.EOF) {
				return errors.New("event stream ended")
			}
			return fmt.Errorf("event stream: %w", err)
		}
		each(e)
	}
}

// Containers implements Engine.
func (s *SocketEngine) Containers(ctx context.Context) ([]Container, error) {
	q := url.Values{"all": {"1"}, "filters": {s.filters(false)}}
	resp, err := s.get(ctx, "/containers/json?"+q.Encode())
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out []Container
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("container list: %w", err)
	}
	return out, nil
}
