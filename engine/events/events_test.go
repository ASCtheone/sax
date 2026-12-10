package events

import (
	"fmt"
	"testing"
	"time"

	"github.com/moby/moby/api/types/events"

	"github.com/asc/sax/engine/errs"
)

func TestPublishSubscribe(t *testing.T) {
	b := New()
	b.Publish(events.ContainerEventType, events.ActionCreate, "c1", map[string]string{"name": "web"})
	past, live, cancel := b.Subscribe(Filter{"type": {"container"}})
	if len(past) != 1 || past[0].Actor.Attributes["name"] != "web" || past[0].Scope != "local" || past[0].TimeNano == 0 {
		t.Fatalf("past = %+v", past)
	}
	b.Publish(events.NetworkEventType, events.ActionCreate, "n1", nil) // filtered out
	b.Publish(events.ContainerEventType, events.ActionStart, "c1", nil)
	select {
	case m := <-live:
		if m.Action != events.ActionStart || m.Actor.Attributes == nil {
			t.Fatalf("live = %+v", m)
		}
	case <-time.After(time.Second):
		t.Fatal("no live event")
	}
	cancel()
	cancel()
	if _, ok := <-live; ok {
		t.Fatal("channel open after cancel")
	}
	var nilBus *Bus
	nilBus.Publish(events.ContainerEventType, events.ActionStart, "x", nil) // no-op
}

func TestHistoryRing(t *testing.T) {
	b := New()
	for i := 0; i < History+10; i++ {
		b.Publish(events.ContainerEventType, events.ActionStart, fmt.Sprint(i), nil)
	}
	past, _, cancel := b.Subscribe(nil)
	defer cancel()
	if len(past) != History || past[0].Actor.ID != "10" || past[len(past)-1].Actor.ID != fmt.Sprint(History+9) {
		t.Fatalf("ring = %d events, %s..%s", len(past), past[0].Actor.ID, past[len(past)-1].Actor.ID)
	}
}

func TestSlowSubscriberDropped(t *testing.T) {
	b := New()
	_, live, cancel := b.Subscribe(nil)
	defer cancel()
	for i := 0; i <= subscriberBuffer; i++ {
		b.Publish(events.ContainerEventType, events.ActionStart, "c", nil)
	}
	n := 0
	for range live {
		n++
	}
	if n != subscriberBuffer {
		t.Fatalf("got %d before the drop", n)
	}
}

func TestFilter(t *testing.T) {
	ctr := events.Message{Type: events.ContainerEventType, Action: "exec_start: sh -c ls",
		Actor: events.Actor{ID: "abcdef123", Attributes: map[string]string{"name": "web", "image": "nginx:alpine", "com.example": "x"}}}
	img := events.Message{Type: events.ImageEventType, Action: events.ActionPull,
		Actor: events.Actor{ID: "localhost:5000/app:v1", Attributes: map[string]string{"name": "localhost:5000/app:v1"}}}
	net := events.Message{Type: events.NetworkEventType, Action: events.ActionConnect,
		Actor: events.Actor{ID: "n123", Attributes: map[string]string{"name": "app", "container": "abcdef123"}}}
	for _, c := range []struct {
		f    Filter
		msg  events.Message
		want bool
	}{
		{nil, ctr, true},
		{Filter{"type": {"container", "image"}}, img, true},
		{Filter{"type": {"network"}}, ctr, false},
		{Filter{"event": {"exec_start"}}, ctr, true},
		{Filter{"event": {"exec_start: sh -c ls"}}, ctr, true},
		{Filter{"event": {"die"}}, ctr, false},
		{Filter{"container": {"abc"}}, ctr, true},
		{Filter{"container": {"web"}}, ctr, true},
		{Filter{"container": {"we"}}, ctr, true},
		{Filter{"container": {"eb"}}, ctr, false},
		{Filter{"container": {"web"}}, net, false},
		{Filter{"network": {"app"}}, net, true},
		{Filter{"image": {"nginx"}}, ctr, true},
		{Filter{"image": {"nginx:alpine"}}, ctr, true},
		{Filter{"image": {"localhost:5000/app"}}, img, true},
		{Filter{"image": {"redis"}}, ctr, false},
		{Filter{"label": {"com.example=x"}}, ctr, true},
		{Filter{"label": {"com.example"}, "container": {"web"}}, ctr, true},
		{Filter{"label": {"com.example=y"}}, ctr, false},
		{Filter{"scope": {"swarm"}}, ctr, false},
		{Filter{"node": {"x"}}, ctr, false},
	} {
		if got := c.f.Include(c.msg); got != c.want {
			t.Errorf("%v on %s %s = %v", c.f, c.msg.Type, c.msg.Action, got)
		}
	}
	if _, err := NewFilter(map[string][]string{"bogus": {"x"}}); errs.Status(err) != 400 {
		t.Fatalf("bad key = %v", err)
	}
	if f, err := NewFilter(map[string][]string{"type": {"container"}}); err != nil || len(f) != 1 {
		t.Fatalf("good filter = %v %v", f, err)
	}
	if stripTag("localhost:5000/app") != "localhost:5000/app" || stripTag("app:v1") != "app" {
		t.Fatal("stripTag")
	}
}
