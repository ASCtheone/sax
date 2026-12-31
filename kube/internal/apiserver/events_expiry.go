package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/asc/sax/kube/internal/store"
)

// DefaultEventTTL is how long an event is kept after it was last seen:
// kube-apiserver's --event-ttl.
const DefaultEventTTL = time.Hour

// Expiry sweeps run every eventSweepEvery, deleting at most
// eventSweepBatch events each, so that a backlog (after a leader change, or
// a storm of events) is deleted over several sweeps, not in one burst of
// Raft writes.
const (
	eventSweepEvery = time.Minute
	eventSweepBatch = 1000
	eventSweepPage  = 500
)

// ExpireEvents deletes events last seen more than ttl ago, every interval,
// until ctx is done. Kubernetes gives each event an etcd lease; sax's
// store has none, so the leader sweeps instead (like Compact, on a
// replicated store the followers leave it to the leader): one writer, and
// each delete a single Raft entry, conditional on the event's revision so
// that one updated since it was read (a count bumped) is kept.
func (s *Server) ExpireEvents(ctx context.Context, ttl, interval time.Duration, logf func(string, ...any)) {
	if interval <= 0 {
		interval = eventSweepEvery
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if s.follower() {
			continue
		}
		if _, err := s.expireEvents(ctx, ttl, eventSweepBatch); err != nil {
			logf("expire events: %v", err)
		}
	}
}

// expireEvents is one sweep: it deletes up to limit expired events, and
// says how many it deleted.
func (s *Server) expireEvents(ctx context.Context, ttl time.Duration, limit int) (int, error) {
	cutoff := s.now().Add(-ttl)
	deleted, after := 0, ""
	for deleted < limit && ctx.Err() == nil {
		page, err := s.st.List(eventsPrefix, store.ListOptions{Limit: eventSweepPage, After: after})
		if err != nil {
			return deleted, err
		}
		for _, kv := range page.Items {
			after = kv.Key
			if deleted >= limit || !expired(kv.Value, cutoff) {
				continue
			}
			_, err := s.st.Delete(kv.Key, kv.ModRevision)
			switch {
			case err == nil:
				deleted++
			case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrConflict):
			default:
				return deleted, err
			}
		}
		if !page.More {
			break
		}
	}
	return deleted, nil
}

// expired is whether a stored event was last seen before cutoff; one that
// doesn't decode is left alone.
func expired(data []byte, cutoff time.Time) bool {
	var e corev1.Event
	if err := json.Unmarshal(data, &e); err != nil {
		return false
	}
	return lastSeen(&e).Before(cutoff)
}
