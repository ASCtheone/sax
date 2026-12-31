package cmmonitor

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// Sink takes the alerts the monitor sends; *Notifier is one.
type Sink interface {
	Notify(Alert)
	Counts() (sent, failed, dropped int64)
}

// Deps are the monitor's outside world; tests replace them.
type Deps struct {
	Engine Engine
	Sink   Sink
	Stat   func(path string) (DiskUsage, error) // nil: StatDisk
	Now    func() time.Time                     // nil: time.Now
	Logf   func(string, ...any)
	Host   string // named in alerts
	// Cluster, if set, is a sax k cluster whose nodes, pods and jobs
	// alert too.
	Cluster Cluster
}

// Monitor watches the engine; Run runs it.
type Monitor struct {
	cfg        Config
	deps       Deps
	store      statusStore
	alerts     chan Alert
	refresh    chan struct{}
	suppressed atomic.Int64
	// FlushEvery is how often held-back alerts are summarised; tests
	// shorten it.
	FlushEvery time.Duration
	// MaxBackoff caps the wait between event stream reconnects.
	MaxBackoff time.Duration
	// PendingCheckEvery is how often Pending cluster pods are checked.
	PendingCheckEvery time.Duration
}

// New makes a monitor.
func New(cfg Config, deps Deps) *Monitor {
	if deps.Stat == nil {
		deps.Stat = StatDisk
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Logf == nil {
		deps.Logf = func(string, ...any) {}
	}
	return &Monitor{
		cfg: cfg, deps: deps, alerts: make(chan Alert, 256), refresh: make(chan struct{}, 1),
		FlushEvery: 10 * time.Second, MaxBackoff: 30 * time.Second, PendingCheckEvery: pendingCheckEvery,
	}
}

// Handler serves /health and /metrics.
func (m *Monitor) Handler() http.Handler { return newHandler(&m.store, m.counters) }

func (m *Monitor) counters() Counters {
	sent, failed, dropped := m.deps.Sink.Counts()
	return Counters{Sent: sent, Failed: failed, Dropped: dropped, Suppressed: m.suppressed.Load()}
}

// Run watches until ctx ends. It fails at once if it can't listen.
func (m *Monitor) Run(ctx context.Context) error {
	var srv *http.Server
	if m.cfg.Listen != "" {
		ln, err := net.Listen("tcp", m.cfg.Listen)
		if err != nil {
			return fmt.Errorf("listen %s: %w", m.cfg.Listen, err)
		}
		srv = &http.Server{Handler: m.Handler(), ReadHeaderTimeout: 5 * time.Second}
		go func() {
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				m.deps.Logf("health endpoint: %v", err)
			}
		}()
		m.deps.Logf("serving /health and /metrics on http://%s", ln.Addr())
	}
	var wg sync.WaitGroup
	for _, loop := range []func(context.Context){m.dispatch, m.watchEvents, m.watchPing, m.watchDisk, m.watchContainers, m.watchCluster} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			loop(ctx)
		}()
	}
	<-ctx.Done()
	if srv != nil {
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(sctx)
		cancel()
	}
	wg.Wait()
	return nil
}

// raise hands a to the dispatcher.
func (m *Monitor) raise(ctx context.Context, a Alert) {
	select {
	case m.alerts <- a.withHost(m.deps.Host):
	case <-ctx.Done():
	}
}

// dispatch rate-limits the alerts and passes them on.
func (m *Monitor) dispatch(ctx context.Context) {
	lim := newLimiter(m.cfg.Cooldown)
	tick := time.NewTicker(m.FlushEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case a := <-m.alerts:
			if out, ok := lim.admit(a, m.deps.Now()); ok {
				m.deps.Sink.Notify(out)
			} else {
				m.suppressed.Add(1)
			}
		case <-tick.C:
			for _, a := range lim.flush(m.deps.Now()) {
				m.deps.Sink.Notify(a)
			}
		}
	}
}

// watchEvents follows the event stream, reconnecting with backoff and
// resuming after the last event seen.
func (m *Monitor) watchEvents(ctx context.Context) {
	tr := newTracker(trackerConfig{
		project: m.cfg.Project, loopCount: m.cfg.LoopCount, loopWindow: m.cfg.LoopWindow, manualWindow: m.cfg.ManualWindow,
	})
	var last int64 // timeNano of the last event handled
	wait := 500 * time.Millisecond
	for ctx.Err() == nil {
		since := time.Time{}
		if last > 0 {
			since = time.Unix(0, last)
		}
		started := time.Now()
		err := m.deps.Engine.Events(ctx, since, func(e Event) {
			if e.TimeNano > 0 && e.TimeNano <= last {
				return // seen before the reconnect
			}
			last = max(last, e.TimeNano)
			for _, a := range tr.handle(e, m.deps.Now()) {
				m.raise(ctx, a)
			}
			m.requestRefresh()
		})
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > 10*time.Second {
			wait = 500 * time.Millisecond
		}
		m.deps.Logf("event stream: %v; reconnecting in %s", err, wait)
		if sleepCtx(ctx, wait) != nil {
			return
		}
		wait = min(wait*2, m.MaxBackoff)
	}
}

// requestRefresh asks for a new container list without waiting.
func (m *Monitor) requestRefresh() {
	select {
	case m.refresh <- struct{}{}:
	default:
	}
}

// watchPing pings the engine.
func (m *Monitor) watchPing(ctx context.Context) {
	var st pingState
	every(ctx, m.cfg.PingInterval, nil, func() {
		pctx, cancel := context.WithTimeout(ctx, max(m.cfg.PingInterval, time.Second))
		err := m.deps.Engine.Ping(pctx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		wasUp := st.downSince.IsZero()
		next, a := st.observe(err, m.deps.Now(), m.cfg.DownAfter)
		st = next
		m.store.update(func(s Status) Status {
			s.EngineUp, s.EngineErr = err == nil, errText(err)
			return s
		})
		if err != nil && wasUp {
			m.deps.Logf("engine ping failed: %v", err)
		}
		if err == nil && !wasUp {
			m.requestRefresh()
		}
		if a != nil {
			m.raise(ctx, *a)
		}
	})
}

// watchDisk checks the free space under the engine root.
func (m *Monitor) watchDisk(ctx context.Context) {
	var st diskState
	every(ctx, m.cfg.DiskInterval, nil, func() {
		d, err := m.deps.Stat(m.cfg.Root)
		if err != nil {
			m.store.update(func(s Status) Status {
				s.DiskErr = err.Error()
				return s
			})
			return
		}
		next, a := st.observe(d, m.cfg.Disk, m.deps.Now())
		st = next
		m.store.update(func(s Status) Status {
			s.Disk, s.DiskLow, s.DiskErr = &d, next.low, ""
			return s
		})
		if a != nil {
			m.raise(ctx, *a)
		}
	})
}

// watchContainers keeps the container list for /health fresh.
func (m *Monitor) watchContainers(ctx context.Context) {
	every(ctx, m.cfg.RefreshInterval, m.refresh, func() {
		lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		cs, err := m.deps.Engine.Containers(lctx)
		cancel()
		if err != nil {
			return
		}
		m.store.update(func(s Status) Status {
			s.Containers = cs
			return s
		})
	})
}

// every runs f now, then every d and whenever kick fires, until ctx ends.
func every(ctx context.Context, d time.Duration, kick <-chan struct{}, f func()) {
	tick := time.NewTicker(d)
	defer tick.Stop()
	for {
		f()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-kick:
		}
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
