package containerd

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/containerd/containerd/v2/core/remotes"
	"github.com/containerd/containerd/v2/core/remotes/docker"
	"github.com/containerd/containerd/v2/core/remotes/docker/config"
	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/registry"

	"github.com/asc/sax/engine/errs"
)

const loginTimeout = 30 * time.Second

// hubHost is where Docker Hub's API lives; its many aliases map here.
const hubHost = "docker.io"

// newResolverWith resolves registries with the client's credentials, if
// any; tracker (optional) records push progress.
func newResolverWith(ctx context.Context, auth *registry.AuthConfig, tracker docker.StatusTracker) remotes.Resolver {
	return docker.NewResolver(docker.ResolverOptions{Hosts: hostsFor(ctx, auth), Tracker: tracker})
}

func hostsFor(ctx context.Context, auth *registry.AuthConfig) docker.RegistryHosts {
	opts := config.HostOptions{}
	if auth != nil {
		user, secret := credentials(auth)
		opts.Credentials = func(string) (string, string, error) { return user, secret, nil }
	}
	return config.ConfigureHosts(ctx, opts)
}

// registryHost turns docker login's server address into a registry host:
// "", "https://index.docker.io/v1/", "registry-1.docker.io" -> docker.io.
func registryHost(addr string) string {
	h := strings.TrimPrefix(strings.TrimPrefix(addr, "https://"), "http://")
	h, _, _ = strings.Cut(h, "/")
	switch h {
	case "", "docker.io", "index.docker.io", "registry-1.docker.io":
		return hubHost
	}
	return h
}

// Login implements api.ImageBackend: GET /v2/ with the credentials,
// answering the registry's auth challenge. Nothing is stored.
func (b *Backend) Login(ctx context.Context, a registry.AuthConfig) (registry.AuthResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, loginTimeout)
	defer cancel()
	host := registryHost(a.ServerAddress)
	hosts, err := hostsFor(ctx, &a)(host)
	if err != nil || len(hosts) == 0 {
		return registry.AuthResponse{}, fmt.Errorf("registry %s: %w", host, err)
	}
	var lastErr error
	for _, h := range hosts {
		if lastErr = checkLogin(ctx, h); lastErr == nil {
			return registry.AuthResponse{Status: "Login Succeeded"}, nil
		}
		if isUnauthorized(lastErr) {
			break
		}
	}
	return registry.AuthResponse{}, lastErr
}

func checkLogin(ctx context.Context, h docker.RegistryHost) error {
	url := h.Scheme + "://" + h.Host + h.Path + "/"
	resp, err := getV2(ctx, h, url, false)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	if resp.StatusCode != http.StatusUnauthorized || h.Authorizer == nil {
		return fmt.Errorf("login to %s: unexpected status %s", h.Host, resp.Status)
	}
	if err := h.Authorizer.AddResponses(ctx, []*http.Response{resp}); err != nil {
		return errs.Unauthorized("unauthorized: " + err.Error())
	}
	resp, err = getV2(ctx, h, url, true)
	if err != nil {
		if isUnauthorized(err) {
			return errs.Unauthorized("unauthorized: incorrect username or password")
		}
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errs.Unauthorized("unauthorized: incorrect username or password")
	}
	return nil
}

func getV2(ctx context.Context, h docker.RegistryHost, url string, authorize bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if authorize {
		if err := h.Authorizer.Authorize(ctx, req); err != nil {
			return nil, err
		}
	}
	c := h.Client
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("login to %s: %w", h.Host, err)
	}
	return resp, nil
}

// isUnauthorized spots 401/403 answers in containerd's registry errors.
func isUnauthorized(err error) bool {
	if err == nil {
		return false
	}
	if errdefs.IsUnauthorized(err) || errdefs.IsPermissionDenied(err) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "401 unauthorized") || strings.Contains(msg, "403 forbidden") ||
		strings.Contains(msg, "unauthorized") || strings.Contains(msg, "denied")
}
