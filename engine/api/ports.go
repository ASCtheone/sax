package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/asc/sax/engine/ports"
)

// PortBackend reports published ports. GET /sax/ports is sax's own
// endpoint (not Docker's): the machine follows it to mirror published
// ports on the Mac.
type PortBackend interface {
	PublishedPorts() []ports.Mapping
	WatchPorts() (<-chan struct{}, func())
}

// PortSnapshot is one message of /sax/ports.
type PortSnapshot struct {
	Ports []ports.Mapping `json:"ports"`
}

// publishedPorts answers the current ports; with watch=1 it then streams
// a new snapshot, one JSON object per line, after every change.
func (s *Server) publishedPorts(w http.ResponseWriter, r *http.Request) {
	if !parseBool(r.URL.Query().Get("watch")) {
		writeJSON(w, http.StatusOK, PortSnapshot{Ports: s.backend.PublishedPorts()})
		return
	}
	ctx, cancel := s.streamContext(r)
	defer cancel()
	changes, stop := s.backend.WatchPorts() // before the first snapshot: no change is missed
	defer stop()
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	for {
		if err := enc.Encode(PortSnapshot{Ports: s.backend.PublishedPorts()}); err != nil {
			return
		}
		flush(w)
		select {
		case <-changes:
		case <-ctx.Done():
			return
		}
	}
}

// TakeoverBackend moves published ports between containers.
type TakeoverBackend interface {
	TakeoverPorts(ctx context.Context, ref, from string) ([]ports.Mapping, error)
}

// takeoverPorts is POST /sax/containers/{id}/ports/takeover?from=OLD, sax's
// own endpoint: the container takes over OLD's published ports without
// their listeners closing, a rolling update's switch (sax cmm up --rollout).
func (s *Server) takeoverPorts(w http.ResponseWriter, r *http.Request) {
	b, ok := s.backend.(TakeoverBackend)
	if !ok {
		s.notImplemented(w, r)
		return
	}
	from := r.URL.Query().Get("from")
	if from == "" {
		writeError(w, http.StatusBadRequest, "from: the container whose ports to take over is required")
		return
	}
	ms, err := b.TakeoverPorts(r.Context(), r.PathValue("id"), from)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, PortSnapshot{Ports: ms})
}
