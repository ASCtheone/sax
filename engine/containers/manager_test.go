package containers

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
	"github.com/asc/sax/engine/events"
	"github.com/asc/sax/engine/ports"
	"github.com/asc/sax/engine/volumes"
)

// --- fake runtime ---

type fakeTask struct {
	pid         int
	ignoreTerm  bool
	mu          sync.Mutex
	signals     []syscall.Signal
	sizes       []string
	stdinClosed bool
	paused      bool
	resumes     int
	pending     int // exit code a signal set while paused
	samples     uint64
	memLimit    uint64 // 0: unlimited
	metricsErr  error
	pauseErr    error // Pause fails with it
	exited      chan Exit
	once        sync.Once
}

func (t *fakeTask) Resize(_ context.Context, w, h uint32) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sizes = append(t.sizes, fmt.Sprintf("%dx%d", w, h))
	return nil
}

func (t *fakeTask) CloseStdin(context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stdinClosed = true
	return nil
}

func (t *fakeTask) Pause(context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.pauseErr != nil {
		return t.pauseErr
	}
	t.paused = true
	return nil
}

func (t *fakeTask) Resume(context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.resumes++
	if !t.paused {
		return errors.New("container not paused")
	}
	t.paused = false
	if t.pending != 0 {
		go t.exit(t.pending)
	}
	return nil
}

func (t *fakeTask) counts() (resumes int, last syscall.Signal) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.signals) > 0 {
		last = t.signals[len(t.signals)-1]
	}
	return t.resumes, last
}

func (t *fakeTask) Pids(context.Context) ([]int, error) { return []int{t.pid, t.pid + 1}, nil }

// Metrics reports more CPU time at every sample.
func (t *fakeTask) Metrics(context.Context) (container.StatsResponse, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.metricsErr != nil {
		return container.StatsResponse{}, t.metricsErr
	}
	t.samples++
	limit := t.memLimit
	if limit == 0 {
		limit = math.MaxUint64
	}
	return container.StatsResponse{
		CPUStats:    container.CPUStats{CPUUsage: container.CPUUsage{TotalUsage: t.samples * 1000}},
		MemoryStats: container.MemoryStats{Usage: 10 << 20, Limit: limit},
		PidsStats:   container.PidsStats{Current: 2},
	}, nil
}

func (t *fakeTask) isPaused() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.paused
}

func (t *fakeTask) Pid() int            { return t.pid }
func (t *fakeTask) Exited() <-chan Exit { return t.exited }

// exitWith ends the task with e (OOM kills).
func (t *fakeTask) exitWith(e Exit) {
	t.once.Do(func() { t.exited <- e; close(t.exited) })
}

func (t *fakeTask) exit(code int) {
	t.once.Do(func() { t.exited <- Exit{Code: code, At: time.Now()}; close(t.exited) })
}
func (t *fakeTask) Signal(_ context.Context, sig syscall.Signal) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.signals = append(t.signals, sig)
	code := 0
	switch {
	case sig == syscall.SIGKILL:
		code = 137
	case sig == syscall.SIGTERM && !t.ignoreTerm:
		code = 143
	}
	if code != 0 && t.paused {
		t.pending = code
	} else if code != 0 {
		go t.exit(code)
	}
	return nil
}

type fakeRuntime struct {
	mu         sync.Mutex
	specs      map[string]CreateSpec
	tasks      map[string]*fakeTask
	deleted    []string
	output     string // written to stdout on start
	startErr   error
	ignoreTerm bool
	reattach   map[string]*fakeTask
	deleteErr  error
	cat        bool // tasks copy stdin to stdout and exit 0 on EOF
	execs      []ExecSpec
	lastExec   *fakeTask
	// probe answers health check execs (args after the shell): exit code,
	// or hang until killed
	probe func(args []string) (code int, hang bool)
	// the container filesystem views (archive_test.go)
	fsRoot   string
	fsMounts [][]FSMount
	fsClosed int
	// resource updates (update_test.go)
	updates   map[string]*specs.LinuxResources
	updateErr error
	// commits and diffs (commit_test.go)
	commits        []CommitSpec
	pausedAtCommit bool
	changes        []container.FilesystemChange
	pidNS          map[string]string // SetPIDNamespace (nsmodes_test.go)
}

func (f *fakeRuntime) Exec(_ context.Context, id, execID string, spec ExecSpec, io StdIO) (Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if spec.Args[0] == "nope" {
		return nil, errors.New(`exec: "nope": executable file not found in $PATH`)
	}
	t := &fakeTask{pid: 99, exited: make(chan Exit, 1)}
	if f.probe != nil {
		code, hang := f.probe(spec.Args)
		_, _ = io.Stdout.Write([]byte("probe " + strings.Join(spec.Args, " ")))
		if !hang {
			go t.exit(code)
		}
		return t, nil
	}
	f.execs = append(f.execs, spec)
	f.lastExec = t
	go func() {
		if io.Stdin != nil {
			b, _ := readAll(io.Stdin)
			_, _ = io.Stdout.Write(b)
		}
		_, _ = io.Stdout.Write([]byte("exec:" + strings.Join(spec.Args, " ") + "\n"))
		t.exit(len(spec.Args))
	}()
	return t, nil
}

func readAll(r interface{ Read([]byte) (int, error) }) ([]byte, error) {
	var out []byte
	buf := make([]byte, 512)
	for {
		n, err := r.Read(buf)
		out = append(out, buf[:n]...)
		if err != nil {
			return out, nil
		}
	}
}

func newFakeRuntime() *fakeRuntime {
	return &fakeRuntime{specs: map[string]CreateSpec{}, tasks: map[string]*fakeTask{}, reattach: map[string]*fakeTask{}}
}

func (f *fakeRuntime) ResolveImage(_ context.Context, ref, platform string) (ImageInfo, error) {
	if ref == "missing" {
		return ImageInfo{}, errs.NotFound("No such image: missing")
	}
	cfg := ocispec.ImageConfig{Cmd: []string{"/bin/sh"}, Env: []string{"PATH=/bin", "IMG=1"}, WorkingDir: "/srv",
		Labels: map[string]string{"from": "image"}}
	if ref == "web" {
		cfg.ExposedPorts = map[string]struct{}{"80/tcp": {}, "443/tcp": {}, "53/udp": {}}
	}
	if ref == "db" {
		cfg.Volumes = map[string]struct{}{"/var/lib/db": {}}
	}
	info := ImageInfo{ID: "sha256:img", Name: "docker.io/library/" + ref, Platform: "linux/arm64", Config: cfg}
	if ref == "web" || ref == "db" {
		info.ID = "sha256:img-" + ref // distinct images for the ancestor filter
	}
	if ref == "checked" {
		info.Healthcheck = &container.HealthConfig{Test: []string{"CMD-SHELL", "check"}, Interval: time.Hour, Retries: 5}
		info.Shell = []string{"/bin/bash", "-c"}
	}
	return info, nil
}

func (f *fakeRuntime) Create(_ context.Context, s CreateSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.specs[s.ID] = s
	return nil
}

func (f *fakeRuntime) Start(_ context.Context, id string, io StdIO) (Task, error) {
	if f.startErr != nil {
		return nil, f.startErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	t := &fakeTask{pid: 4242, ignoreTerm: f.ignoreTerm, exited: make(chan Exit, 1)}
	f.tasks[id] = t
	if f.output != "" {
		_, _ = io.Stdout.Write([]byte(f.output))
	}
	if !f.cat && io.Stdin != nil { // containerd's cio always drains stdin into the FIFO
		go func() { _, _ = readAll(io.Stdin) }()
	}
	if f.cat && io.Stdin != nil {
		go func() {
			buf := make([]byte, 512)
			for {
				n, err := io.Stdin.Read(buf)
				_, _ = io.Stdout.Write(buf[:n])
				if err != nil {
					t.exit(0)
					return
				}
			}
		}()
	}
	return t, nil
}

func (f *fakeRuntime) Reattach(_ context.Context, id string, _ StdIO) (Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t, ok := f.reattach[id]; ok {
		f.tasks[id] = t
		return t, nil
	}
	return nil, errs.NotFound("no task")
}

func (f *fakeRuntime) Delete(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deleted = append(f.deleted, id)
	return nil
}

func (f *fakeRuntime) Usage(_ context.Context, id string) (int64, error) {
	if id == "" {
		return 0, errs.NotFound("no snapshot")
	}
	return 1000, nil
}

func (f *fakeRuntime) task(id string) *fakeTask {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tasks[id]
}

// --- helpers ---

func newTestManager(t *testing.T, rt *fakeRuntime) (*Manager, *Store) {
	t.Helper()
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(context.Background(), Deps{Store: s, Runtime: rt, Networks: testNets(t), Ports: ports.NewWithListen(ports.Loopback), Volumes: testVols(t), Events: events.New()})
	m.pinPID = func(int) (func() bool, func(), error) { return func() bool { return true }, func() {}, nil } // fake pids
	t.Cleanup(func() { settle(m) })
	return m, s
}

// settle waits briefly for exiting tasks to finish their bookkeeping
// (network teardown, state), so nothing writes after the test's files go.
func settle(m *Manager) {
	for i := 0; i < 50; i++ {
		m.mu.Lock()
		n := len(m.tasks)
		m.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func create(t *testing.T, m *Manager, name string, cfg container.Config, hc container.HostConfig) string {
	t.Helper()
	if cfg.Image == "" {
		cfg.Image = "alpine"
	}
	resp, err := m.CreateContainer(context.Background(), api.CreateOptions{Name: name, Req: container.CreateRequest{Config: &cfg, HostConfig: &hc}})
	if err != nil {
		t.Fatal(err)
	}
	return resp.ID
}

func waitFor(t *testing.T, m *Manager, id string, cond container.WaitCondition) int64 {
	t.Helper()
	ch, err := m.WaitContainer(context.Background(), id, cond)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-ch:
		return r.StatusCode
	case <-time.After(5 * time.Second):
		t.Fatalf("wait %s timed out", cond)
	}
	return -1
}

// --- tests ---

func TestCreateFillsDefaults(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	id := create(t, m, "", container.Config{Env: []string{"IMG=2", "X=1"}, Labels: map[string]string{"app": "web"}, Tty: true}, container.HostConfig{})
	spec := rt.specs[id]
	if spec.Path != "/bin/sh" || len(spec.Args) != 0 || spec.WorkingDir != "/srv" || spec.HostNetwork || spec.NetNS == "" || !spec.TTY {
		t.Fatalf("spec = %+v", spec)
	}
	if strings.Join(spec.Env, " ") != "PATH=/bin IMG=2 X=1" || spec.Labels["from"] != "image" || spec.Labels["app"] != "web" {
		t.Fatalf("env/labels = %v %v", spec.Env, spec.Labels)
	}
	insp, err := m.InspectContainer(context.Background(), id[:12])
	if err != nil || insp.Config.Hostname != id[:12] || insp.HostConfig.NetworkMode != "bridge" || insp.State.Status != container.StateCreated ||
		insp.State.StartedAt != zeroTimeText || !validName(strings.TrimPrefix(insp.Name, "/")) {
		t.Fatalf("inspect = %+v %v", insp, err)
	}
	none := create(t, m, "isolated", container.Config{}, container.HostConfig{NetworkMode: "none"})
	if rt.specs[none].HostNetwork {
		t.Fatal("network none must get its own namespace")
	}
}

func TestCreateErrors(t *testing.T) {
	m, _ := newTestManager(t, newFakeRuntime())
	ctx := context.Background()
	req := func(img string, hc container.HostConfig) api.CreateOptions {
		return api.CreateOptions{Req: container.CreateRequest{Config: &container.Config{Image: img}, HostConfig: &hc}}
	}
	if _, err := m.CreateContainer(ctx, req("missing", container.HostConfig{})); !errs.IsNotFound(err) {
		t.Fatalf("missing image = %v", err)
	}
	if _, err := m.CreateContainer(ctx, req("", container.HostConfig{})); errs.Status(err) != 400 {
		t.Fatalf("no image = %v", err)
	}
	if _, err := m.CreateContainer(ctx, req("alpine", container.HostConfig{RestartPolicy: container.RestartPolicy{Name: "sometimes"}})); errs.Status(err) != 400 {
		t.Fatalf("restart policy = %v", err)
	}
	bad := req("alpine", container.HostConfig{})
	bad.Name = "bad name"
	if _, err := m.CreateContainer(ctx, bad); errs.Status(err) != 400 {
		t.Fatalf("bad name = %v", err)
	}
	create(t, m, "web", container.Config{}, container.HostConfig{})
	dup := req("alpine", container.HostConfig{})
	dup.Name = "web"
	if _, err := m.CreateContainer(ctx, dup); errs.Status(err) != 409 {
		t.Fatalf("duplicate = %v", err)
	}
}

func TestStartLogsStopWait(t *testing.T) {
	rt := newFakeRuntime()
	rt.output = "hello\n"
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "web", container.Config{}, container.HostConfig{})
	next, _ := m.WaitContainer(ctx, "web", container.WaitConditionNextExit)
	if err := m.StartContainer(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := m.StartContainer(ctx, "web"); !errs.IsNotModified(err) {
		t.Fatalf("second start = %v", err)
	}
	list, _ := m.ListContainers(ctx, api.ContainerListOptions{})
	if len(list) != 1 || list[0].State != container.StateRunning || !strings.HasPrefix(list[0].Status, "Up ") || list[0].Command != "/bin/sh" {
		t.Fatalf("ps = %+v", list)
	}
	if insp, _ := m.InspectContainer(ctx, id); insp.State.Pid != 4242 || !insp.State.Running {
		t.Fatalf("inspect running = %+v", insp.State)
	}
	if err := m.StopContainer(ctx, "web", api.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	if code := (<-next).StatusCode; code != 143 {
		t.Fatalf("next-exit code = %d", code)
	}
	if code := waitFor(t, m, "web", container.WaitConditionNotRunning); code != 143 {
		t.Fatalf("not-running code = %d", code)
	}
	if err := m.StopContainer(ctx, "web", api.StopOptions{}); !errs.IsNotModified(err) {
		t.Fatalf("stop stopped = %v", err)
	}
	if list, _ := m.ListContainers(ctx, api.ContainerListOptions{}); len(list) != 0 {
		t.Fatal("stopped container listed without --all")
	}
	all, _ := m.ListContainers(ctx, api.ContainerListOptions{All: true})
	if len(all) != 1 || !strings.HasPrefix(all[0].Status, "Exited (143)") {
		t.Fatalf("ps -a = %+v", all)
	}
	ls, err := m.ContainerLogs(ctx, "web", api.LogsOptions{Stdout: true, Stderr: true, Tail: -1})
	tty, entries := ls.TTY, ls.Entries
	if err != nil || tty || len(entries) != 1 || string(entries[0].Line) != "hello\n" {
		t.Fatalf("logs = %v %+v %v", tty, entries, err)
	}
	if ls, err := m.ContainerLogs(ctx, "web", api.LogsOptions{Stdout: true, Follow: true}); err != nil || ls.Follow != nil {
		t.Fatalf("follow of a stopped container must end at once: %+v %v", ls, err)
	}
	// restart appends to the same log
	if err := m.RestartContainer(ctx, "web", api.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	if ls, _ := m.ContainerLogs(ctx, "web", api.LogsOptions{Stdout: true, Tail: -1}); len(ls.Entries) != 2 {
		t.Fatalf("log after restart = %d entries", len(ls.Entries))
	}
}

func TestStopTimeoutKills(t *testing.T) {
	rt := newFakeRuntime()
	rt.ignoreTerm = true
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "stubborn", container.Config{StopSignal: "SIGINT"}, container.HostConfig{})
	_ = m.StartContainer(ctx, id)
	zero := 0
	if err := m.StopContainer(ctx, id, api.StopOptions{Timeout: &zero}); err != nil {
		t.Fatal(err)
	}
	sigs := rt.task(id).signals
	if len(sigs) != 2 || sigs[0] != syscall.SIGINT || sigs[1] != syscall.SIGKILL {
		t.Fatalf("signals = %v", sigs)
	}
	if insp, _ := m.InspectContainer(ctx, id); insp.State.ExitCode != 137 {
		t.Fatalf("exit = %d", insp.State.ExitCode)
	}
}

func TestKillRemoveRename(t *testing.T) {
	rt := newFakeRuntime()
	rt.ignoreTerm = true
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "web", container.Config{}, container.HostConfig{})
	if err := m.KillContainer(ctx, "web", ""); errs.Status(err) != 409 {
		t.Fatalf("kill created = %v", err)
	}
	_ = m.StartContainer(ctx, "web")
	if err := m.KillContainer(ctx, "web", "HUP"); err != nil {
		t.Fatal(err)
	}
	if err := m.KillContainer(ctx, "web", "BOGUS"); errs.Status(err) != 400 {
		t.Fatalf("bad signal = %v", err)
	}
	if err := m.RemoveContainer(ctx, "web", api.RemoveOptions{}); errs.Status(err) != 409 {
		t.Fatalf("rm running = %v", err)
	}
	if err := m.RenameContainer(ctx, "web", "front"); err != nil {
		t.Fatal(err)
	}
	if err := m.RenameContainer(ctx, "front", "bad name"); errs.Status(err) != 400 {
		t.Fatalf("bad rename = %v", err)
	}
	removed, _ := m.WaitContainer(ctx, "front", container.WaitConditionRemoved)
	if err := m.RemoveContainer(ctx, "front", api.RemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if code := (<-removed).StatusCode; code != 137 {
		t.Fatalf("removed code = %d", code)
	}
	if _, err := m.InspectContainer(ctx, id); !errs.IsNotFound(err) {
		t.Fatal("container still there")
	}
	if len(rt.deleted) != 1 || rt.deleted[0] != id {
		t.Fatalf("runtime deletes = %v", rt.deleted)
	}
}

func TestAutoRemove(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "", container.Config{}, container.HostConfig{AutoRemove: true})
	removed, _ := m.WaitContainer(ctx, id, container.WaitConditionRemoved)
	_ = m.StartContainer(ctx, id)
	rt.task(id).exit(3)
	select {
	case r := <-removed:
		if r.StatusCode != 3 {
			t.Fatalf("code = %d", r.StatusCode)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("auto remove did not happen")
	}
	if _, err := m.InspectContainer(ctx, id); !errs.IsNotFound(err) {
		t.Fatal("auto-removed container still there")
	}
}

func TestStartFailure(t *testing.T) {
	rt := newFakeRuntime()
	rt.startErr = errors.New(`exec: "nope": executable file not found in $PATH`)
	m, _ := newTestManager(t, rt)
	id := create(t, m, "", container.Config{Cmd: []string{"nope"}}, container.HostConfig{})
	if err := m.StartContainer(context.Background(), id); errs.Status(err) != 400 {
		t.Fatalf("start = %v", err)
	}
	insp, _ := m.InspectContainer(context.Background(), id)
	if insp.State.ExitCode != 127 || insp.State.Status != container.StateCreated || insp.State.Error == "" {
		t.Fatalf("state = %+v", insp.State)
	}
	rt.startErr = errors.New("cgroup trouble")
	if err := m.StartContainer(context.Background(), id); errs.Status(err) != 500 {
		t.Fatalf("other failure = %v", err)
	}
}

func TestListFiltersAndPrune(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	a := create(t, m, "alpha", container.Config{Labels: map[string]string{"tier": "web"}}, container.HostConfig{})
	b := create(t, m, "beta", container.Config{}, container.HostConfig{})
	_ = m.StartContainer(ctx, b)
	cases := []struct {
		f    map[string][]string
		all  bool
		want string
	}{
		{map[string][]string{"name": {"alp"}}, true, "alpha"},
		{map[string][]string{"label": {"tier=web"}}, true, "alpha"},
		{map[string][]string{"label": {"tier=db"}}, true, ""},
		{map[string][]string{"status": {"created"}}, false, "alpha"},
		{map[string][]string{"id": {b[:6]}}, false, "beta"},
		{nil, true, "beta,alpha"},
	}
	for _, c := range cases {
		list, err := m.ListContainers(ctx, api.ContainerListOptions{All: c.all, Filters: c.f})
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, s := range list {
			names = append(names, strings.TrimPrefix(s.Names[0], "/"))
		}
		if strings.Join(names, ",") != c.want {
			t.Errorf("filter %v = %v, want %s", c.f, names, c.want)
		}
	}
	if l, _ := m.ListContainers(ctx, api.ContainerListOptions{Limit: 1}); len(l) != 1 {
		t.Fatalf("limit = %d", len(l))
	}
	if _, err := m.ListContainers(ctx, api.ContainerListOptions{Filters: map[string][]string{"nope": {"x"}}}); errs.Status(err) != 400 {
		t.Fatalf("unknown filter = %v", err)
	}
	if _, err := m.ListContainers(ctx, api.ContainerListOptions{Filters: map[string][]string{"status": {"sleepy"}}}); errs.Status(err) != 400 {
		t.Fatalf("bad status = %v", err)
	}
	if r, err := m.PruneContainers(ctx, map[string][]string{"until": {"1h"}}); err != nil || len(r.ContainersDeleted) != 0 {
		t.Fatalf("prune until 1h ago = %+v %v", r, err) // all were created just now
	}
	report, err := m.PruneContainers(ctx, nil)
	if err != nil || len(report.ContainersDeleted) != 1 || report.ContainersDeleted[0] != a || report.SpaceReclaimed != 1000 {
		t.Fatalf("prune = %+v %v", report, err)
	}
	if _, err := m.PruneContainers(ctx, map[string][]string{"ancestor": {"x"}}); errs.Status(err) != 400 {
		t.Fatalf("prune filter = %v", err)
	}
	if _, err := m.PruneContainers(ctx, map[string][]string{"until": {"soon"}}); errs.Status(err) != 400 {
		t.Fatalf("prune until = %v", err)
	}
}

func TestReconcile(t *testing.T) {
	s, _ := OpenStore(t.TempDir())
	now := time.Now()
	running := func(id, name string, auto bool) Record {
		r := rec(id, name, now)
		r.State = State{Status: container.StateRunning, Pid: 9, StartedAt: now}
		r.HostConfig.AutoRemove = auto
		return r
	}
	lostID, aliveID, autoID, removingID := "1111"+id1[4:], "2222"+id1[4:], "3333"+id1[4:], "4444"+id1[4:]
	_ = s.Add(running(lostID, "lost", false))
	_ = s.Add(running(aliveID, "alive", false))
	_ = s.Add(running(autoID, "auto", true))
	half := rec(removingID, "half", now)
	half.State.Status = container.StateRemoving
	_ = s.Add(half)
	rt := newFakeRuntime()
	alive := &fakeTask{pid: 77, exited: make(chan Exit, 1)}
	rt.reattach[aliveID] = alive
	m := NewManager(context.Background(), Deps{Store: s, Runtime: rt, Networks: testNets(t), Ports: ports.NewWithListen(ports.Loopback), Volumes: testVols(t), Events: events.New()})
	if r, _ := s.Get("lost"); r.State.Status != container.StateExited || r.State.ExitCode != lostExitCode {
		t.Fatalf("lost = %+v", r.State)
	}
	for _, gone := range []string{"auto", "half"} {
		if _, err := s.Get(gone); !errs.IsNotFound(err) {
			t.Fatalf("%s should be removed", gone)
		}
	}
	if !m.isRunning(aliveID) {
		t.Fatal("alive task not adopted")
	}
	alive.exit(0)
	if code := waitFor(t, m, "alive", container.WaitConditionNotRunning); code != 0 {
		t.Fatalf("alive exit = %d", code)
	}
}

func TestRemovalFailureWakesWaiters(t *testing.T) {
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	id := create(t, m, "", container.Config{}, container.HostConfig{})
	removed, _ := m.WaitContainer(ctx, id, container.WaitConditionRemoved)
	rt.deleteErr = errors.New("snapshot busy")
	if err := m.RemoveContainer(ctx, id, api.RemoveOptions{}); err == nil {
		t.Fatal("removal should fail")
	}
	select {
	case r := <-removed:
		if r.Error == nil || !strings.Contains(r.Error.Message, "snapshot busy") {
			t.Fatalf("wait response = %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("removed waiter hangs after a failed removal")
	}
	if insp, _ := m.InspectContainer(ctx, id); insp.State.Status != container.StateDead {
		t.Fatalf("state = %s", insp.State.Status)
	}
	rt.deleteErr = nil
	again, _ := m.WaitContainer(ctx, id, container.WaitConditionRemoved)
	if err := m.RemoveContainer(ctx, id, api.RemoveOptions{}); err != nil {
		t.Fatal(err)
	}
	if r := <-again; r.Error != nil {
		t.Fatalf("second removal = %+v", r)
	}
	if _, err := m.WaitContainer(ctx, id, container.WaitConditionRemoved); !errs.IsNotFound(err) {
		t.Fatalf("wait on removed container = %v", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.notes) != 0 || len(m.ops) != 0 {
		t.Fatalf("leaked notes=%d ops=%d", len(m.notes), len(m.ops))
	}
}

func TestLogWriteAfterClose(t *testing.T) {
	l, err := openLog(t.TempDir() + "/x.log")
	if err != nil {
		t.Fatal(err)
	}
	w := l.stream("stdout")
	_ = l.Close()
	_, _ = w.Write([]byte("late\n"))
	w.Flush()
	if err := l.Close(); err != nil {
		t.Fatal("double close must be harmless")
	}
}

func testVols(t *testing.T) *volumes.Store {
	t.Helper()
	v, err := volumes.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return v
}
