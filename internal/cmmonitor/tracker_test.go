package cmmonitor

import (
	"reflect"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

// ev is a container event at t0+sec seconds.
func ev(action, id string, sec int, attrs ...string) Event {
	a := map[string]string{"name": "c-" + id, "image": "alpine"}
	for i := 0; i+1 < len(attrs); i += 2 {
		a[attrs[i]] = attrs[i+1]
	}
	return Event{Type: "container", Action: action, Actor: Actor{ID: id, Attributes: a}, TimeNano: t0.Add(time.Duration(sec) * time.Second).UnixNano()}
}

func defaultTracker(project string) *tracker {
	return newTracker(trackerConfig{project: project, loopCount: 3, loopWindow: 5 * time.Minute, manualWindow: 2 * time.Minute})
}

func TestTracker(t *testing.T) {
	tests := []struct {
		name    string
		project string
		events  []Event
		want    []Kind
	}{
		{"non-zero exit", "", []Event{ev("start", "a", 0), ev("die", "a", 1, "exitCode", "1")}, []Kind{KindDie}},
		{"clean exit", "", []Event{ev("start", "a", 0), ev("die", "a", 1, "exitCode", "0")}, nil},
		{"user stop", "", []Event{ev("start", "a", 0), ev("kill", "a", 5, "signal", "15"), ev("die", "a", 6, "exitCode", "143"), ev("stop", "a", 6)}, nil},
		{"rm -f", "", []Event{ev("kill", "a", 5, "signal", "9"), ev("die", "a", 5, "exitCode", "137"), ev("destroy", "a", 5)}, nil},
		{"stale kill", "", []Event{ev("kill", "a", 0, "signal", "1"), ev("die", "a", 300, "exitCode", "2")}, []Kind{KindDie}},
		{"kill then start then crash", "", []Event{ev("kill", "a", 0), ev("start", "a", 1), ev("die", "a", 2, "exitCode", "1")}, []Kind{KindDie}},
		{"oom", "", []Event{ev("oom", "a", 1), ev("die", "a", 1, "exitCode", "137")}, []Kind{KindOOM}},
		{"oom flag cleared", "", []Event{ev("oom", "a", 1), ev("die", "a", 1, "exitCode", "137"), ev("start", "a", 2), ev("die", "a", 3, "exitCode", "1")}, []Kind{KindOOM, KindDie}},
		{"no exit code", "", []Event{ev("die", "a", 1)}, nil},
		{"unhealthy and back", "", []Event{
			ev("health_status: healthy", "a", 0), ev("health_status: unhealthy", "a", 1),
			ev("health_status: unhealthy", "a", 2), ev("health_status: healthy", "a", 3),
		}, []Kind{KindUnhealthy, KindHealthy}},
		{"restart loop", "", []Event{
			ev("die", "a", 0, "exitCode", "0"), ev("start", "a", 1), ev("die", "a", 2, "exitCode", "0"),
			ev("start", "a", 3), ev("die", "a", 4, "exitCode", "0"),
		}, []Kind{KindRestartLoop}},
		{"dies outside window", "", []Event{
			ev("die", "a", 0, "exitCode", "0"), ev("die", "a", 400, "exitCode", "0"), ev("die", "a", 800, "exitCode", "0"),
		}, nil},
		{"dies of different containers", "", []Event{
			ev("die", "a", 0, "exitCode", "0"), ev("die", "b", 1, "exitCode", "0"), ev("die", "c", 2, "exitCode", "0"),
		}, nil},
		{"destroy forgets", "", []Event{
			ev("die", "a", 0, "exitCode", "0"), ev("die", "a", 1, "exitCode", "0"), ev("destroy", "a", 2), ev("die", "a", 3, "exitCode", "0"),
		}, nil},
		{"other project", "shop", []Event{ev("die", "a", 1, "exitCode", "1", ProjectLabel, "blog")}, nil},
		{"this project", "shop", []Event{ev("die", "a", 1, "exitCode", "1", ProjectLabel, "shop")}, []Kind{KindDie}},
		{"not a container", "", []Event{{Type: "network", Action: "die"}}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := defaultTracker(tt.project)
			var got []Kind
			for _, e := range tt.events {
				for _, a := range tr.handle(e, t0) {
					got = append(got, a.Kind)
				}
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("alerts %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTrackerAlertContent(t *testing.T) {
	tr := defaultTracker("")
	got := tr.handle(ev("die", "0123456789abcdef", 1, "exitCode", "3", "name", "", ProjectLabel, "shop"), t0)
	if len(got) != 1 {
		t.Fatalf("alerts %v", got)
	}
	a := got[0]
	if a.Container != "0123456789ab" || a.Project != "shop" || a.Severity != SevCritical || a.Text != "Container 0123456789ab exited with code 3." {
		t.Fatalf("alert %+v", a)
	}
	if !a.Time.Equal(t0.Add(time.Second)) {
		t.Fatalf("time %v", a.Time)
	}
}

func TestEventTime(t *testing.T) {
	now := t0
	if got := (Event{Time: 100}).at(now); !got.Equal(time.Unix(100, 0)) {
		t.Fatal(got)
	}
	if got := (Event{}).at(now); !got.Equal(now) {
		t.Fatal(got)
	}
	if got := containerName(Event{Actor: Actor{ID: "short"}}); got != "short" {
		t.Fatal(got)
	}
}
