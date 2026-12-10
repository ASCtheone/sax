package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/api/types/registry"
)

// PushOptions is POST /images/{name}/push?tag=...; an empty Tag pushes
// every tag of the repository.
type PushOptions struct {
	Name string
	Tag  string
	Auth *registry.AuthConfig
}

// ImageTransfer moves images between the engine, registries and archives.
type ImageTransfer interface {
	PullImage(ctx context.Context, o PullOptions, progress func(jsonstream.Message)) error
	PushImage(ctx context.Context, o PushOptions, progress func(jsonstream.Message)) error
	Login(ctx context.Context, a registry.AuthConfig) (registry.AuthResponse, error)
	ExportImages(ctx context.Context, names []string, w io.Writer) error
	LoadImages(ctx context.Context, r io.Reader, progress func(jsonstream.Message)) error
}

const maxAuthBody = 64 << 10

func (s *Server) pushImage(w http.ResponseWriter, r *http.Request, name string) {
	auth, err := decodeAuth(r.Header.Get(registry.AuthHeader))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid X-Registry-Auth header: "+err.Error())
		return
	}
	st := &stream{w: w}
	o := PushOptions{Name: name, Tag: r.URL.Query().Get("tag"), Auth: auth}
	if err := s.backend.PushImage(r.Context(), o, st.send); err != nil {
		st.fail(err)
	}
}

// auth checks credentials against the registry (docker login). The
// engine keeps nothing: the client stores what it sends with each request.
func (s *Server) auth(w http.ResponseWriter, r *http.Request) {
	var a registry.AuthConfig
	if err := json.NewDecoder(io.LimitReader(r.Body, maxAuthBody)).Decode(&a); err != nil {
		writeError(w, http.StatusBadRequest, "invalid auth body: "+err.Error())
		return
	}
	resp, err := s.backend.Login(r.Context(), a)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// saveImages streams a tar (docker save). Errors before the first byte
// get a normal error response.
func (s *Server) saveImages(w http.ResponseWriter, r *http.Request, names []string) {
	if len(names) == 0 {
		writeError(w, http.StatusBadRequest, "no images given to save")
		return
	}
	lw := &lazyWriter{w: w, contentType: "application/x-tar"}
	if err := s.backend.ExportImages(r.Context(), names, lw); err != nil && !lw.started {
		writeErr(w, err)
	}
}

// loadImages reads a tar (docker load) and reports what it loaded.
func (s *Server) loadImages(w http.ResponseWriter, r *http.Request) {
	st := &stream{w: w}
	if err := s.backend.LoadImages(r.Context(), r.Body, st.send); err != nil {
		st.fail(err)
	}
}

// lazyWriter sends the 200 header with the first byte.
type lazyWriter struct {
	w           http.ResponseWriter
	contentType string
	started     bool
}

func (l *lazyWriter) Write(p []byte) (int, error) {
	if !l.started {
		l.started = true
		l.w.Header().Set("Content-Type", l.contentType)
		l.w.WriteHeader(http.StatusOK)
	}
	return l.w.Write(p)
}
