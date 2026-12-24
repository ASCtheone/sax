package cmmonitor

import (
	"sort"
	"time"
)

// limiter lets one alert per kind and container through each cooldown;
// it counts the rest and sends the last of them, with the count, once the
// cooldown is over. One goroutine owns it.
type limiter struct {
	cooldown time.Duration
	entries  map[string]limitEntry
}

type limitEntry struct {
	sent       time.Time
	held       int   // alerts held back since sent
	lastHeld   Alert // the latest of them
	hasPending bool
}

func newLimiter(cooldown time.Duration) *limiter {
	return &limiter{cooldown: cooldown, entries: map[string]limitEntry{}}
}

// admit returns the alert to send now, if any. A cooldown of 0 or less
// lets everything through.
func (l *limiter) admit(a Alert, now time.Time) (Alert, bool) {
	if l.cooldown <= 0 {
		return a, true
	}
	k := a.key()
	e, seen := l.entries[k]
	if !seen || now.Sub(e.sent) >= l.cooldown {
		l.entries[k] = limitEntry{sent: now}
		return a.withSuppressed(e.held), true
	}
	l.entries[k] = limitEntry{sent: e.sent, held: e.held + 1, lastHeld: a, hasPending: true}
	return Alert{}, false
}

// flush returns, for each key whose cooldown is over with alerts held
// back, the latest of them carrying how many others there were. Keys
// quiet for a whole cooldown are forgotten.
func (l *limiter) flush(now time.Time) []Alert {
	var out []Alert
	for k, e := range l.entries {
		if now.Sub(e.sent) < l.cooldown {
			continue
		}
		if !e.hasPending {
			delete(l.entries, k)
			continue
		}
		out = append(out, e.lastHeld.withSuppressed(e.held-1))
		l.entries[k] = limitEntry{sent: now}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].key() < out[j].key() })
	return out
}
