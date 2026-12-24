// Package volbackup backs up and restores sax engine volumes: the client
// of the engine's /sax/volumes/{name}/export and /import endpoints, the
// archive files (written atomically, checked whole before they count),
// and their rotation.
package volbackup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// Dialer opens a connection to the engine's API.
type Dialer = func(context.Context) (net.Conn, error)

// Client calls a sax engine's volume archive endpoints.
type Client struct{ Dial Dialer }

// ExportOptions shape a backup.
type ExportOptions struct {
	Pause bool // freeze the running containers that mount the volume meanwhile
	Gzip  bool
}

// Summary describes a backup that was read whole and checked.
type Summary struct {
	Bytes   int64
	Entries int
	SHA256  string // of the bytes written
}

// Report is what a restore wrote.
type Report struct {
	Entries int
	Skipped int // devices and FIFOs, which a restore doesn't make
}

// ErrNoEndpoint is an engine without volume backup (another engine, or
// an older sax).
var ErrNoEndpoint = errors.New("this engine can't back up volumes: update sax and restart the engine")

// Export streams the volume's archive to w. The archive is parsed as it
// passes: a transfer that breaks, or a tar that doesn't end properly, is
// an error, so a short archive is never taken for a whole one.
func (c Client) Export(ctx context.Context, volume string, o ExportOptions, w io.Writer) (Summary, error) {
	q := url.Values{}
	if o.Pause {
		q.Set("pause", "1")
	}
	if o.Gzip {
		q.Set("compress", "gzip")
	}
	resp, err := c.do(ctx, http.MethodGet, volumePath(volume, "/export?"+q.Encode()), nil)
	if err != nil {
		return Summary{}, fmt.Errorf("back up volume %s: %w", volume, err)
	}
	defer resp.Body.Close()
	sum := sha256.New()
	counted := &countWriter{}
	tee := io.TeeReader(resp.Body, io.MultiWriter(w, sum, counted))
	entries, err := checkArchive(tee, o.Gzip)
	if err != nil {
		return Summary{}, fmt.Errorf("back up volume %s: %w", volume, err)
	}
	return Summary{Bytes: counted.n, Entries: entries, SHA256: hex.EncodeToString(sum.Sum(nil))}, nil
}

// Import restores the volume from r (a tar, gzipped or not; the engine
// tells). A volume with data is refused unless replace.
func (c Client) Import(ctx context.Context, volume string, replace bool, r io.Reader) (Report, error) {
	q := ""
	if replace {
		q = "?replace=1"
	}
	resp, err := c.do(ctx, http.MethodPut, volumePath(volume, "/import"+q), r)
	if err != nil {
		return Report{}, fmt.Errorf("restore volume %s: %w", volume, err)
	}
	defer resp.Body.Close()
	var rep Report
	if err := json.NewDecoder(resp.Body).Decode(&rep); err != nil {
		return Report{}, fmt.Errorf("restore volume %s: read the engine's answer: %w", volume, err)
	}
	return rep, nil
}

// checkArchive reads the whole archive and counts its entries; the gzip
// trailer's checksum and the tar's end are both checked.
func checkArchive(r io.Reader, gz bool) (int, error) {
	src := r
	if gz {
		zr, err := gzip.NewReader(r)
		if err != nil {
			return 0, fmt.Errorf("the archive is not gzip: %w", err)
		}
		src = zr
	}
	tr := tar.NewReader(src)
	n := 0
	for {
		_, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return n, fmt.Errorf("the archive broke off after %d entries: %w", n, err)
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return n, fmt.Errorf("the archive broke off after %d entries: %w", n, err)
		}
		n++
	}
	if n == 0 {
		return 0, errors.New("the archive is empty: it doesn't even hold the volume's root")
	}
	if _, err := io.Copy(io.Discard, src); err != nil { // the gzip trailer
		return n, fmt.Errorf("the archive's end is damaged: %w", err)
	}
	if _, err := io.Copy(io.Discard, r); err != nil { // the transfer's end
		return n, fmt.Errorf("the transfer broke off: %w", err)
	}
	return n, nil
}

// do sends method path; the caller closes a 200's body.
func (c Client) do(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	if c.Dial == nil {
		return nil, errors.New("no engine connection")
	}
	tr := &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return c.Dial(ctx) }}
	req, err := http.NewRequestWithContext(ctx, method, "http://engine"+path, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/x-tar")
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusOK {
		return resp, nil
	}
	defer resp.Body.Close()
	return nil, engineError(resp)
}

// engineError is the engine's {"message": ...} answer as an error.
func engineError(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var m struct{ Message string }
	_ = json.Unmarshal(b, &m)
	msg := strings.TrimSpace(m.Message)
	if resp.StatusCode == http.StatusNotFound && (msg == "" || strings.Contains(msg, "not implemented") || strings.Contains(msg, "page not found")) {
		return ErrNoEndpoint
	}
	if msg != "" {
		return errors.New(msg)
	}
	return errors.New(resp.Status)
}

func volumePath(volume, rest string) string {
	return "/sax/volumes/" + url.PathEscape(volume) + rest
}

type countWriter struct{ n int64 }

func (c *countWriter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return len(p), nil
}
