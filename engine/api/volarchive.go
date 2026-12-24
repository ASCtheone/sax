package api

import (
	"context"
	"io"
	"net/http"
)

// VolumeExportOptions is GET /sax/volumes/{name}/export's query.
type VolumeExportOptions struct {
	Gzip  bool // ?compress=gzip
	Pause bool // ?pause=1: freeze the running containers that mount it meanwhile
}

// VolumeImportOptions is PUT /sax/volumes/{name}/import's query.
type VolumeImportOptions struct {
	Replace bool // ?replace=1: overwrite a volume that has data
}

// VolumeImportReport is PUT /sax/volumes/{name}/import's answer.
type VolumeImportReport struct {
	Entries int // files, directories and links restored
	Skipped int // devices and FIFOs, which an import doesn't make
}

// VolumeArchiveBackend backs up and restores volumes: sax's own
// endpoints, beside Docker's.
type VolumeArchiveBackend interface {
	// VolumeExport writes the volume's data as a tar to w.
	VolumeExport(ctx context.Context, name string, o VolumeExportOptions, w io.Writer) error
	// VolumeImport fills the volume from a tar, gzipped or not.
	VolumeImport(ctx context.Context, name string, o VolumeImportOptions, r io.Reader) (VolumeImportReport, error)
}

// volumeExport streams the volume as a tar. Errors before the first byte
// get their status; a failure after it breaks the transfer, so the
// client never takes a short archive for a whole one.
func (s *Server) volumeExport(w http.ResponseWriter, r *http.Request) {
	b, ok := s.backend.(VolumeArchiveBackend)
	if !ok {
		s.notImplemented(w, r)
		return
	}
	q := r.URL.Query()
	o := VolumeExportOptions{Pause: parseBool(q.Get("pause"))}
	switch q.Get("compress") {
	case "", "none":
	case "gzip":
		o.Gzip = true
	default:
		writeError(w, http.StatusBadRequest, "compress must be gzip or none")
		return
	}
	contentType := "application/x-tar"
	if o.Gzip {
		contentType = "application/gzip"
	}
	rc := http.NewResponseController(w)
	defer clearDeadlines(rc)
	lw := &lazyWriter{w: w, contentType: contentType}
	err := b.VolumeExport(r.Context(), r.PathValue("name"), o, deadlineWriter{lw, rc})
	switch {
	case err != nil && lw.started:
		s.log.Printf("export volume %s: %v", r.PathValue("name"), err)
		panic(http.ErrAbortHandler)
	case err != nil:
		writeErr(w, err)
	case !lw.started: // an empty body is still a 200
		lw.Write(nil) //nolint:errcheck // nothing to write
	}
}

// volumeImport fills the volume from the request body.
func (s *Server) volumeImport(w http.ResponseWriter, r *http.Request) {
	b, ok := s.backend.(VolumeArchiveBackend)
	if !ok {
		s.notImplemented(w, r)
		return
	}
	rc := http.NewResponseController(w)
	defer clearDeadlines(rc)
	o := VolumeImportOptions{Replace: parseBool(r.URL.Query().Get("replace"))}
	rep, err := b.VolumeImport(r.Context(), r.PathValue("name"), o, deadlineReader{r.Body, rc})
	s.reply(w, http.StatusOK, rep, err)
}
