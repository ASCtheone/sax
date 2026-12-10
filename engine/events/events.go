// Package events is the engine's event bus: what GET /events streams. It
// keeps the most recent events for "since" queries and fans new ones out
// to subscribers; a subscriber too slow to keep up is dropped rather than
// blocking the engine.
package events

import (
	"sync"
	"time"

	"github.com/moby/moby/api/types/events"
)

const (
	// History is how many past events the bus keeps (dockerd keeps 1024
	// too).
	History = 1024
	// subscriberBuffer is how far a subscriber may fall behind.
	subscriberBuffer = 1024
)

// Bus publishes events.
type Bus struct {
	mu     sync.Mutex
	past   []events.Message // ring of the last History events
	next   int              // where the next event goes once past is full
	subs   map[int]*sub
	nextID int
	now    func() time.Time
}

type sub struct {
	ch     chan events.Message
	filter Filter
}

// New returns an empty bus.
func New() *Bus { return &Bus{subs: map[int]*sub{}, now: time.Now} }

// Publish records an event of typ with action about the actor id.
func (b *Bus) Publish(typ events.Type, action events.Action, id string, attrs map[string]string) {
	if b == nil {
		return
	}
	if attrs == nil {
		attrs = map[string]string{}
	}
	t := b.now()
	msg := events.Message{Type: typ, Action: action, Actor: events.Actor{ID: id, Attributes: attrs},
		Scope: "local", Time: t.Unix(), TimeNano: t.UnixNano()}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.past) < History {
		b.past = append(b.past, msg)
	} else {
		b.past[b.next] = msg
		b.next = (b.next + 1) % History
	}
	for id, s := range b.subs {
		if !s.filter.Include(msg) {
			continue
		}
		select {
		case s.ch <- msg:
		default: // too slow: drop it, its stream ends
			close(s.ch)
			delete(b.subs, id)
		}
	}
}

// Subscribe returns the kept events f includes, oldest first, and a
// channel of the new ones until cancel; the channel closes on cancel or
// when the subscriber falls too far behind.
func (b *Bus) Subscribe(f Filter) (past []events.Message, live <-chan events.Message, cancel func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.past {
		msg := b.past[(b.next+i)%len(b.past)]
		if f.Include(msg) {
			past = append(past, msg)
		}
	}
	id := b.nextID
	b.nextID++
	s := &sub{ch: make(chan events.Message, subscriberBuffer), filter: f}
	b.subs[id] = s
	return past, s.ch, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if _, ok := b.subs[id]; ok {
			close(s.ch)
			delete(b.subs, id)
		}
	}
}
