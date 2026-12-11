package cmm

import (
	"context"
	"fmt"
	"io"
	"maps"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// followPoll is how often a view tab looks at its service's containers;
// tests shorten it.
var followPoll = time.Second

// FollowService is what a view tab shows: the service's URLs, then the
// logs of each of its containers. Every container has its own stream, so
// replicas restart independently: a restarted container is picked up from
// its new start (the engine's clock, not this host's), a new container from
// its first line. It runs until ctx is done, waiting out a stopped machine.
// onPorts, if set, gets the service's published TCP ports (container port
// to host port) whenever they change, and an empty map once none runs.
func (r *Runner) FollowService(ctx context.Context, w io.Writer, service string, onPorts func(map[uint16]uint16)) error {
	if _, err := r.Project.GetService(service); err != nil {
		return err
	}
	f := &follower{r: r, service: service, out: &lockedWriter{w: w}, streams: map[string]string{}, reported: map[string]bool{}, onPorts: onPorts}
	first := true
	for {
		f.poll(ctx, first)
		first = false
		select {
		case <-ctx.Done():
			f.wg.Wait()
			f.reportPorts(nil) // withdraw what was reported
			return nil
		case <-time.After(followPoll):
		}
	}
}

type follower struct {
	r        *Runner
	service  string
	out      *lockedWriter
	wg       sync.WaitGroup
	mu       sync.Mutex
	streams  map[string]string // container ID -> the start being streamed ("" once it ended)
	seen     map[string]string // container ID -> the last start streamed
	reported map[string]bool   // messages already shown once
	urls     string
	waiting  bool
	onPorts  func(map[uint16]uint16)
	ports    map[uint16]uint16 // last reported
}

// poll looks at the containers once and starts a stream for each one
// running a start not streamed yet.
func (f *follower) poll(ctx context.Context, first bool) {
	cs, err := f.r.serviceContainers(ctx, f.service)
	if err != nil {
		if ctx.Err() == nil {
			f.once("machine", fmt.Sprintf("%s: %v (retrying)\n", f.service, err))
		}
		f.reportPorts(nil) // unknown: nothing to route to
		return
	}
	delete(f.reported, "machine")
	if urls := serviceURLs(f.service, cs); urls != f.urls {
		f.out.writeLine([]byte(urls))
		f.urls = urls
	}
	f.reportPorts(cs)
	if !anyRunning(cs) {
		if !f.waiting {
			f.out.writeLine([]byte(fmt.Sprintf("%s: not running; waiting for it (sax cmm up -d %s)\n", f.service, f.service)))
			f.waiting = true
		}
		return
	}
	f.waiting = false
	if f.seen == nil {
		f.seen = map[string]string{}
	}
	for _, c := range cs {
		if c.State != container.StateRunning {
			continue
		}
		f.mu.Lock()
		busy := f.streams[c.ID] != ""
		f.mu.Unlock()
		if busy {
			continue
		}
		f.start(ctx, c, first)
	}
}

// start streams one container's current run, unless it is the run already
// streamed (its stream ended on an error, not a restart).
func (f *follower) start(ctx context.Context, c container.Summary, first bool) {
	insp, err := f.r.Engine.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
	if err != nil || insp.Container.State == nil {
		return
	}
	started := insp.Container.State.StartedAt
	prev, known := f.seen[c.ID]
	if known && prev == started {
		return // same run: its stream ended on its own
	}
	o := LogsOptions{Follow: true, Tail: "all"}
	switch {
	case first:
		o.Tail = "100"
	case known: // restarted: this run's lines only
		if t, err := time.Parse(time.RFC3339Nano, started); err == nil {
			o.Since = fmt.Sprintf("%d.%09d", t.Unix(), t.Nanosecond())
		}
	}
	f.seen[c.ID] = started
	f.mu.Lock()
	f.streams[c.ID] = started
	f.mu.Unlock()
	name := displayName(c)
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		err := f.r.streamLogs(ctx, c.ID, name+" | ", f.out, o)
		if err != nil && ctx.Err() == nil {
			f.once(c.ID+started, fmt.Sprintf("%s: logs: %v\n", name, err))
		}
		f.mu.Lock()
		f.streams[c.ID] = ""
		f.mu.Unlock()
	}()
}

// once writes msg the first time key is reported.
func (f *follower) once(key, msg string) {
	f.mu.Lock()
	done := f.reported[key]
	f.reported[key] = true
	f.mu.Unlock()
	if !done {
		f.out.writeLine([]byte(msg))
	}
}

func anyRunning(cs []container.Summary) bool {
	for _, c := range cs {
		if c.State == container.StateRunning {
			return true
		}
	}
	return false
}

// serviceURLs lists a service's published TCP ports as localhost URLs,
// one per line, which the sax status bar picks up as the tab's ports.
func serviceURLs(service string, cs []container.Summary) string {
	seen := map[uint16]bool{}
	var ports []int
	for _, c := range cs {
		if c.State != container.StateRunning {
			continue
		}
		for _, p := range c.Ports {
			if p.PublicPort != 0 && p.Type == "tcp" && !seen[p.PublicPort] {
				seen[p.PublicPort] = true
				ports = append(ports, int(p.PublicPort))
			}
		}
	}
	sort.Ints(ports)
	var b strings.Builder
	for _, port := range ports {
		fmt.Fprintf(&b, "%s ➜ http://localhost:%d\n", service, port)
	}
	return b.String()
}

// reportPorts passes the running containers' published TCP ports to
// onPorts when they differ from the last report (the first replica wins a
// container port).
func (f *follower) reportPorts(cs []container.Summary) {
	if f.onPorts == nil {
		return
	}
	ports := map[uint16]uint16{}
	for _, c := range cs {
		if c.State != container.StateRunning {
			continue
		}
		for _, p := range c.Ports {
			onLoopback := !p.IP.IsValid() || p.IP.IsUnspecified() || p.IP.IsLoopback()
			if _, ok := ports[p.PrivatePort]; !ok && onLoopback && p.PublicPort != 0 && strings.EqualFold(p.Type, "tcp") {
				ports[p.PrivatePort] = p.PublicPort
			}
		}
	}
	if maps.Equal(ports, f.ports) && (f.ports != nil || len(ports) == 0) {
		return // unchanged, or nothing reported yet and nothing to report
	}
	f.ports = ports
	f.onPorts(maps.Clone(ports))
}
