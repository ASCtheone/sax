package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/moby/moby/api/types/common"
	"github.com/moby/moby/api/types/container"
)

// CommitOptions is a docker commit request.
type CommitOptions struct {
	Container, Repo, Tag string
	Author, Comment      string
	Pause                bool
	Changes              []string          // Dockerfile instructions
	Config               *container.Config // nil: the container's
}

// commitContainer is POST /commit: 201 with the new image's ID.
func (s *Server) commitContainer(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var cfg *container.Config
	if err := json.NewDecoder(io.LimitReader(r.Body, maxCreateBody)).Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid config: "+err.Error())
		return
	}
	o := CommitOptions{
		Container: q.Get("container"), Repo: q.Get("repo"), Tag: q.Get("tag"),
		Author: q.Get("author"), Comment: q.Get("comment"), Pause: boolOr(q, "pause", true),
		Changes: q["changes"], Config: cfg,
	}
	if o.Container == "" {
		writeError(w, http.StatusBadRequest, "No container specified")
		return
	}
	id, err := s.backend.CommitContainer(r.Context(), o)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, common.IDResponse{ID: id})
}

// containerChanges is docker diff.
func (s *Server) containerChanges(w http.ResponseWriter, r *http.Request, ref string) {
	cs, err := s.backend.ContainerChanges(r.Context(), ref)
	if err != nil {
		writeErr(w, err)
		return
	}
	if cs == nil {
		cs = []container.FilesystemChange{}
	}
	writeJSON(w, http.StatusOK, cs)
}
