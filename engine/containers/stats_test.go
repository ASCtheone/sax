package containers

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

// fakeProc serves the machine's /proc files to the stats sampler.
func fakeProc(t *testing.T) {
	t.Helper()
	files := map[string]string{
		"stat":    procStat,
		"meminfo": "MemTotal:        1000 kB\n",
	}
	oldRead, oldTick := readProc, statsInterval
	readProc = func(name string) ([]byte, error) {
		if s, ok := files[name]; ok {
			return []byte(s), nil
		}
		if name == "4242/net/dev" { // the fake task's pid
			return []byte(netDev), nil
		}
		return nil, errors.New("no such file " + name)
	}
	statsInterval = 5 * time.Millisecond
	t.Cleanup(func() { readProc, statsInterval = oldRead, oldTick })
}

// collectStats streams stats until n frames arrived or the stream ended.
func collectStats(t *testing.T, m *Manager, ref string, o api.StatsOptions, n int) ([]container.StatsResponse, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var got []container.StatsResponse
	stop := errors.New("enough")
	err := m.ContainerStats(ctx, ref, o, func(s container.StatsResponse) error {
		got = append(got, s)
		if len(got) == n {
			return stop
		}
		return nil
	})
	if errors.Is(err, stop) {
		err = nil
	}
	return got, err
}

func TestStatsRunning(t *testing.T) {
	fakeProc(t)
	m, _ := newTestManager(t, newFakeRuntime())
	id := create(t, m, "web", container.Config{}, container.HostConfig{})
	_ = m.StartContainer(context.Background(), "web")

	got, err := collectStats(t, m, "web", api.StatsOptions{OneShot: true}, 0)
	if err != nil || len(got) != 1 {
		t.Fatalf("one-shot = %d frames, %v", len(got), err)
	}
	s := got[0]
	if s.ID != id || s.Name != "/web" || s.Read.IsZero() || !s.PreRead.IsZero() || s.PreCPUStats.CPUUsage.TotalUsage != 0 {
		t.Fatalf("one-shot header = %+v", s)
	}
	if s.CPUStats.CPUUsage.TotalUsage == 0 || s.CPUStats.SystemUsage != 568*10_000_000 || s.CPUStats.OnlineCPUs != 2 {
		t.Fatalf("cpu = %+v", s.CPUStats)
	}
	if s.MemoryStats.Usage == 0 || s.MemoryStats.Limit != 1000*1024 { // unlimited: the machine's memory
		t.Fatalf("memory = %+v", s.MemoryStats)
	}
	if s.Networks["eth0"].RxBytes != 1500 || s.PidsStats.Current != 2 {
		t.Fatalf("networks/pids = %+v %+v", s.Networks, s.PidsStats)
	}

	got, err = collectStats(t, m, "web", api.StatsOptions{}, 0) // stream=false primes precpu
	if err != nil || len(got) != 1 || got[0].PreRead.IsZero() || got[0].PreCPUStats.CPUUsage.TotalUsage == 0 {
		t.Fatalf("no-stream = %+v %v", got, err)
	}

	got, err = collectStats(t, m, "web", api.StatsOptions{Stream: true}, 3)
	if err != nil || len(got) != 3 {
		t.Fatalf("stream = %d frames, %v", len(got), err)
	}
	if got[0].PreCPUStats.CPUUsage.TotalUsage != 0 || got[2].PreCPUStats.CPUUsage.TotalUsage != got[1].CPUStats.CPUUsage.TotalUsage || !got[2].PreRead.Equal(got[1].Read) {
		t.Fatalf("stream precpu = %+v", got)
	}
}

func TestStatsMemoryLimit(t *testing.T) {
	fakeProc(t)
	m, _ := newTestManager(t, newFakeRuntime())
	id := create(t, m, "small", container.Config{}, container.HostConfig{})
	_ = m.StartContainer(context.Background(), "small")
	task, _ := m.runningTask(id)
	task.(*fakeTask).memLimit = 512 * 1024
	got, _ := collectStats(t, m, "small", api.StatsOptions{OneShot: true}, 0)
	if len(got) != 1 || got[0].MemoryStats.Limit != 512*1024 {
		t.Fatalf("limit = %+v", got)
	}
}

func TestStatsNotRunning(t *testing.T) {
	fakeProc(t)
	m, _ := newTestManager(t, newFakeRuntime())
	id := create(t, m, "web", container.Config{}, container.HostConfig{})
	if _, err := collectStats(t, m, "nope", api.StatsOptions{}, 0); !errs.IsNotFound(err) {
		t.Fatalf("missing = %v", err)
	}
	if _, err := collectStats(t, m, "web", api.StatsOptions{Stream: true, OneShot: true}, 0); errs.Status(err) != 400 {
		t.Fatalf("stream and one-shot = %v", err)
	}
	for _, o := range []api.StatsOptions{{}, {OneShot: true}} {
		got, err := collectStats(t, m, "web", o, 0)
		if err != nil || len(got) != 1 || got[0].ID != id || got[0].Name != "/web" || !got[0].Read.IsZero() || got[0].CPUStats.CPUUsage.TotalUsage != 0 {
			t.Fatalf("%+v created = %+v %v", o, got, err)
		}
	}
	// streaming a stopped container sends empty frames until it starts
	n := 0
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := m.ContainerStats(ctx, "web", api.StatsOptions{Stream: true}, func(s container.StatsResponse) error {
		n++
		if n == 2 {
			_ = m.StartContainer(ctx, "web")
		}
		if s.CPUStats.CPUUsage.TotalUsage != 0 {
			return errors.New("live")
		}
		return nil
	})
	if err == nil || err.Error() != "live" || n < 3 {
		t.Fatalf("stream across start = %v after %d frames", err, n)
	}
}

func TestStatsEndsOnRemove(t *testing.T) {
	fakeProc(t)
	m, _ := newTestManager(t, newFakeRuntime())
	create(t, m, "web", container.Config{}, container.HostConfig{})
	n := 0
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := m.ContainerStats(ctx, "web", api.StatsOptions{Stream: true}, func(container.StatsResponse) error {
		n++
		if n == 1 {
			return m.RemoveContainer(ctx, "web", api.RemoveOptions{})
		}
		return nil
	})
	if err != nil || n != 1 {
		t.Fatalf("stream after rm = %v after %d frames", err, n)
	}
	// the request ending stops the stream too
	create(t, m, "db", container.Config{}, container.HostConfig{})
	cctx, ccancel := context.WithCancel(context.Background())
	err = m.ContainerStats(cctx, "db", api.StatsOptions{Stream: true}, func(container.StatsResponse) error {
		ccancel()
		return nil
	})
	if err != nil {
		t.Fatalf("cancelled stream = %v", err)
	}
}

func TestStatsHostNetwork(t *testing.T) {
	fakeProc(t)
	m, _ := newTestManager(t, newFakeRuntime())
	create(t, m, "h", container.Config{}, container.HostConfig{NetworkMode: "host"})
	_ = m.StartContainer(context.Background(), "h")
	got, err := collectStats(t, m, "h", api.StatsOptions{OneShot: true}, 0)
	if err != nil || len(got) != 1 || got[0].Networks != nil || got[0].CPUStats.CPUUsage.TotalUsage == 0 {
		t.Fatalf("host network = %+v %v", got, err)
	}
}

func TestStatsSampleErrors(t *testing.T) {
	fakeProc(t)
	m, _ := newTestManager(t, newFakeRuntime())
	id := create(t, m, "web", container.Config{}, container.HostConfig{})
	_ = m.StartContainer(context.Background(), "web")
	task, _ := m.runningTask(id)
	ft := task.(*fakeTask)
	setErr := func(err error) {
		ft.mu.Lock()
		defer ft.mu.Unlock()
		ft.metricsErr = err
	}
	setErr(errors.New("cgroup busy"))
	if _, err := collectStats(t, m, "web", api.StatsOptions{OneShot: true}, 0); err == nil {
		t.Fatal("one-shot failure hidden")
	}
	// --no-stream (neither stream nor one-shot) gives up, never hangs
	done := make(chan error, 1)
	go func() {
		done <- m.ContainerStats(context.Background(), "web", api.StatsOptions{}, func(container.StatsResponse) error { return nil })
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("--no-stream failure hidden")
		}
	case <-time.After(time.Duration(statsAttempts+2) * statsInterval):
		t.Fatal("--no-stream kept retrying a failing sample")
	}
	// a failed sample mid-stream sends nothing and keeps the CPU delta
	setErr(nil)
	n := 0
	var got []container.StatsResponse
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = m.ContainerStats(ctx, "web", api.StatsOptions{Stream: true}, func(s container.StatsResponse) error {
		got = append(got, s)
		n++
		switch n {
		case 1:
			setErr(errors.New("cgroup busy"))
			go func() { time.Sleep(3 * statsInterval); setErr(nil) }()
		case 2:
			return errors.New("done")
		}
		return nil
	})
	if len(got) != 2 || got[1].CPUStats.CPUUsage.TotalUsage == 0 || got[1].PreCPUStats.CPUUsage.TotalUsage != got[0].CPUStats.CPUUsage.TotalUsage {
		t.Fatalf("frames across a failure = %+v", got)
	}
	// network figures that cannot be read fail the sample too
	oldRead := readProc
	readProc = func(name string) ([]byte, error) {
		if name == "4242/net/dev" {
			return nil, errors.New("gone")
		}
		return oldRead(name)
	}
	defer func() { readProc = oldRead }()
	if _, err := collectStats(t, m, "web", api.StatsOptions{OneShot: true}, 0); err == nil {
		t.Fatal("net/dev failure hidden")
	}
}

func TestStatsRenamePaused(t *testing.T) {
	fakeProc(t)
	m, _ := newTestManager(t, newFakeRuntime())
	create(t, m, "web", container.Config{}, container.HostConfig{})
	ctx := context.Background()
	_ = m.StartContainer(ctx, "web")
	_ = m.PauseContainer(ctx, "web")
	var names []string
	_, err := collectStats(t, m, "web", api.StatsOptions{OneShot: true}, 0)
	if err != nil {
		t.Fatalf("paused = %v", err)
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = m.ContainerStats(cctx, "web", api.StatsOptions{Stream: true}, func(s container.StatsResponse) error {
		if s.CPUStats.CPUUsage.TotalUsage == 0 {
			return errors.New("paused container has no figures")
		}
		names = append(names, s.Name)
		if len(names) == 1 {
			return m.RenameContainer(ctx, "web", "front")
		}
		return errors.New("done")
	})
	if len(names) != 2 || names[0] != "/web" || names[1] != "/front" {
		t.Fatalf("names = %q", names)
	}
}
