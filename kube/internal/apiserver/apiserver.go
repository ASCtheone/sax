// Package apiserver is sax k's Kubernetes-compatible API server. So far
// it answers health checks and /version, which is enough for kubectl
// version; the resource API comes in milestone k0.2.
package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"runtime"
	"time"
)

// KubernetesMajor and KubernetesMinor are the Kubernetes API version sax k
// implements, as /version reports it (kubectl compares it with its own).
const (
	KubernetesMajor = "1"
	KubernetesMinor = "32"
)

// Build says which sax built the server.
type Build struct {
	Version, Commit, Date string
}

// versionInfo is Kubernetes' version.Info, as /version returns it.
type versionInfo struct {
	Major        string `json:"major"`
	Minor        string `json:"minor"`
	GitVersion   string `json:"gitVersion"`
	GitCommit    string `json:"gitCommit"`
	GitTreeState string `json:"gitTreeState"`
	BuildDate    string `json:"buildDate"`
	GoVersion    string `json:"goVersion"`
	Compiler     string `json:"compiler"`
	Platform     string `json:"platform"`
}

// Handler serves the API.
func Handler(b Build) http.Handler {
	mux := http.NewServeMux()
	for _, p := range []string{"/healthz", "/livez", "/readyz"} {
		mux.HandleFunc("GET "+p, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("ok"))
		})
	}
	info := versionInfo{Major: KubernetesMajor, Minor: KubernetesMinor,
		GitVersion: fmt.Sprintf("v%s.%s.0-sax.%s", KubernetesMajor, KubernetesMinor, b.Version),
		GitCommit:  b.Commit, GitTreeState: "clean", BuildDate: b.Date, GoVersion: runtime.Version(),
		Compiler: runtime.Compiler, Platform: runtime.GOOS + "/" + runtime.GOARCH}
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(info)
	})
	return mux
}

// Serve serves the API on l until ctx ends, then shuts down within
// shutdownTimeout.
func Serve(ctx context.Context, l net.Listener, b Build) error {
	srv := &http.Server{Handler: Handler(b), ReadHeaderTimeout: 10 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(l) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		return fmt.Errorf("shut down: %w", err)
	}
	if err := <-done; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

const shutdownTimeout = 10 * time.Second
