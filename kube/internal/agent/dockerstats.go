package agent

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// ContainerUsage is a running container's resource usage at Time: its
// CPU time so far (a counter, so the reader takes a rate) and its memory
// working set, as kubelet reports them.
type ContainerUsage struct {
	CPU        time.Duration
	WorkingSet uint64 // bytes
	Time       time.Time
}

// statsEngine is an engine that reports containers' usage. It is apart
// from Engine so that engines without stats (and fakes) need nothing.
type statsEngine interface {
	// Stats is a container's usage now; ok is false for a container that
	// is not running (it has no figures).
	Stats(ctx context.Context, id string) (u ContainerUsage, ok bool, err error)
}

// dockerStats is the part of the Docker API's stats sample the agent
// reads.
type dockerStats struct {
	Read     time.Time `json:"read"`
	CPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"` // nanoseconds
		} `json:"cpu_usage"`
	} `json:"cpu_stats"`
	MemoryStats struct {
		Usage uint64            `json:"usage"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
}

// usage is the sample as ContainerUsage. The working set is the usage
// less the inactive file pages, which the kernel can drop (cadvisor's
// definition, which kubelet reports): inactive_file on cgroup v2,
// total_inactive_file on v1.
func (s *dockerStats) usage() (ContainerUsage, bool) {
	if s.Read.IsZero() || s.Read.Year() < 2000 { // not running: no figures
		return ContainerUsage{}, false
	}
	inactive, ok := s.MemoryStats.Stats["inactive_file"]
	if !ok {
		inactive = s.MemoryStats.Stats["total_inactive_file"]
	}
	ws := s.MemoryStats.Usage
	if inactive < ws {
		ws -= inactive
	} else {
		ws = 0
	}
	return ContainerUsage{CPU: time.Duration(s.CPUStats.CPUUsage.TotalUsage), WorkingSet: ws, Time: s.Read}, true
}

// Stats asks for one sample, without the priming one a CPU percentage
// needs: the reader takes the rate.
func (d *dockerEngine) Stats(ctx context.Context, id string) (ContainerUsage, bool, error) {
	var s dockerStats
	q := url.Values{"stream": {"false"}, "one-shot": {"true"}}
	if err := d.call(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/stats", q, nil, &s); err != nil {
		return ContainerUsage{}, false, err
	}
	u, ok := s.usage()
	return u, ok, nil
}
