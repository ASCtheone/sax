package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/asc/sax/engine/egress"
)

// EgressDecision is one decision of a sandbox network's egress proxy.
type EgressDecision = egress.Decision

// EgressPolicy is a sandbox network's allow-list (egress rules, comma
// separated): PUT /sax/networks/{ref}/egress's body and answer.
type EgressPolicy struct {
	Allow string
}

// EgressBackend serves sax's sandbox endpoints: the proxy's decisions
// (GET /sax/networks/{ref}/egress/log) and the allow-list
// (PUT /sax/networks/{ref}/egress).
type EgressBackend interface {
	EgressLog(ctx context.Context, ref string, tail int) ([]EgressDecision, error)
	WatchEgress(ctx context.Context, ref string) (<-chan EgressDecision, func(), error)
	SetEgressPolicy(ctx context.Context, ref, allow string) (string, error)
}

// egressLog answers the last ?tail decisions (0 or none: all the engine
// keeps) as JSON lines, then, with ?follow, each new one until the
// client goes. A decision made while the backlog is read may come twice,
// never not at all.
func (s *Server) egressLog(w http.ResponseWriter, r *http.Request) {
	b, ok := s.backend.(EgressBackend)
	if !ok {
		s.notImplemented(w, r)
		return
	}
	ref, q := r.PathValue("ref"), r.URL.Query()
	tail := 0
	if v := q.Get("tail"); v != "" && v != "all" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "tail must be a number of decisions or all")
			return
		}
		tail = n
	}
	follow := parseBool(q.Get("follow"))
	var watch <-chan EgressDecision
	if follow { // before the backlog: nothing is missed
		ch, stop, err := b.WatchEgress(r.Context(), ref)
		if err != nil {
			writeErr(w, err)
			return
		}
		defer stop()
		watch = ch
	}
	backlog, err := b.EgressLog(r.Context(), ref, tail)
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	for _, d := range backlog {
		if enc.Encode(d) != nil {
			return
		}
	}
	flush(w)
	if !follow {
		return
	}
	ctx, cancel := s.streamContext(r)
	defer cancel()
	for {
		select {
		case d, ok := <-watch:
			if !ok || enc.Encode(d) != nil { // !ok: the network is gone
				return
			}
			flush(w)
		case <-ctx.Done():
			return
		}
	}
}

func (s *Server) setEgressPolicy(w http.ResponseWriter, r *http.Request) {
	b, ok := s.backend.(EgressBackend)
	if !ok {
		s.notImplemented(w, r)
		return
	}
	var req EgressPolicy
	if !decodeBody(w, r, &req) {
		return
	}
	allow, err := b.SetEgressPolicy(r.Context(), r.PathValue("ref"), req.Allow)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, EgressPolicy{Allow: allow})
}
