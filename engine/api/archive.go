package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/moby/moby/api/types/container"
)

// ExtractOptions is PUT /containers/{id}/archive.
type ExtractOptions struct {
	// NoOverwriteDirNonDir refuses replacing a directory with a file or a
	// file with a directory.
	NoOverwriteDirNonDir bool
	// CopyUIDGID gives the files to the container's user.
	CopyUIDGID bool
}

// ContainerArchive copies files in and out of containers (docker cp) and
// exports their filesystem.
type ContainerArchive interface {
	ContainerStatPath(ctx context.Context, ref, path string) (container.PathStat, error)
	// ContainerArchivePath's reader must be closed.
	ContainerArchivePath(ctx context.Context, ref, path string) (io.ReadCloser, container.PathStat, error)
	ContainerExtractToDir(ctx context.Context, ref, path string, o ExtractOptions, content io.Reader) error
	ContainerExport(ctx context.Context, ref string, w io.Writer) error
}

const pathStatHeader = "X-Docker-Container-Path-Stat"

// containerArchive serves /containers/{id}/archive: HEAD stats path, GET
// sends it as a tar, PUT unpacks a tar into it.
func (s *Server) containerArchive(w http.ResponseWriter, r *http.Request, ref string) {
	q := r.URL.Query()
	path := q.Get("path")
	if path == "" {
		writeError(w, http.StatusBadRequest, "Path cannot be empty")
		return
	}
	ctx := r.Context()
	rc := http.NewResponseController(w)
	defer clearDeadlines(rc)
	switch r.Method {
	case http.MethodHead:
		st, err := s.backend.ContainerStatPath(ctx, ref, path)
		if err != nil {
			writeErr(w, err)
			return
		}
		if err := setPathStat(w, st); err != nil {
			writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		tar, st, err := s.backend.ContainerArchivePath(ctx, ref, path)
		if err != nil {
			writeErr(w, err)
			return
		}
		defer tar.Close()
		if err := setPathStat(w, st); err != nil {
			writeErr(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/x-tar")
		w.WriteHeader(http.StatusOK)
		if _, err := io.Copy(deadlineWriter{w, rc}, tar); err != nil {
			panic(http.ErrAbortHandler) // a broken transfer, not a short tar
		}
	case http.MethodPut:
		o := ExtractOptions{NoOverwriteDirNonDir: boolOr(q, "noOverwriteDirNonDir", false), CopyUIDGID: boolOr(q, "copyUIDGID", false)}
		if err := s.backend.ContainerExtractToDir(ctx, ref, path, o, deadlineReader{r.Body, rc}); err != nil {
			writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusOK)
	default:
		s.notImplemented(w, r)
	}
}

// setPathStat is the stat header: base64 of the JSON, as dockerd's.
func setPathStat(w http.ResponseWriter, st container.PathStat) error {
	b, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encode path stat: %w", err)
	}
	w.Header().Set(pathStatHeader, base64.StdEncoding.EncodeToString(b))
	return nil
}

// containerExport streams the container's filesystem as a tar. The
// headers go with the first bytes, so an unknown container gets its 404.
func (s *Server) containerExport(w http.ResponseWriter, r *http.Request, ref string) {
	rc := http.NewResponseController(w)
	defer clearDeadlines(rc)
	lw := &lazyWriter{w: w, contentType: "application/x-tar"}
	err := s.backend.ContainerExport(r.Context(), ref, deadlineWriter{lw, rc})
	switch {
	case err != nil && lw.started:
		panic(http.ErrAbortHandler) // a broken transfer, not a short tar
	case err != nil:
		writeErr(w, err)
	}
}

// The container stays locked while its files stream: a client that stops
// reading or sending must not hold it forever.
type deadlineWriter struct {
	w  io.Writer
	rc *http.ResponseController
}

func (d deadlineWriter) Write(p []byte) (int, error) {
	_ = d.rc.SetWriteDeadline(time.Now().Add(clientWriteTimeout))
	return d.w.Write(p)
}

type deadlineReader struct {
	r  io.Reader
	rc *http.ResponseController
}

func (d deadlineReader) Read(p []byte) (int, error) {
	_ = d.rc.SetReadDeadline(time.Now().Add(clientWriteTimeout))
	return d.r.Read(p)
}

// clearDeadlines: the server resets none between requests on a connection.
func clearDeadlines(rc *http.ResponseController) {
	_ = rc.SetWriteDeadline(time.Time{})
	_ = rc.SetReadDeadline(time.Time{})
}
