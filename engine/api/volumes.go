package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/moby/moby/api/types/volume"
)

// VolumeBackend manages volumes.
type VolumeBackend interface {
	VolumeList(ctx context.Context, filters map[string][]string) (volume.ListResponse, error)
	VolumeInspect(ctx context.Context, name string) (volume.Volume, error)
	VolumeCreate(ctx context.Context, req volume.CreateRequest) (volume.Volume, error)
	VolumeRemove(ctx context.Context, name string, force bool) error
	VolumePrune(ctx context.Context, filters map[string][]string) (volume.PruneReport, error)
}

// volumes routes /volumes and /volumes/...
func (s *Server) volumes(w http.ResponseWriter, r *http.Request) {
	name := strings.Trim(strings.TrimPrefix(r.URL.Path, "/volumes"), "/")
	switch {
	case name == "" && r.Method == http.MethodGet:
		f, err := parseFilters(r.URL.Query().Get("filters"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		resp, err := s.backend.VolumeList(r.Context(), f)
		s.reply(w, http.StatusOK, resp, err)
	case name == "create" && r.Method == http.MethodPost:
		var req volume.CreateRequest
		if decodeBody(w, r, &req) {
			v, err := s.backend.VolumeCreate(r.Context(), req)
			s.reply(w, http.StatusCreated, v, err)
		}
	case name == "prune" && r.Method == http.MethodPost:
		f, err := parseFilters(r.URL.Query().Get("filters"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		rep, err := s.backend.VolumePrune(r.Context(), f)
		s.reply(w, http.StatusOK, rep, err)
	case name != "" && !strings.Contains(name, "/") && r.Method == http.MethodGet:
		v, err := s.backend.VolumeInspect(r.Context(), name)
		s.reply(w, http.StatusOK, v, err)
	case name != "" && !strings.Contains(name, "/") && r.Method == http.MethodDelete:
		if err := s.backend.VolumeRemove(r.Context(), name, parseBool(r.URL.Query().Get("force"))); err != nil {
			writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case name != "" && !strings.Contains(name, "/") && r.Method == http.MethodPut:
		// dockerd without swarm: only cluster volumes can be updated
		writeError(w, http.StatusServiceUnavailable, "volume update only valid for cluster volumes, but swarm is unavailable")
	default:
		s.notImplemented(w, r)
	}
}

// reply answers v with status, or the error.
func (s *Server) reply(w http.ResponseWriter, status int, v any, err error) {
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, status, v)
}
