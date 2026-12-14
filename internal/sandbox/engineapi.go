package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type dialFunc = func(context.Context) (net.Conn, error)

// Decision is one decision of a sandbox's egress proxy (the engine's
// egress.Decision).
type Decision struct {
	Time   time.Time
	Action string // allow, credential, deny, error
	Method string
	Target string
	Client string
	Reason string
}

// String is the decision as sax cm sandbox logs prints it.
func (d Decision) String() string {
	s := fmt.Sprintf("%s  %-10s %-7s %s", d.Time.Local().Format(time.DateTime), d.Action, d.Method, d.Target)
	if d.Reason != "" {
		s += "  (" + d.Reason + ")"
	}
	return s
}

// EgressAPI is the engine's sandbox endpoints beyond credentials.
type EgressAPI interface {
	// EgressLog calls each for network's last tail decisions (0: all
	// kept), then, with follow, for each new one until ctx ends.
	EgressLog(ctx context.Context, network string, tail int, follow bool, each func(Decision) error) error
	// SetEgressPolicy replaces network's allow-list and returns it as
	// the engine stored it.
	SetEgressPolicy(ctx context.Context, network, allow string) (string, error)
}

// saxAPI is sax's own endpoints on the engine.
type saxAPI interface {
	CredentialSetter
	EgressAPI
}

// apiOf is e's sax endpoints: its own methods (tests), else its
// connection. what names the feature for the error on another engine.
func apiOf(e Engine, what string) (saxAPI, error) {
	if a, ok := e.(saxAPI); ok {
		return a, nil
	}
	d, ok := e.(interface{ Dialer() dialFunc })
	if !ok {
		return nil, errors.New(what + " needs a sax engine")
	}
	return rawAPI{dial: d.Dialer()}, nil
}

// rawAPI calls sax's endpoints over the engine's connection.
type rawAPI struct{ dial dialFunc }

const apiTimeout = 30 * time.Second

// errNoEndpoint is an engine without the endpoint (an older sax, or
// another engine).
var errNoEndpoint = errors.New("this engine doesn't have it: update sax and restart the engine")

// do sends method path with body as JSON; the caller closes a 200's body.
func (a rawAPI) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	// one request per connection: nothing stays open in a long-lived caller (sax mcp)
	tr := &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return a.dial(ctx) }}
	req, err := http.NewRequestWithContext(ctx, method, "http://engine"+path, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusOK {
		return resp, nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var m struct{ Message string }
	_ = json.Unmarshal(b, &m)
	if resp.StatusCode == http.StatusNotFound && noEndpoint(m.Message) {
		return nil, errNoEndpoint
	}
	if msg := strings.TrimSpace(m.Message); msg != "" {
		return nil, errors.New(msg)
	}
	return nil, errors.New(resp.Status)
}

// noEndpoint tells a 404 for a missing endpoint (an older sax: "not
// implemented by sax yet"; dockerd: "page not found") from one for a
// missing network.
func noEndpoint(msg string) bool {
	return strings.Contains(msg, "not implemented") || strings.Contains(msg, "page not found") || msg == ""
}

func networkPath(network, rest string) string {
	return "/sax/networks/" + url.PathEscape(network) + rest
}

// SetNetworkCredentials implements CredentialSetter.
func (a rawAPI) SetNetworkCredentials(ctx context.Context, network string, creds []Cred) (CAFiles, error) {
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	resp, err := a.do(ctx, http.MethodPut, networkPath(network, "/credentials"), struct{ Credentials []Cred }{creds})
	if errors.Is(err, errNoEndpoint) {
		return CAFiles{}, errors.New("this engine has no credential proxy (--cred): update sax and restart the engine")
	}
	if err != nil {
		return CAFiles{}, fmt.Errorf("set the sandbox's credentials: %w", err)
	}
	defer resp.Body.Close()
	var f CAFiles
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&f); err != nil || f.CAFile == "" || f.BundleFile == "" {
		return CAFiles{}, errors.New("set the sandbox's credentials: the engine's answer has no CA files")
	}
	return f, nil
}

// EgressLog implements EgressAPI.
func (a rawAPI) EgressLog(ctx context.Context, network string, tail int, follow bool, each func(Decision) error) error {
	q := url.Values{"tail": {strconv.Itoa(tail)}}
	if follow {
		q.Set("follow", "1")
	} else {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, apiTimeout)
		defer cancel()
	}
	resp, err := a.do(ctx, http.MethodGet, networkPath(network, "/egress/log?"+q.Encode()), nil)
	if err != nil {
		return fmt.Errorf("sandbox logs: %w", err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		var d Decision
		if err := json.Unmarshal(sc.Bytes(), &d); err != nil {
			return fmt.Errorf("sandbox logs: %w", err)
		}
		if err := each(d); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("sandbox logs: %w", err)
	}
	return nil
}

// SetEgressPolicy implements EgressAPI.
func (a rawAPI) SetEgressPolicy(ctx context.Context, network, allow string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	resp, err := a.do(ctx, http.MethodPut, networkPath(network, "/egress"), struct{ Allow string }{allow})
	if err != nil {
		return "", fmt.Errorf("update the sandbox's allow-list: %w", err)
	}
	defer resp.Body.Close()
	var p struct{ Allow string }
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&p); err != nil {
		return "", fmt.Errorf("update the sandbox's allow-list: %w", err)
	}
	return p.Allow, nil
}
