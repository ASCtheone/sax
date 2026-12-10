package api

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/moby/moby/api/types/events"

	"github.com/asc/sax/engine/errs"
)

type fakeEvents struct {
	past    []events.Message
	live    chan events.Message
	filters map[string][]string
}

func (f *fakeEvents) SubscribeEvents(filters map[string][]string) ([]events.Message, <-chan events.Message, func(), error) {
	if _, bad := filters["bogus"]; bad {
		return nil, nil, nil, errs.Invalid("invalid filter 'bogus'")
	}
	f.filters = filters
	return f.past, f.live, func() {}, nil
}

func msgAt(t time.Time, action string) events.Message {
	return events.Message{Type: events.ContainerEventType, Action: events.Action(action), Actor: events.Actor{ID: "c1"},
		Time: t.Unix(), TimeNano: t.UnixNano()}
}

func readEvents(t *testing.T, url string, n int) []events.Message {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	dec := json.NewDecoder(bufio.NewReader(resp.Body))
	var out []events.Message
	for len(out) < n {
		var m events.Message
		if err := dec.Decode(&m); err != nil {
			break
		}
		out = append(out, m)
	}
	return out
}

func TestEventStream(t *testing.T) {
	now := time.Now()
	fe := &fakeEvents{past: []events.Message{msgAt(now.Add(-time.Hour), "create"), msgAt(now.Add(-time.Minute), "start")},
		live: make(chan events.Message, 4)}
	s := newTestServer(fakeBackend{fakeImages: &fakeImages{}, fakeContainers: &fakeContainers{}, fakeNetworks: &fakeNetworks{}, fakeEvents: fe})
	srv := httptest.NewServer(s)
	defer srv.Close()

	// since and an until in the past: the kept events in range, then the end
	got := readEvents(t, fmt.Sprintf("%s/events?since=%d&until=%d", srv.URL, now.Add(-2*time.Minute).Unix(), now.Unix()), 10)
	if len(got) != 1 || got[0].Action != "start" {
		t.Fatalf("range = %+v", got)
	}
	// until alone replays the kept events up to it, as dockerd does
	got = readEvents(t, fmt.Sprintf("%s/events?until=%d", srv.URL, now.Add(-30*time.Minute).Unix()), 10)
	if len(got) != 1 || got[0].Action != "create" {
		t.Fatalf("until only = %+v", got)
	}
	// no since: no past events, live ones until the client goes
	fe.live <- msgAt(time.Now(), "die")
	got = readEvents(t, srv.URL+`/events?filters={"type":{"container":true}}`, 1)
	if len(got) != 1 || got[0].Action != "die" || fe.filters["type"][0] != "container" {
		t.Fatalf("live = %+v %v", got, fe.filters)
	}
	// until in the future: the kept events, then the stream ends at it
	start := time.Now()
	end := time.Now().Add(300 * time.Millisecond)
	got = readEvents(t, fmt.Sprintf("%s/events?until=%d.%09d", srv.URL, end.Unix(), end.Nanosecond()), 10)
	if len(got) != 2 || time.Since(start) < 250*time.Millisecond || time.Since(start) > 3*time.Second {
		t.Fatalf("until = %+v after %v", got, time.Since(start))
	}
	for _, bad := range []string{"/events?since=nope", "/events?until=x1", "/events?filters=nope", `/events?filters={"bogus":{"x":true}}`} {
		if rec := do(t, s, http.MethodGet, bad); rec.Code != 400 {
			t.Errorf("%s = %d", bad, rec.Code)
		}
	}
}

func TestParseEventTime(t *testing.T) {
	now := time.Unix(1000, 0)
	for in, want := range map[string]time.Time{
		"":                     {},
		"1700000000":           time.Unix(1700000000, 0),
		"1700000000.5":         time.Unix(1700000000, 500000000),
		"2026-01-02T03:04:05Z": time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		"10s":                  time.Unix(990, 0),
		"1700000000.000000001": time.Unix(1700000000, 1),
	} {
		got, err := parseEventTime(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("%q = %v %v, want %v", in, got, err, want)
		}
	}
	if _, err := parseEventTime("soon", now); err == nil {
		t.Fatal("bad time accepted")
	}
}
