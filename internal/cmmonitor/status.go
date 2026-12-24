package cmmonitor

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
)

// Status is what the monitor last saw. It is replaced, never changed.
type Status struct {
	EngineUp   bool
	EngineErr  string
	Containers []Container // the watched ones, as last listed
	Disk       *DiskUsage  // nil until read
	DiskLow    bool
	DiskErr    string
}

// statusStore holds the current Status for the HTTP handlers.
type statusStore struct {
	mu  sync.Mutex
	cur Status
}

func (s *statusStore) get() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur
}

// update replaces the status with f's copy of it.
func (s *statusStore) update(f func(Status) Status) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cur = f(s.cur)
}

// Counters are the alert counts /metrics reports.
type Counters struct {
	Sent, Failed, Dropped, Suppressed int64
}

// healthBody is GET /health's answer.
type healthBody struct {
	Status     string        `json:"status"` // ok or fail
	Engine     string        `json:"engine"` // up or down
	EngineErr  string        `json:"engine_error,omitempty"`
	Containers containerBody `json:"containers"`
	Disk       *diskBody     `json:"disk,omitempty"`
	Problems   []string      `json:"problems,omitempty"`
}

type containerBody struct {
	Total      int      `json:"total"`
	Running    int      `json:"running"`
	Unhealthy  []string `json:"unhealthy"`
	Restarting []string `json:"restarting"`
}

type diskBody struct {
	DiskUsage
	FreePercent float64 `json:"free_percent"`
	Low         bool    `json:"low"`
	Error       string  `json:"error,omitempty"`
}

// health is st as GET /health reports it.
func health(st Status) healthBody {
	b := healthBody{Status: "ok", Engine: "up", Containers: containerBody{Unhealthy: []string{}, Restarting: []string{}}}
	if !st.EngineUp {
		b.Engine, b.EngineErr = "down", st.EngineErr
		b.Problems = append(b.Problems, "engine down")
	}
	for _, c := range st.Containers {
		b.Containers.Total++
		switch c.State {
		case "running":
			b.Containers.Running++
		case "restarting":
			b.Containers.Restarting = append(b.Containers.Restarting, c.name())
		}
		if c.unhealthy() {
			b.Containers.Unhealthy = append(b.Containers.Unhealthy, c.name())
		}
	}
	sort.Strings(b.Containers.Unhealthy)
	sort.Strings(b.Containers.Restarting)
	if n := len(b.Containers.Unhealthy); n > 0 {
		b.Problems = append(b.Problems, "unhealthy: "+strings.Join(b.Containers.Unhealthy, ", "))
	}
	if st.Disk != nil || st.DiskErr != "" {
		d := &diskBody{Low: st.DiskLow, Error: st.DiskErr}
		if st.Disk != nil {
			d.DiskUsage, d.FreePercent = *st.Disk, st.Disk.FreePercent()
		}
		b.Disk = d
	}
	if st.DiskLow {
		b.Problems = append(b.Problems, "disk low")
	}
	if len(b.Problems) > 0 {
		b.Status = "fail"
	}
	return b
}

// Handler serves GET /health and GET /metrics.
func newHandler(store *statusStore, counters func() Counters) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		b := health(store.get())
		w.Header().Set("Content-Type", "application/json")
		if b.Status != "ok" {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(b)
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		writeMetrics(w, store.get(), counters())
	})
	return mux
}

// containerStates are always reported, at 0 when none are in them.
var containerStates = []string{"created", "running", "paused", "restarting", "removing", "exited", "dead"}

// writeMetrics writes st and c in the Prometheus text format.
func writeMetrics(w io.Writer, st Status, c Counters) {
	h := health(st)
	gauge(w, "sax_engine_up", "Whether the sax engine answers /_ping.", boolNum(st.EngineUp))
	fmt.Fprintln(w, "# HELP sax_containers Watched containers by state.")
	fmt.Fprintln(w, "# TYPE sax_containers gauge")
	byState := map[string]int{}
	for _, ct := range st.Containers {
		byState[ct.State]++
	}
	for _, s := range containerStates {
		fmt.Fprintf(w, "sax_containers{state=%q} %d\n", s, byState[s])
	}
	gauge(w, "sax_containers_unhealthy", "Watched containers whose health check fails.", int64(len(h.Containers.Unhealthy)))
	if st.Disk != nil {
		gauge(w, "sax_disk_free_bytes", "Free bytes under the engine root.", int64(st.Disk.Free))
		gauge(w, "sax_disk_total_bytes", "Size of the filesystem of the engine root.", int64(st.Disk.Total))
	}
	gauge(w, "sax_disk_low", "Whether free space under the engine root is below the limit.", boolNum(st.DiskLow))
	counter(w, "sax_monitor_alerts_sent_total", "Alerts delivered to a webhook.", c.Sent)
	counter(w, "sax_monitor_alerts_failed_total", "Alerts a webhook did not take after retries.", c.Failed)
	counter(w, "sax_monitor_alerts_dropped_total", "Alerts dropped because a webhook queue was full.", c.Dropped)
	counter(w, "sax_monitor_alerts_suppressed_total", "Alerts held back by the rate limit.", c.Suppressed)
}

func gauge(w io.Writer, name, help string, v int64) { metric(w, name, help, "gauge", v) }

func counter(w io.Writer, name, help string, v int64) { metric(w, name, help, "counter", v) }

func metric(w io.Writer, name, help, typ string, v int64) {
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n%s %d\n", name, help, name, typ, name, v)
}

func boolNum(b bool) int64 {
	if b {
		return 1
	}
	return 0
}
