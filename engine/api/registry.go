package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/registry"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// AttestationOptions selects an image's attestation statements.
type AttestationOptions struct {
	Platform       *ocispec.Platform // nil: the engine's own
	PredicateTypes []string          // empty: all
	Statement      bool              // include the statement JSON
}

// ImageRegistry answers questions about registries and image metadata.
type ImageRegistry interface {
	SearchImages(ctx context.Context, term string, limit int, filters map[string][]string, auth *registry.AuthConfig) ([]registry.SearchResult, error)
	DistributionInspect(ctx context.Context, name string, auth *registry.AuthConfig) (registry.DistributionInspect, error)
	ImageAttestations(ctx context.Context, name string, o AttestationOptions) ([]image.AttestationStatement, error)
}

// searchImages is docker search. As with dockerd, a bad auth header is
// ignored: searching needs none.
func (s *Server) searchImages(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 0
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "invalid limit specified")
			return
		}
		limit = n
	}
	f, err := parseFilters(q.Get("filters"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	auth, _ := decodeAuth(r.Header.Get(registry.AuthHeader))
	res, err := s.backend.SearchImages(r.Context(), q.Get("term"), limit, f, auth)
	s.reply(w, http.StatusOK, res, err)
}

// distributionInspect is GET /distribution/{name}/json.
func (s *Server) distributionInspect(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/distribution/"), "/json")
	auth, _ := decodeAuth(r.Header.Get(registry.AuthHeader))
	res, err := s.backend.DistributionInspect(r.Context(), name, auth)
	s.reply(w, http.StatusOK, res, err)
}

// imageAttestations is GET /images/{name}/attestations.
func (s *Server) imageAttestations(w http.ResponseWriter, r *http.Request, name string) {
	q := r.URL.Query()
	o := AttestationOptions{PredicateTypes: q["type"], Statement: parseBool(q.Get("statement"))}
	switch ps := q["platform"]; len(ps) {
	case 0:
	case 1:
		var p ocispec.Platform
		if err := json.Unmarshal([]byte(ps[0]), &p); err != nil {
			writeError(w, http.StatusBadRequest, "invalid platform: "+err.Error())
			return
		}
		o.Platform = &p
	default:
		writeError(w, http.StatusBadRequest, "only one platform is supported")
		return
	}
	res, err := s.backend.ImageAttestations(r.Context(), name, o)
	s.reply(w, http.StatusOK, res, err)
}
