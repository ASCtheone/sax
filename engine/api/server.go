// Package api serves the Docker Engine API (a growing subset) for the sax
// engine. Types come from github.com/moby/moby/api so the wire format is
// Docker's own; behaviour is backed by the Backend (containerd).
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"runtime"
	"sync"
)

// Config is the engine's identity.
type Config struct {
	Version   string // sax engine version
	GitCommit string
	ID        string            // stable engine ID
	RootDir   string            // engine state directory
	BuildKit  BuildKit          // the builder behind /grpc and /session; nil: none
	Runtimes  map[string]string // name: containerd shim type; nil: runc
}

// SystemInfo is what the backend reports for /version and /info.
type SystemInfo struct {
	ContainerdVersion  string
	ContainerdRevision string
	ContainerdAddress  string
	Namespace          string
	Containers         int
	Running            int
	Paused             int
	Stopped            int
	Images             int
	SecurityOptions    []string // /info's: seccomp, apparmor, selinux, cgroupns
}

// Backend is the container runtime behind the API.
type Backend interface {
	System(ctx context.Context) (SystemInfo, error)
	ImageBackend
	ContainerBackend
	NetworkBackend
	PortBackend
	VolumeBackend
	EventBackend
	SystemBackend
}

// HostFacts describes the machine the engine runs on.
type HostFacts struct {
	Hostname        string
	KernelVersion   string
	OperatingSystem string
	OSVersion       string
	Arch            string // uname machine (aarch64)
	GOARCH          string // arm64
	NCPU            int
	MemTotal        int64
	CgroupVersion   string
}

// Host reports HostFacts (real or fake in tests).
type Host interface {
	Facts() HostFacts
}

// Server is the HTTP handler for the Docker API.
type Server struct {
	cfg     Config
	backend Backend
	host    Host
	mux     *http.ServeMux
	log     *log.Logger

	closing   chan struct{} // closed by Close: ends long-lived streams
	closeOnce sync.Once
}

// Close ends the streams that only stop with their client (logs -f,
// wait, the port watch), so http.Server.Shutdown can finish; other
// requests run to completion. Register it with RegisterOnShutdown.
func (s *Server) Close() { s.closeOnce.Do(func() { close(s.closing) }) }

// streamContext is r's context, also cancelled by Close.
func (s *Server) streamContext(r *http.Request) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(r.Context())
	go func() { // ends with the request: callers defer cancel
		select {
		case <-s.closing:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// New builds the API server.
func New(cfg Config, b Backend, h Host) *Server {
	s := &Server{cfg: cfg, backend: b, host: h, mux: http.NewServeMux(), log: log.Default(), closing: make(chan struct{})}
	s.mux.HandleFunc("GET /_ping", s.ping)
	s.mux.HandleFunc("HEAD /_ping", s.ping)
	s.mux.HandleFunc("GET /version", s.version)
	s.mux.HandleFunc("GET /info", s.info)
	s.mux.HandleFunc("/images/", s.images)
	s.mux.HandleFunc("POST /auth", s.auth)
	s.mux.HandleFunc("/containers/", s.containers)
	s.mux.HandleFunc("/exec/", s.exec)
	s.mux.HandleFunc("POST /commit", s.commitContainer)
	s.mux.HandleFunc("GET /distribution/", s.distributionInspect)
	s.mux.HandleFunc("/volumes", s.volumes)
	s.mux.HandleFunc("/volumes/", s.volumes)
	s.mux.HandleFunc("GET /sax/ports", s.publishedPorts)
	s.mux.HandleFunc("POST /sax/containers/{id}/ports/takeover", s.takeoverPorts)
	s.mux.HandleFunc("GET /sax/volumes/{name}/export", s.volumeExport)
	s.mux.HandleFunc("PUT /sax/volumes/{name}/import", s.volumeImport)
	s.mux.HandleFunc("PUT /sax/networks/{ref}/credentials", s.setNetworkCredentials)
	s.mux.HandleFunc("GET /sax/networks/{ref}/egress/log", s.egressLog)
	s.mux.HandleFunc("PUT /sax/networks/{ref}/egress", s.setEgressPolicy)
	s.mux.HandleFunc("GET /events", s.streamEvents)
	s.mux.HandleFunc("GET /system/df", s.diskUsage)
	s.mux.HandleFunc("POST /build/prune", s.pruneBuildCache)
	s.mux.HandleFunc("POST /grpc", s.buildGRPC)
	s.mux.HandleFunc("POST /session", s.buildSession)
	s.mux.HandleFunc("/networks", s.networks)
	s.mux.HandleFunc("/networks/", s.networks)
	s.mux.HandleFunc("/", s.notImplemented)
	return s
}

// ServeHTTP sets the common headers, checks and strips the API version
// prefix, then routes.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Api-Version", MaxAPIVersion)
	h.Set("Server", fmt.Sprintf("sax-engine/%s (linux)", s.cfg.Version))
	h.Set("Ostype", "linux")
	h.Set("Docker-Experimental", "false")
	version, rest := splitVersion(r.URL.Path)
	if version != "" {
		if compareVersions(version, MaxAPIVersion) > 0 {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("client version %s is too new. Maximum supported API version is %s", version, MaxAPIVersion))
			return
		}
		if compareVersions(version, MinAPIVersion) < 0 {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("client version %s is too old. Minimum supported API version is %s, please upgrade your client to a newer version", version, MinAPIVersion))
			return
		}
		r2 := r.Clone(context.WithValue(r.Context(), versionKey{}, version))
		r2.URL.Path = rest
		r2.URL.RawPath = ""
		r = r2
	}
	s.mux.ServeHTTP(w, r)
}

func (s *Server) notImplemented(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotFound, fmt.Sprintf("%s %s: not implemented by sax yet", r.Method, r.URL.Path))
}

// writeError sends Docker's error body: {"message": "..."}.
func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"message": msg})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// goVersion is reported in /version.
var goVersion = runtime.Version()
