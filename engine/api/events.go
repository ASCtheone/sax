package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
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

// parseEventTime reads since/until: Unix seconds with optional fraction
// (what the CLI sends), RFC 3339, or a duration back from now.
func parseEventTime(v string, now time.Time) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	if secs, frac, ok := strings.Cut(v, "."); ok || isDigits(v) {
		s, err1 := strconv.ParseInt(secs, 10, 64)
		var ns int64
		var err2 error
		if ok {
			frac = (frac + "000000000")[:9]
			ns, err2 = strconv.ParseInt(frac, 10, 64)
		}
		if err1 == nil && err2 == nil {
			return time.Unix(s, ns), nil
		}
	}
	if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
		return t, nil
	}
	if d, err := time.ParseDuration(v); err == nil {
		return now.Add(-d), nil
	}
	return time.Time{}, fmt.Errorf("invalid timestamp %q", v)
}
