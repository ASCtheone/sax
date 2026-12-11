package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
)

// StatsOptions is GET /containers/{id}/stats. Stream sends a sample every
// second; without it one sample is sent, after a first one primes the CPU
// delta unless OneShot.
type StatsOptions struct {
	Stream  bool
	OneShot bool
}

// boolOr is dockerd's BoolValueOrDefault: absent is def; "", 0, no,
// false and none are false; anything else is true.
func boolOr(q url.Values, key string, def bool) bool {
	if !q.Has(key) {
		return def
	}
	switch strings.ToLower(strings.TrimSpace(q.Get(key))) {
	case "", "0", "no", "false", "none":
		return false
	}
	return true
}

// containerStats sends one JSON document per sample. The headers go with
// the first sample, so an unknown container still gets its 404.
func (s *Server) containerStats(w http.ResponseWriter, r *http.Request, ref string) {
	q := r.URL.Query()
	o := StatsOptions{Stream: boolOr(q, "stream", true), OneShot: boolOr(q, "one-shot", false)}
	ctx, cancel := s.streamContext(r)
	defer cancel()
	rc := http.NewResponseController(w)
	// the server resets no deadline between requests on a connection
	defer func() { _ = rc.SetWriteDeadline(time.Time{}) }()
	enc := json.NewEncoder(w)
	started := false
	err := s.backend.ContainerStats(ctx, ref, o, func(st container.StatsResponse) error {
		if !started {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			started = true
		}
		// a client that stops reading cannot hold the stream forever
		_ = rc.SetWriteDeadline(time.Now().Add(clientWriteTimeout))
		if err := enc.Encode(st); err != nil {
			return err
		}
		flush(w)
		return nil
	})
	if err != nil && !started {
		writeErr(w, err)
	}
}
