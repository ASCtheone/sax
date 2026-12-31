// Package storetest drives a store.KV the way a busy API server does:
// many writers, many watchers on informer-like prefixes and readers, and
// measures how long a write takes to reach the watchers.
package storetest

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/asc/sax/kube/internal/store"
)

// Config shapes a load.
type Config struct {
	Writers, Watchers, Readers int
	// Namespaces spread the writers' keys; a third of the watchers watch
	// every pod, a third one namespace's, a third a prefix nothing is
	// written to (an informer for a quiet resource).
	Namespaces int
	// Keys is how many keys each writer creates before it updates them.
	Keys      int
	ValueSize int
	Duration  time.Duration
	// Drain bounds waiting for the watchers to see every write.
	Drain time.Duration

	run string // the run's key prefix: runs on one store write their own keys
}

func (c *Config) defaults() {
	if c.Namespaces == 0 {
		c.Namespaces = 10
	}
	if c.Keys == 0 {
		c.Keys = 20
	}
	if c.ValueSize < 8 {
		c.ValueSize = 1024
	}
	if c.Drain == 0 {
		c.Drain = 30 * time.Second
	}
}

// Percentiles of a latency sample.
type Percentiles struct {
	N             int
	P50, P99, Max time.Duration
}

func percentiles(d []time.Duration) Percentiles {
	if len(d) == 0 {
		return Percentiles{}
	}
	slices.Sort(d)
	at := func(q float64) time.Duration { return d[int(q*float64(len(d)-1))] }
	return Percentiles{N: len(d), P50: at(0.50), P99: at(0.99), Max: d[len(d)-1]}
}

func (p Percentiles) String() string {
	return fmt.Sprintf("n=%d p50=%v p99=%v max=%v", p.N, p.P50.Round(10*time.Microsecond),
		p.P99.Round(10*time.Microsecond), p.Max.Round(10*time.Microsecond))
}

// Result is what a load measured.
type Result struct {
	Writes, WriteErrors int
	// Throughput is writes per second.
	Throughput float64
	// Write is a write's latency; Event a write's, from its start, to a
	// watcher's receiving it; Read a Get's or a List's.
	Write, Event, Read Percentiles
	// Missed is events the watchers had not received when the drain
	// ended.
	Missed int
}

func (r Result) String() string {
	return fmt.Sprintf("writes=%d errors=%d throughput=%.0f/s missed=%d\n  write: %v\n  event: %v\n  read:  %v",
		r.Writes, r.WriteErrors, r.Throughput, r.Missed, r.Write, r.Event, r.Read)
}

const podPrefix = "/registry/pods/"

func nsPrefix(ns int) string { return fmt.Sprintf("%sns-%d/", podPrefix, ns) }

// Run drives kv with c's load and measures it. Values carry their write's
// start time, so a watcher knows each event's latency.
func Run(ctx context.Context, kv store.KV, c Config) (Result, error) {
	c.defaults()
	c.run = fmt.Sprintf("r%x-", rand.Uint32())
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	perNS := make([]atomic.Int64, c.Namespaces)
	watchers, err := startWatchers(ctx, kv, c, perNS)
	if err != nil {
		return Result{}, err
	}
	var res Result
	var mu sync.Mutex
	var writeLat, readLat []time.Duration
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := range c.Writers {
		wg.Go(func() {
			lat, errs := write(kv, c, i, stop, &perNS[i%c.Namespaces])
			mu.Lock()
			writeLat, res.WriteErrors = append(writeLat, lat...), res.WriteErrors+errs
			mu.Unlock()
		})
	}
	for i := range c.Readers {
		wg.Go(func() {
			lat := read(kv, c, i, stop)
			mu.Lock()
			readLat = append(readLat, lat...)
			mu.Unlock()
		})
	}
	began := time.Now()
	time.Sleep(c.Duration)
	close(stop)
	wg.Wait()
	elapsed := time.Since(began)
	res.Writes = len(writeLat)
	res.Throughput = float64(res.Writes) / elapsed.Seconds()
	res.Write, res.Read = percentiles(writeLat), percentiles(readLat)
	var eventLat []time.Duration
	for _, w := range watchers {
		lat, missed := w.drain(perNS, c.Drain)
		eventLat = append(eventLat, lat...)
		res.Missed += missed
	}
	res.Event = percentiles(eventLat)
	return res, nil
}

// value is a write's value: its start time, then padding.
func value(size int) []byte {
	v := make([]byte, size)
	binary.BigEndian.PutUint64(v, uint64(time.Now().UnixNano()))
	return v
}

func startedAt(v []byte) time.Time {
	if len(v) < 8 {
		return time.Time{}
	}
	return time.Unix(0, int64(binary.BigEndian.Uint64(v)))
}

// write creates c.Keys keys, then updates them in turn, until stop.
func write(kv store.KV, c Config, id int, stop <-chan struct{}, count *atomic.Int64) ([]time.Duration, int) {
	var lat []time.Duration
	errs := 0
	revs := make([]int64, 0, c.Keys)
	for n := 0; ; n++ {
		select {
		case <-stop:
			return lat, errs
		default:
		}
		key := fmt.Sprintf("%s%sw%d-%d", nsPrefix(id%c.Namespaces), c.run, id, n%c.Keys)
		t := time.Now()
		var got store.KeyValue
		var err error
		if n < c.Keys {
			got, err = kv.Create(key, value(c.ValueSize))
		} else {
			got, err = kv.Update(key, value(c.ValueSize), revs[n%c.Keys])
		}
		if err != nil {
			errs++
			continue
		}
		lat = append(lat, time.Since(t))
		count.Add(1)
		if n < c.Keys {
			revs = append(revs, got.ModRevision)
		} else {
			revs[n%c.Keys] = got.ModRevision
		}
	}
}

// read alternates a Get of a key that may exist and a namespace's list.
func read(kv store.KV, c Config, id int, stop <-chan struct{}) []time.Duration {
	var lat []time.Duration
	rnd := rand.New(rand.NewPCG(uint64(id), 1))
	for n := 0; ; n++ {
		select {
		case <-stop:
			return lat
		default:
		}
		ns := rnd.IntN(c.Namespaces)
		t := time.Now()
		var err error
		if n%2 == 0 {
			_, err = kv.Get(fmt.Sprintf("%s%sw%d-0", nsPrefix(ns), c.run, ns))
		} else {
			_, err = kv.List(nsPrefix(ns), store.ListOptions{Limit: 50})
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			continue
		}
		lat = append(lat, time.Since(t))
	}
}

// watcher counts and times one watch's events.
type watcher struct {
	ns   int // -1: every namespace; -2: a quiet prefix
	mu   sync.Mutex
	lat  []time.Duration
	seen int64
	done chan struct{}
}

func startWatchers(ctx context.Context, kv store.KV, c Config, perNS []atomic.Int64) ([]*watcher, error) {
	ws := make([]*watcher, c.Watchers)
	for i := range ws {
		w := &watcher{ns: i % c.Namespaces, done: make(chan struct{})}
		prefix := ""
		switch i % 3 {
		case 0:
			w.ns, prefix = -1, podPrefix
		case 1:
			prefix = nsPrefix(w.ns)
		case 2:
			w.ns, prefix = -2, fmt.Sprintf("/registry/configmaps/ns-%d/", i)
		}
		ch, err := kv.Watch(ctx, prefix, 0)
		if err != nil {
			return nil, err
		}
		go w.follow(ch)
		ws[i] = w
	}
	return ws, nil
}

func (w *watcher) follow(ch <-chan store.Event) {
	defer close(w.done)
	for ev := range ch {
		if ev.Err != nil {
			return
		}
		d := time.Since(startedAt(ev.KV.Value))
		w.mu.Lock()
		w.lat = append(w.lat, d)
		w.seen++
		w.mu.Unlock()
	}
}

func (w *watcher) expected(perNS []atomic.Int64) int64 {
	switch w.ns {
	case -2:
		return 0
	case -1:
		var n int64
		for i := range perNS {
			n += perNS[i].Load()
		}
		return n
	}
	return perNS[w.ns].Load()
}

// drain waits up to timeout for w to see every write it should, and
// returns its latencies and how many it missed.
func (w *watcher) drain(perNS []atomic.Int64, timeout time.Duration) ([]time.Duration, int) {
	want := w.expected(perNS)
	deadline := time.Now().Add(timeout)
	for {
		w.mu.Lock()
		seen := w.seen
		w.mu.Unlock()
		if seen >= want || time.Now().After(deadline) {
			break
		}
		select {
		case <-w.done:
			deadline = time.Now()
		case <-time.After(5 * time.Millisecond):
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	missed := int(want - w.seen)
	return slices.Clone(w.lat), max(missed, 0)
}
