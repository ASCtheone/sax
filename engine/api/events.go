package api

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/moby/moby/api/types/events"
)

// EventBackend serves the event stream.
type EventBackend interface {
	// SubscribeEvents validates filters and returns the kept events they
	// select, then the new ones until cancel.
	SubscribeEvents(filters map[string][]string) (past []events.Message, live <-chan events.Message, cancel func(), err error)
}

// streamEvents is GET /events: with since, the kept events from then;
// then new ones until until (if given) or the client goes.
func (s *Server) streamEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	now := time.Now()
	since, err := parseEventTime(q.Get("since"), now)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	until, err := parseEventTime(q.Get("until"), now)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	f, err := parseFilters(q.Get("filters"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancelCtx := s.streamContext(r)
	defer cancelCtx()
	past, live, cancel, err := s.backend.SubscribeEvents(f)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer cancel()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	flush(w)
	enc := json.NewEncoder(w)
	inRange := func(m events.Message) bool {
		t := time.Unix(0, m.TimeNano)
		return !t.Before(since) && (until.IsZero() || !t.After(until))
	}
	if !since.IsZero() || !until.IsZero() { // dockerd replays history for either
		for _, m := range past {
			if inRange(m) && enc.Encode(m) != nil {
				return
			}
		}
		flush(w)
	}
	var stop <-chan time.Time
	if !until.IsZero() {
		if !until.After(now) {
			return
		}
		t := time.NewTimer(until.Sub(now))
		defer t.Stop()
		stop = t.C
	}
	for {
		select {
		case m, ok := <-live:
			if !ok {
				return // too slow, or the engine is closing
			}
			if !inRange(m) {
				continue
			}
			if enc.Encode(m) != nil {
				return
			}
			flush(w)
		case <-stop:
			return
		case <-ctx.Done():
			return
		}
	}
}

// parseEventTime reads since/until with dockerd's rules.
func parseEventTime(v string, now time.Time) (time.Time, error) { return ParseTimestamp(v, now) }
