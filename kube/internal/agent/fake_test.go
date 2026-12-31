package agent

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

// fakeEngine is an engine in memory. What a container does comes from its
// image: "ok" exits 0 at once, "fail" exits 1, anything else runs until
// stopped; "missing" can't be pulled.
type fakeEngine struct {
	mu         sync.Mutex
	images     map[string]bool
	containers map[string]*fakeContainer
	volumes    map[string]*fakeVolume
	execCode   map[string]int // by container name (label): an exec's exit code
	nextID     int
	pulls      []string
	down       bool
	vm         bool // it has a micro-VM runtime
	networks   map[string]NetworkSpec
	volRoot    string // VolumePath's directories' parent; "": none
	updates    int    // Update calls that took
	updateErr  error  // Update fails with it
}

// FillVolumeFromImage puts the image's one file, "from", in the volume,
// unless it has files.
func (f *fakeEngine) FillVolumeFromImage(_ context.Context, name, image string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.volumes[name]
	switch {
	case !ok:
		return fmt.Errorf("%w: volume %s", ErrNotFound, name)
	case !f.images[image]:
		return fmt.Errorf("%w: image %s", ErrNotFound, image)
	case len(v.files) == 0:
		v.files = map[string]string{"from": image}
	}
	return nil
}

// Update merges r's set fields into the container's resources, as docker
// update does; updateErr, if set, refuses it.
func (f *fakeEngine) Update(_ context.Context, id string, r Resources) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[id]
	if !ok {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if f.updateErr != nil {
		return f.updateErr
	}
	f.updates++
	for _, p := range []struct{ dst, src *int64 }{{&c.spec.NanoCPUs, &r.NanoCPUs}, {&c.spec.CPUShares, &r.CPUShares},
		{&c.spec.Memory, &r.Memory}, {&c.spec.MemorySwap, &r.MemorySwap}} {
		if *p.src != 0 {
			*p.dst = *p.src
		}
	}
	return nil
}

type fakeContainer struct {
	name  string
	spec  ContainerSpec
	state ContainerState
	logs  []string
}

type fakeVolume struct {
	labels map[string]string
	files  map[string]string
	open   bool // OpenVolume'd
}

func newFakeEngine() *fakeEngine {
	return &fakeEngine{images: map[string]bool{}, containers: map[string]*fakeContainer{}, volumes: map[string]*fakeVolume{}, execCode: map[string]int{}}
}

func (f *fakeEngine) Info(context.Context) (EngineInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return EngineInfo{}, fmt.Errorf("connection refused")
	}
	return EngineInfo{Version: "1.0", OS: "linux", OSImage: "Fake OS", Kernel: "6.1", Arch: "x86_64", CPUs: 4, Memory: 8 << 30, VM: f.vm}, nil
}

func (f *fakeEngine) Pull(_ context.Context, image string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pulls = append(f.pulls, image)
	if strings.HasPrefix(image, "missing") {
		return fmt.Errorf("pull %s: not found", image)
	}
	f.images[image] = true
	return nil
}

func (f *fakeEngine) HasImage(_ context.Context, image string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.images[image], nil
}

func (f *fakeEngine) Create(_ context.Context, name string, s ContainerSpec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.containers {
		if c.name == name {
			return "", fmt.Errorf("conflict: the name %s is in use", name)
		}
	}
	if err := f.checkVM(s); err != nil {
		return "", err
	}
	f.nextID++
	id := fmt.Sprintf("c%03d", f.nextID)
	f.containers[id] = &fakeContainer{name: name, spec: s, state: ContainerState{ID: id, Name: name, ImageID: "sha256:" + s.Image, Labels: s.Labels, Created: true}}
	return id, nil
}

// checkVM refuses VM containers as the engine does: without a VM runtime,
// or joining anything but a pod's VM (a VM sandbox --ipc shareable).
func (f *fakeEngine) checkVM(s ContainerSpec) error {
	if s.Isolation != "vm" {
		if t := f.containers[strings.TrimPrefix(s.NetworkMode, "container:")]; t != nil && t.spec.Isolation == "vm" {
			return fmt.Errorf("can't join container %s: it runs in its own VM", t.state.ID)
		}
		return nil
	}
	refused := func(why string) error {
		return fmt.Errorf("isolation vm: %s (vm runtime %v, network %q, ipc %q)", why, f.vm, s.NetworkMode, s.IpcMode)
	}
	if !f.vm {
		return refused("no VM runtime")
	}
	target, ok := strings.CutPrefix(s.NetworkMode, "container:")
	switch {
	case !ok && s.IpcMode != "" && s.IpcMode != ipcShareable:
		return refused("--ipc without --network container:")
	case !ok:
		return nil
	case s.IpcMode != "" && s.IpcMode != "container:"+target:
		return refused("--ipc names another container")
	}
	if t := f.containers[target]; t == nil || t.spec.Isolation != "vm" || t.spec.IpcMode != ipcShareable {
		return refused("joins only a pod's VM")
	}
	return nil
}

func (f *fakeEngine) Start(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[id]
	if !ok {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	now := time.Now()
	c.state.Created, c.state.Running, c.state.StartedAt = false, true, now
	c.logs = append(c.logs, "started "+c.spec.Image, "attempt "+c.state.Labels[restartLabel])
	switch {
	case c.spec.NetworkMode == hostNetworkMode:
		c.state.IP = ""
	case c.spec.NetworkMode == "":
		c.state.IP = fmt.Sprintf("10.88.0.%d", f.nextID)
	case strings.HasPrefix(c.spec.NetworkMode, "container:"):
		if s := f.containers[strings.TrimPrefix(c.spec.NetworkMode, "container:")]; s != nil {
			c.state.IP = s.state.IP
		}
	default: // a network of its own: the next address in its subnet
		n, ok := f.networks[c.spec.NetworkMode]
		if !ok {
			return fmt.Errorf("%w: network %s", ErrNotFound, c.spec.NetworkMode)
		}
		a := n.Gateway
		for range f.nextID {
			a = a.Next()
		}
		c.state.IP = a.String()
	}
	switch c.spec.Image {
	case "ok":
		c.state.Running, c.state.ExitCode, c.state.FinishedAt = false, 0, now
	case "fail":
		c.state.Running, c.state.ExitCode, c.state.FinishedAt = false, 1, now
	}
	return nil
}

func (f *fakeEngine) Stop(_ context.Context, id string, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[id]
	if !ok {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if c.state.Running {
		c.state.Running, c.state.ExitCode, c.state.FinishedAt = false, 137, time.Now()
	}
	return nil
}

// crash makes the running container named (by its label) exit with code.
func (f *fakeEngine) crash(container string, code int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.containers {
		if c.state.Labels[containerLabel] == container && c.state.Running {
			c.state.Running, c.state.ExitCode, c.state.FinishedAt = false, code, time.Now()
			return true
		}
	}
	return false
}

func (f *fakeEngine) Remove(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.containers[id]; !ok {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	delete(f.containers, id)
	return nil
}

func (f *fakeEngine) Inspect(_ context.Context, id string) (ContainerState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[id]
	if !ok {
		return ContainerState{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return c.state, nil
}

func (f *fakeEngine) List(context.Context) ([]ContainerState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []ContainerState
	for _, c := range f.containers {
		if c.state.Labels[ManagedLabel] == "true" {
			out = append(out, c.state)
		}
	}
	return out, nil
}

func (f *fakeEngine) Exec(_ context.Context, id string, _ []string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[id]
	if !ok || !c.state.Running {
		return -1, fmt.Errorf("container %s isn't running", id)
	}
	return f.execCode[c.state.Labels[containerLabel]], nil
}

func (f *fakeEngine) setExec(container string, code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execCode[container] = code
}

func (f *fakeEngine) CreateVolume(_ context.Context, name string, labels map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.volumes[name] == nil {
		f.volumes[name] = &fakeVolume{labels: labels, files: map[string]string{}}
	}
	return nil
}

func (f *fakeEngine) OpenVolume(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.volumes[name]
	if v == nil {
		return fmt.Errorf("%w: volume %s", ErrNotFound, name)
	}
	v.open = len(v.files) == 0
	return nil
}

func (f *fakeEngine) FillVolume(_ context.Context, name string, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.volumes[name]
	if v == nil {
		return fmt.Errorf("%w: volume %s", ErrNotFound, name)
	}
	v.files = map[string]string{}
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeReg {
			b, _ := io.ReadAll(tr)
			v.files[h.Name] = fmt.Sprintf("%s %o", b, h.Mode)
		}
	}
}

func (f *fakeEngine) RemoveVolume(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.volumes, name)
	return nil
}

// VolumePath is a directory under volRoot (made at first use).
func (f *fakeEngine) VolumePath(_ context.Context, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.volumes[name]; !ok || f.volRoot == "" {
		return "", fmt.Errorf("%w: volume %s", ErrNotFound, name)
	}
	dir := f.volRoot + "/" + name
	return dir, os.MkdirAll(dir, 0o777)
}

func (f *fakeEngine) RemovePodVolumes(_ context.Context, uid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for n, v := range f.volumes {
		if v.labels[PodUIDLabel] == uid {
			delete(f.volumes, n)
		}
	}
	return nil
}

// running is the specs of the running containers named (by label).
func (f *fakeEngine) running(container string) []ContainerSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []ContainerSpec
	for _, c := range f.containers {
		if c.state.Labels[containerLabel] == container && c.state.Running {
			out = append(out, c.spec)
		}
	}
	return out
}

func (f *fakeEngine) count() (containers, volumes int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.containers), len(f.volumes)
}

func (f *fakeEngine) Logs(_ context.Context, id string, o LogOptions) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	lines := c.logs
	if o.Tail >= 0 && o.Tail < len(lines) {
		lines = lines[len(lines)-o.Tail:]
	}
	var b strings.Builder
	for _, l := range lines {
		if o.Timestamps {
			b.WriteString("2026-01-01T00:00:00Z ")
		}
		b.WriteString(l + "\n")
	}
	return io.NopCloser(strings.NewReader(b.String())), nil
}

// ExecStream echoes stdin's lines to stdout, after the command, and says
// "oops" on stderr; its exit code is setExec's.
func (f *fakeEngine) ExecStream(_ context.Context, id string, x ExecRequest) (int, error) {
	f.mu.Lock()
	c, ok := f.containers[id]
	running := ok && c.state.Running
	code := 0
	if ok {
		code = f.execCode[c.state.Labels[containerLabel]]
	}
	f.mu.Unlock()
	if !running {
		return -1, fmt.Errorf("container %s isn't running", id)
	}
	if x.Resize != nil {
		go func() {
			for range x.Resize {
			}
		}()
	}
	if x.Stdout != nil {
		fmt.Fprintf(x.Stdout, "ran %s tty=%v\n", strings.Join(x.Cmd, " "), x.Tty)
	}
	if x.Stdin != nil {
		sc := bufio.NewScanner(x.Stdin)
		for sc.Scan() {
			if x.Stdout != nil {
				fmt.Fprintln(x.Stdout, "echo "+sc.Text())
			}
		}
	}
	if x.Stderr != nil {
		fmt.Fprintln(x.Stderr, "oops")
	}
	return code, nil
}

func (f *fakeEngine) EnsureNetwork(_ context.Context, n NetworkSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.networks == nil {
		f.networks = map[string]NetworkSpec{}
	}
	f.networks[n.Name] = n
	return nil
}

// Attach says it is attached, then echoes stdin's lines to stdout.
func (f *fakeEngine) Attach(_ context.Context, id string, x ExecRequest) error {
	f.mu.Lock()
	c, ok := f.containers[id]
	running := ok && c.state.Running
	f.mu.Unlock()
	if !running {
		return fmt.Errorf("container %s isn't running", id)
	}
	if x.Resize != nil {
		go func() {
			for range x.Resize {
			}
		}()
	}
	if x.Stdout != nil {
		fmt.Fprintf(x.Stdout, "attached tty=%v\n", x.Tty)
	}
	if x.Stdin != nil {
		sc := bufio.NewScanner(x.Stdin)
		for sc.Scan() {
			if x.Stdout != nil {
				fmt.Fprintln(x.Stdout, "echo "+sc.Text())
			}
		}
	}
	return nil
}
