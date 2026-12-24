package cmmonitor

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ProjectLabel is the label compose puts on a project's containers.
const ProjectLabel = "com.docker.compose.project"

// Event is a Docker API event, as GET /events streams it.
type Event struct {
	Type     string `json:"Type"`
	Action   string `json:"Action"`
	Actor    Actor  `json:"Actor"`
	Time     int64  `json:"time"`
	TimeNano int64  `json:"timeNano"`
}

// Actor is the object an event is about.
type Actor struct {
	ID         string            `json:"ID"`
	Attributes map[string]string `json:"Attributes"`
}

// at is when the event happened (fallback: now).
func (e Event) at(now time.Time) time.Time {
	switch {
	case e.TimeNano > 0:
		return time.Unix(0, e.TimeNano)
	case e.Time > 0:
		return time.Unix(e.Time, 0)
	}
	return now
}

// trackerConfig is what the tracker needs from the configuration.
type trackerConfig struct {
	project      string        // only this compose project; empty: all
	loopCount    int           // dies within loopWindow that make a loop
	loopWindow   time.Duration //
	manualWindow time.Duration // how long a kill marks the next die as a user stop
}

// containerState is what the tracker remembers of one container.
type containerState struct {
	killedAt  time.Time   // the last kill (a user stop or kill), zero after a die
	oom       bool        // an oom event since the last die
	dies      []time.Time // unexpected dies inside the loop window
	unhealthy bool
}

// tracker turns container events into alerts. The engine publishes kill
// before the die of a user stop, kill or forced remove (as dockerd does),
// and oom before the die of an out-of-memory kill: the die that follows
// is not alerted again. One goroutine owns it.
type tracker struct {
	cfg        trackerConfig
	containers map[string]containerState
}

func newTracker(cfg trackerConfig) *tracker {
	return &tracker{cfg: cfg, containers: map[string]containerState{}}
}

// inScope reports whether e is about a container the monitor watches.
func (t *tracker) inScope(e Event) bool {
	if e.Type != "container" {
		return false
	}
	return t.cfg.project == "" || e.Actor.Attributes[ProjectLabel] == t.cfg.project
}

// handle returns the alerts e raises.
func (t *tracker) handle(e Event, now time.Time) []Alert {
	if !t.inScope(e) {
		return nil
	}
	id, at := e.Actor.ID, e.at(now)
	st := t.containers[id]
	switch {
	case e.Action == "kill":
		t.containers[id] = withKill(st, at)
	case e.Action == "start":
		t.containers[id] = containerState{dies: st.dies, unhealthy: st.unhealthy}
	case e.Action == "oom":
		t.containers[id] = withOOM(st)
		return []Alert{t.alert(KindOOM, e, at, "ran out of memory and was killed")}
	case e.Action == "die":
		return t.die(e, st, at)
	case strings.HasPrefix(e.Action, "health_status"):
		return t.health(e, st, at)
	case e.Action == "destroy":
		delete(t.containers, id)
	}
	return nil
}

// die handles a container's exit.
func (t *tracker) die(e Event, st containerState, at time.Time) []Alert {
	id := e.Actor.ID
	manual := !st.killedAt.IsZero() && at.Sub(st.killedAt) <= t.cfg.manualWindow
	if manual {
		t.containers[id] = containerState{dies: st.dies, unhealthy: st.unhealthy}
		return nil
	}
	dies := recentDies(st.dies, at, t.cfg.loopWindow)
	t.containers[id] = containerState{dies: dies, unhealthy: st.unhealthy}
	var out []Alert
	code, err := strconv.Atoi(e.Actor.Attributes["exitCode"])
	if err == nil && code != 0 && !st.oom {
		out = append(out, t.alert(KindDie, e, at, fmt.Sprintf("exited with code %d", code)))
	}
	if t.cfg.loopCount > 0 && len(dies) >= t.cfg.loopCount {
		msg := fmt.Sprintf("died %d times in %s (restart loop)", len(dies), t.cfg.loopWindow)
		out = append(out, t.alert(KindRestartLoop, e, at, msg))
	}
	return out
}

// health handles a health_status event.
func (t *tracker) health(e Event, st containerState, at time.Time) []Alert {
	status := strings.TrimSpace(strings.TrimPrefix(e.Action, "health_status:"))
	next := st
	next.unhealthy = status == "unhealthy"
	t.containers[e.Actor.ID] = next
	switch {
	case status == "unhealthy" && !st.unhealthy:
		return []Alert{t.alert(KindUnhealthy, e, at, "is unhealthy (its health check fails)")}
	case status == "healthy" && st.unhealthy:
		return []Alert{t.alert(KindHealthy, e, at, "is healthy again")}
	}
	return nil
}

// alert is an alert of kind about e's container.
func (t *tracker) alert(k Kind, e Event, at time.Time, what string) Alert {
	name := containerName(e)
	a := newAlert(k, at, fmt.Sprintf("%s: %s", k, name), fmt.Sprintf("Container %s %s.", name, what))
	a.Container, a.Project = name, e.Actor.Attributes[ProjectLabel]
	return a
}

// containerName is the event's container name, else its short ID.
func containerName(e Event) string {
	if n := e.Actor.Attributes["name"]; n != "" {
		return n
	}
	if len(e.Actor.ID) > 12 {
		return e.Actor.ID[:12]
	}
	return e.Actor.ID
}

func withKill(st containerState, at time.Time) containerState {
	st.killedAt = at
	return st
}

func withOOM(st containerState) containerState {
	st.oom = true
	return st
}

// recentDies is dies within window before at, plus at.
func recentDies(dies []time.Time, at time.Time, window time.Duration) []time.Time {
	out := make([]time.Time, 0, len(dies)+1)
	for _, d := range dies {
		if at.Sub(d) < window {
			out = append(out, d)
		}
	}
	return append(out, at)
}
