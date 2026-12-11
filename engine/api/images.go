package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/api/types/registry"

	"github.com/asc/sax/engine/errs"
)

// PullOptions is one POST /images/create?fromImage=...
type PullOptions struct {
	Ref      string // as given by the client (alpine:latest)
	Platform string // os/arch[/variant], empty for the engine's own
	Auth     *registry.AuthConfig
}

// ListOptions is GET /images/json.
type ListOptions struct {
	All bool
}

// PruneOptions is POST /images/prune: All also removes tagged images
// no container uses (docker image prune -a).
type PruneOptions struct {
	All             bool
	Until           time.Time // created before; zero: any
	Labels, NotWith []string  // label and label! filters
}

// ImageStore manages local images.
type ImageStore interface {
	ListImages(ctx context.Context, o ListOptions) ([]image.Summary, error)
	InspectImage(ctx context.Context, name string) (image.InspectResponse, error)
	ImageHistory(ctx context.Context, name string) ([]image.HistoryResponseItem, error)
	RemoveImage(ctx context.Context, name string, force bool) ([]image.DeleteResponse, error)
	TagImage(ctx context.Context, source, repo, tag string) error
	PruneImages(ctx context.Context, o PruneOptions) (image.PruneReport, error)
}

// ImageBackend manages images and moves them in and out.
type ImageBackend interface {
	ImageStore
	ImageTransfer
	ImageRegistry
}

// images routes /images/...; names may contain slashes (ghcr.io/o/r:v1),
// so the path is parsed by hand.
func (s *Server) images(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/images/")
	switch {
	case rest == "json" && r.Method == http.MethodGet:
		s.listImages(w, r)
	case rest == "create" && r.Method == http.MethodPost:
		s.pullImage(w, r)
	case rest == "load" && r.Method == http.MethodPost:
		s.loadImages(w, r)
	case rest == "get" && r.Method == http.MethodGet:
		s.saveImages(w, r, r.URL.Query()["names"])
	case rest == "prune" && r.Method == http.MethodPost:
		s.pruneImages(w, r)
	case rest == "search" && r.Method == http.MethodGet:
		s.searchImages(w, r)
	case strings.HasSuffix(rest, "/attestations") && r.Method == http.MethodGet:
		s.imageAttestations(w, r, strings.TrimSuffix(rest, "/attestations"))
	case strings.HasSuffix(rest, "/json") && r.Method == http.MethodGet:
		s.inspectImage(w, r, strings.TrimSuffix(rest, "/json"))
	case strings.HasSuffix(rest, "/history") && r.Method == http.MethodGet:
		s.imageHistory(w, r, strings.TrimSuffix(rest, "/history"))
	case strings.HasSuffix(rest, "/get") && r.Method == http.MethodGet:
		s.saveImages(w, r, []string{strings.TrimSuffix(rest, "/get")})
	case strings.HasSuffix(rest, "/tag") && r.Method == http.MethodPost:
		s.tagImage(w, r, strings.TrimSuffix(rest, "/tag"))
	case strings.HasSuffix(rest, "/push") && r.Method == http.MethodPost:
		s.pushImage(w, r, strings.TrimSuffix(rest, "/push"))
	case rest != "" && r.Method == http.MethodDelete:
		s.removeImage(w, r, rest)
	default:
		s.notImplemented(w, r)
	}
}

func (s *Server) listImages(w http.ResponseWriter, r *http.Request) {
	raw, err := parseFilters(r.URL.Query().Get("filters"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	f, err := newImageFilter(r.Context(), raw, s.imageCreated, time.Now())
	if err != nil {
		writeErr(w, err)
		return
	}
	list, err := s.backend.ListImages(r.Context(), ListOptions{All: parseBool(r.URL.Query().Get("all"))})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, f.apply(list))
}

// imageCreated is an image's creation time, for before and since: the one
// its list row shows, which falls back to the record's time when the
// config has none.
func (s *Server) imageCreated(ctx context.Context, name string) (time.Time, error) {
	img, err := s.backend.InspectImage(ctx, name)
	if err != nil {
		return time.Time{}, err
	}
	list, err := s.backend.ListImages(ctx, ListOptions{All: true})
	if err != nil {
		return time.Time{}, err
	}
	for _, sum := range list {
		if sum.ID == img.ID {
			return time.Unix(sum.Created, 0), nil
		}
	}
	return time.Time{}, errs.NotFound("No such image: " + name)
}

func (s *Server) inspectImage(w http.ResponseWriter, r *http.Request, name string) {
	resp, err := s.backend.InspectImage(r.Context(), name)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) imageHistory(w http.ResponseWriter, r *http.Request, name string) {
	resp, err := s.backend.ImageHistory(r.Context(), name)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) pruneImages(w http.ResponseWriter, r *http.Request) {
	f, err := parseFilters(r.URL.Query().Get("filters"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var o PruneOptions
	for k, vals := range f {
		switch k {
		case "dangling":
			for _, v := range vals {
				o.All = o.All || !parseBool(v)
			}
		case "until":
			if o.Until, err = parseUntil(vals[0], time.Now()); err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
		case "label":
			o.Labels = vals
		case "label!":
			o.NotWith = vals
		default:
			writeError(w, http.StatusBadRequest, "invalid filter '"+k+"'")
			return
		}
	}
	resp, err := s.backend.PruneImages(r.Context(), o)
	if err != nil {
		writeErr(w, err)
		return
	}
	if resp.ImagesDeleted == nil {
		resp.ImagesDeleted = []image.DeleteResponse{}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) removeImage(w http.ResponseWriter, r *http.Request, name string) {
	resp, err := s.backend.RemoveImage(r.Context(), name, parseBool(r.URL.Query().Get("force")))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) tagImage(w http.ResponseWriter, r *http.Request, name string) {
	q := r.URL.Query()
	if q.Get("repo") == "" {
		writeError(w, http.StatusBadRequest, "repository name must be specified")
		return
	}
	if err := s.backend.TagImage(r.Context(), name, q.Get("repo"), q.Get("tag")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

// pullImage streams Docker's JSON progress messages. Errors before the
// first message get a normal error response; later ones go in the stream.
func (s *Server) pullImage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("fromSrc") != "" {
		writeError(w, http.StatusNotImplemented, "image import is not implemented by sax yet")
		return
	}
	from := q.Get("fromImage")
	if from == "" {
		writeError(w, http.StatusBadRequest, "fromImage is required")
		return
	}
	auth, err := decodeAuth(r.Header.Get(registry.AuthHeader))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid X-Registry-Auth header: "+err.Error())
		return
	}
	ref := from
	if tag := q.Get("tag"); tag != "" {
		sep := ":"
		if strings.Contains(tag, ":") {
			sep = "@"
		}
		ref = from + sep + tag
	}
	st := &stream{w: w}
	err = s.backend.PullImage(r.Context(), PullOptions{Ref: ref, Platform: q.Get("platform"), Auth: auth}, st.send)
	if err != nil {
		st.fail(err)
	}
}

// stream writes newline-delimited JSON messages, flushing each one.
type stream struct {
	mu      sync.Mutex
	w       http.ResponseWriter
	started bool
}

func (st *stream) send(m jsonstream.Message) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.startLocked()
	_ = json.NewEncoder(st.w).Encode(m)
	if f, ok := st.w.(http.Flusher); ok {
		f.Flush()
	}
}

func (st *stream) startLocked() {
	if st.started {
		return
	}
	st.started = true
	st.w.Header().Set("Content-Type", "application/json")
	st.w.WriteHeader(http.StatusOK)
}

// streamError is a jsonstream.Message with the legacy "error" string that
// older clients read.
type streamError struct {
	jsonstream.Message
	ErrorMessage string `json:"error,omitempty"`
}

func (st *stream) fail(err error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if !st.started {
		writeErr(st.w, err)
		return
	}
	_ = json.NewEncoder(st.w).Encode(streamError{
		Message:      jsonstream.Message{Error: &jsonstream.Error{Message: err.Error()}},
		ErrorMessage: err.Error(),
	})
}

// decodeAuth reads the X-Registry-Auth header (base64url JSON; padded or
// not, std alphabet tolerated). Empty means anonymous.
func decodeAuth(h string) (*registry.AuthConfig, error) {
	if h == "" {
		return nil, nil
	}
	var raw []byte
	var err error
	for _, enc := range []*base64.Encoding{base64.URLEncoding, base64.RawURLEncoding, base64.StdEncoding, base64.RawStdEncoding} {
		if raw, err = enc.DecodeString(h); err == nil {
			break
		}
	}
	if err != nil {
		return nil, errors.New("not base64")
	}
	var a registry.AuthConfig
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, errors.New("not JSON")
	}
	return &a, nil
}

// parseBool accepts Docker's boolean query values.
func parseBool(s string) bool {
	switch strings.ToLower(s) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// writeErr answers with the status errs assigns to err; 304 has no body.
func writeErr(w http.ResponseWriter, err error) {
	code := errs.Status(err)
	if code == http.StatusNotModified {
		w.WriteHeader(code)
		return
	}
	writeError(w, code, err.Error())
}

// parseUntil reads a prune's until: a duration back from now, Unix
// seconds or a timestamp.
func parseUntil(v string, now time.Time) (time.Time, error) {
	t, err := parseEventTime(v, now)
	if err != nil || t.IsZero() {
		return time.Time{}, fmt.Errorf("invalid until filter %q", v)
	}
	return t, nil
}
