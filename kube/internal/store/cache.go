package store

import (
	"strings"
	"sync"
)

// The watch cache keeps the latest writes' events in memory, as
// kube-apiserver's does, so that a watch reads them there instead of in
// the database: every watch was reading the log, in its own transaction,
// at every write. A watch whose revision is older than the cache's
// oldest event reads the log until it reaches the cache.

// Watch cache bounds: the most events, and the most bytes of values, it
// keeps.
const (
	cacheEvents = 8192
	cacheBytes  = 64 << 20
)

// watchCache is a ring of the events of the revisions after start, up to
// start+n, in order: every revision is a write's, so the event of
// revision r is at (head + r - start - 1) mod len(ring).
type watchCache struct {
	mu      sync.RWMutex
	ring    []Event
	head, n int
	start   int64 // the revision before the oldest event
	bytes   int
	compact int64 // the store's compacted revision
	maxN    int
	maxB    int
}

func newWatchCache(rev, compact int64, maxEvents, maxBytes int) *watchCache {
	return &watchCache{ring: make([]Event, maxEvents), start: rev, compact: compact, maxN: maxEvents, maxB: maxBytes}
}

// reset empties the cache at revision rev (a replaced store's).
func (c *watchCache) reset(rev, compact int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.ring)
	c.head, c.n, c.start, c.bytes, c.compact = 0, 0, rev, 0, compact
}

// add appends the events of the next revisions, in order, and notes a
// compaction (0: none).
func (c *watchCache) add(evs []Event, compacted int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.compact = max(c.compact, compacted)
	for _, ev := range evs {
		if ev.KV.ModRevision != c.start+int64(c.n)+1 {
			// not the next revision: the cache restarts at it
			clear(c.ring)
			c.head, c.n, c.start, c.bytes = 0, 0, ev.KV.ModRevision-1, 0
		}
		for c.n == c.maxN || (c.n > 0 && c.bytes+size(ev) > c.maxB) {
			c.drop()
		}
		c.ring[(c.head+c.n)%c.maxN] = ev
		c.n++
		c.bytes += size(ev)
	}
}

// drop forgets the oldest event.
func (c *watchCache) drop() {
	c.bytes -= size(c.ring[c.head])
	c.ring[c.head] = Event{}
	c.head = (c.head + 1) % c.maxN
	c.n--
	c.start++
}

func size(ev Event) int { return len(ev.KV.Key) + len(ev.KV.Value) }

// cacheRead is what a watch read from the cache.
type cacheRead struct {
	evs []Event
	// last is the last revision read; hit is false when the cache does
	// not hold every revision after the one asked for (read the log).
	last int64
	hit  bool
	// compacted: the revision asked for is compacted.
	compacted int64
}

// after returns up to limit events of keys starting with prefix after
// revision last.
func (c *watchCache) after(prefix string, last int64, limit int) cacheRead {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if last < c.compact {
		return cacheRead{last: last, compacted: c.compact}
	}
	end := c.start + int64(c.n)
	if last < c.start {
		return cacheRead{last: last}
	}
	res := cacheRead{last: max(last, end), hit: true}
	for r := last + 1; r <= end; r++ {
		ev := c.ring[(c.head+int(r-c.start-1))%c.maxN]
		if !strings.HasPrefix(ev.KV.Key, prefix) {
			continue
		}
		res.evs = append(res.evs, ev)
		if len(res.evs) == limit {
			res.last = r
			break
		}
	}
	return res
}
