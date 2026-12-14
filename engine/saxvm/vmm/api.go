package vmm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// apiTimeout bounds one call to Cloud Hypervisor's API.
const apiTimeout = 10 * time.Second

// API is a VM's Cloud Hypervisor HTTP API, on a unix socket.
type API struct {
	client *http.Client
}

// NewAPI talks to the API at sock.
func NewAPI(sock string) *API {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}}
	return &API{client: &http.Client{Transport: tr, Timeout: apiTimeout}}
}

// Pause stops the VM's vCPUs and devices.
func (a *API) Pause(ctx context.Context) error { return a.put(ctx, "vm.pause", nil) }

// Resume runs a paused VM again.
func (a *API) Resume(ctx context.Context) error { return a.put(ctx, "vm.resume", nil) }

// Resize sets the VM's vCPUs and memory; zero leaves one as it is.
func (a *API) Resize(ctx context.Context, cpus, memoryMiB int) error {
	body := map[string]int64{}
	if cpus > 0 {
		body["desired_vcpus"] = int64(cpus)
	}
	if memoryMiB > 0 {
		body["desired_ram"] = int64(memoryMiB) << 20
	}
	if len(body) == 0 {
		return nil
	}
	return a.put(ctx, "vm.resize", body)
}

func (a *API) put(ctx context.Context, op string, body any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://localhost/api/v1/"+op, r)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s: %s: %s", op, resp.Status, bytes.TrimSpace(msg))
	}
	return nil
}
