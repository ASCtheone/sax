package mcp

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"testing"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/api/types/volume"
	"github.com/moby/moby/client"
)

// fakeCM is an in-memory engine. Methods the tools never call panic
// through the nil embedded interface.
type fakeCM struct {
	cmEngine
	mu         sync.Mutex
	next       int
	containers map[string]*fakeContainer // by id
	images     map[string]string         // ref -> id
	networks   map[string]network.Inspect
	volumes    map[string]volume.Volume
	execs      map[string]fakeExec
	pullErr    string // reported inside the pull stream
	failOn     map[string]error
	closed     int
	log        []string
}

type fakeContainer struct {
	id, name string
	opts     client.ContainerCreateOptions
	state    container.ContainerState
	exitCode int
	output   string // what the container prints
}

type fakeExec struct {
	container string
	cmd       []string
}

func newFakeCM() *fakeCM {
	return &fakeCM{containers: map[string]*fakeContainer{}, images: map[string]string{},
		networks: map[string]network.Inspect{}, volumes: map[string]volume.Volume{}, execs: map[string]fakeExec{},
		failOn: map[string]error{}}
}

// install points connectEngine at f for the test.
func (f *fakeCM) install(t *testing.T) {
	t.Helper()
	old := connectEngine
	connectEngine = func(string) (cmEngine, error) { return f, nil }
	t.Cleanup(func() { connectEngine = old })
}

func (f *fakeCM) record(format string, a ...any) { f.log = append(f.log, fmt.Sprintf(format, a...)) }

func (f *fakeCM) fail(op string) error { return f.failOn[op] }

func (f *fakeCM) find(ref string) *fakeContainer {
	if c, ok := f.containers[ref]; ok {
		return c
	}
	for _, c := range f.containers {
		if c.name == ref {
			return c
		}
	}
	return nil
}

// add puts a container straight into the engine.
func (f *fakeCM) add(name, img string, state container.ContainerState, labels map[string]string) *fakeContainer {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	c := &fakeContainer{id: fmt.Sprintf("c%03d", f.next), name: name, state: state,
		opts: client.ContainerCreateOptions{Name: name, Config: &container.Config{Image: img, Labels: labels}, HostConfig: &container.HostConfig{}}}
	f.containers[c.id] = c
	return c
}

func (f *fakeCM) Close() error { f.closed++; return nil }

func matchLabels(labels map[string]string, flt client.Filters) bool {
	for v := range flt["label"] {
		k, want, hasValue := strings.Cut(v, "=")
		got, ok := labels[k]
		if !ok || (hasValue && got != want) {
			return false
		}
	}
	return true
}

func (f *fakeCM) ContainerList(_ context.Context, o client.ContainerListOptions) (client.ContainerListResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail("list"); err != nil {
		return client.ContainerListResult{}, err
	}
	var out []container.Summary
	for _, c := range f.containers {
		if !o.All && c.state != container.StateRunning {
			continue
		}
		if !matchLabels(c.opts.Config.Labels, o.Filters) {
			continue
		}
		if names := o.Filters["name"]; len(names) > 0 {
			hit := false
			for n := range names {
				hit = hit || strings.Contains(c.name, n)
			}
			if !hit {
				continue
			}
		}
		s := container.Summary{ID: c.id, Names: []string{"/" + c.name}, Image: c.opts.Config.Image, State: c.state,
			Status: string(c.state), Labels: c.opts.Config.Labels}
		for port, bs := range c.opts.HostConfig.PortBindings {
			for range bs {
				s.Ports = append(s.Ports, container.PortSummary{IP: netip.MustParseAddr("0.0.0.0"), PrivatePort: port.Num(), PublicPort: 8080, Type: string(port.Proto())})
			}
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return client.ContainerListResult{Items: out}, nil
}

func (f *fakeCM) ContainerCreate(_ context.Context, o client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail("create"); err != nil {
		return client.ContainerCreateResult{}, err
	}
	if o.Name != "" && f.find(o.Name) != nil {
		return client.ContainerCreateResult{}, cerrdefs.ErrConflict.WithMessage("name in use")
	}
	f.next++
	id := fmt.Sprintf("c%03d", f.next)
	name := o.Name
	if name == "" {
		name = "auto_" + id
	}
	if o.HostConfig == nil {
		o.HostConfig = &container.HostConfig{}
	}
	f.containers[id] = &fakeContainer{id: id, name: name, opts: o, state: container.StateCreated, output: "hello\n"}
	f.record("create %s %s", name, o.Config.Image)
	return client.ContainerCreateResult{ID: id}, nil
}

func (f *fakeCM) setState(ref string, st container.ContainerState, op string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail(op); err != nil {
		return err
	}
	c := f.find(ref)
	if c == nil {
		return cerrdefs.ErrNotFound.WithMessage("no such container: " + ref)
	}
	c.state = st
	f.record("%s %s", op, c.name)
	return nil
}

func (f *fakeCM) ContainerStart(_ context.Context, id string, _ client.ContainerStartOptions) (client.ContainerStartResult, error) {
	return client.ContainerStartResult{}, f.setState(id, container.StateRunning, "start")
}

func (f *fakeCM) ContainerStop(_ context.Context, id string, _ client.ContainerStopOptions) (client.ContainerStopResult, error) {
	return client.ContainerStopResult{}, f.setState(id, container.StateExited, "stop")
}

func (f *fakeCM) ContainerRestart(_ context.Context, id string, _ client.ContainerRestartOptions) (client.ContainerRestartResult, error) {
	return client.ContainerRestartResult{}, f.setState(id, container.StateRunning, "restart")
}

func (f *fakeCM) ContainerRemove(_ context.Context, id string, o client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.find(id)
	if c == nil {
		return client.ContainerRemoveResult{}, cerrdefs.ErrNotFound.WithMessage("no such container: " + id)
	}
	if c.state == container.StateRunning && !o.Force {
		return client.ContainerRemoveResult{}, cerrdefs.ErrConflict.WithMessage("container is running")
	}
	delete(f.containers, c.id)
	f.record("rm %s force=%t", c.name, o.Force)
	return client.ContainerRemoveResult{}, nil
}

func (f *fakeCM) ContainerInspect(_ context.Context, id string, _ client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.find(id)
	if c == nil {
		return client.ContainerInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such container: " + id)
	}
	st := &container.State{Status: c.state, Running: c.state == container.StateRunning, ExitCode: c.exitCode,
		StartedAt: "2026-12-14T10:00:00Z", Health: &container.Health{Status: container.Healthy}}
	ports := network.PortMap{}
	for p, bs := range c.opts.HostConfig.PortBindings {
		ports[p] = bs
	}
	return client.ContainerInspectResult{Container: container.InspectResponse{
		ID: c.id, Name: "/" + c.name, Image: "sha256:img", State: st, Config: c.opts.Config,
		Mounts: []container.MountPoint{{Type: "bind", Source: "/src", Destination: "/dst", RW: true}},
		NetworkSettings: &container.NetworkSettings{Ports: ports, Networks: map[string]*network.EndpointSettings{
			"bridge": {IPAddress: netip.MustParseAddr("172.17.0.2"), Aliases: []string{c.name}}, "gone": nil}},
	}}, nil
}

// frame is one stdcopy frame of stream (1 stdout, 2 stderr).
func frame(stream byte, s string) []byte {
	hdr := make([]byte, 8)
	hdr[0] = stream
	binary.BigEndian.PutUint32(hdr[4:], uint32(len(s)))
	return append(hdr, s...)
}

func (f *fakeCM) ContainerLogs(_ context.Context, id string, o client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.find(id)
	if c == nil {
		return nil, cerrdefs.ErrNotFound
	}
	f.record("logs %s tail=%s", c.name, o.Tail)
	if c.opts.Config.Tty {
		return io.NopCloser(strings.NewReader(c.output)), nil
	}
	return io.NopCloser(strings.NewReader(string(frame(1, c.output)) + string(frame(2, "warn\n")))), nil
}

func (f *fakeCM) ContainerWait(_ context.Context, id string, _ client.ContainerWaitOptions) client.ContainerWaitResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	res, errs := make(chan container.WaitResponse, 1), make(chan error, 1)
	c := f.find(id)
	switch {
	case c == nil:
		errs <- cerrdefs.ErrNotFound
	case f.failOn["wait"] != nil:
		errs <- f.failOn["wait"]
	default:
		c.state = container.StateExited
		res <- container.WaitResponse{StatusCode: int64(c.exitCode)}
	}
	return client.ContainerWaitResult{Result: res, Error: errs}
}

func (f *fakeCM) ContainerAttach(_ context.Context, id string, _ client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
	f.mu.Lock()
	c := f.find(id)
	f.mu.Unlock()
	if c == nil {
		return client.ContainerAttachResult{}, cerrdefs.ErrNotFound
	}
	return client.ContainerAttachResult{HijackedResponse: pipeResponse(string(frame(1, c.output)) + string(frame(2, "err\n")))}, nil
}

// pipeResponse is a hijacked connection that sends out and ends.
func pipeResponse(out string) client.HijackedResponse {
	ours, theirs := net.Pipe()
	go func() {
		_, _ = theirs.Write([]byte(out))
		_ = theirs.Close()
	}()
	return client.NewHijackedResponse(ours, "")
}

func (f *fakeCM) ExecCreate(_ context.Context, id string, o client.ExecCreateOptions) (client.ExecCreateResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.find(id)
	if c == nil {
		return client.ExecCreateResult{}, cerrdefs.ErrNotFound
	}
	if c.state != container.StateRunning {
		return client.ExecCreateResult{}, cerrdefs.ErrConflict.WithMessage("container is not running")
	}
	f.next++
	execID := fmt.Sprintf("e%03d", f.next)
	f.execs[execID] = fakeExec{container: c.id, cmd: o.Cmd}
	return client.ExecCreateResult{ID: execID}, nil
}

func (f *fakeCM) ExecAttach(_ context.Context, id string, _ client.ExecAttachOptions) (client.ExecAttachResult, error) {
	f.mu.Lock()
	ex := f.execs[id]
	f.mu.Unlock()
	if len(ex.cmd) > 0 && ex.cmd[0] == "sleep" {
		ours, _ := net.Pipe() // never answers
		return client.ExecAttachResult{HijackedResponse: client.NewHijackedResponse(ours, "")}, nil
	}
	out := strings.Join(ex.cmd, " ")
	return client.ExecAttachResult{HijackedResponse: pipeResponse(string(frame(1, out+"\n")) + string(frame(2, "e\n")))}, nil
}

func (f *fakeCM) ExecInspect(_ context.Context, id string, _ client.ExecInspectOptions) (client.ExecInspectResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ex := f.execs[id]
	code := 0
	if len(ex.cmd) > 0 && ex.cmd[0] == "false" {
		code = 1
	}
	return client.ExecInspectResult{ID: id, ExitCode: code}, nil
}

func (f *fakeCM) ImageList(context.Context, client.ImageListOptions) (client.ImageListResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []image.Summary
	for ref, id := range f.images {
		out = append(out, image.Summary{ID: id, RepoTags: []string{ref}, Size: 42, Created: int64(len(ref))})
	}
	return client.ImageListResult{Items: out}, f.fail("images")
}

func (f *fakeCM) ImageInspect(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, ok := f.images[ref]
	if !ok {
		return client.ImageInspectResult{}, cerrdefs.ErrNotFound.WithMessage("no such image")
	}
	res := client.ImageInspectResult{}
	res.ID = id
	return res, nil
}

type fakePull struct {
	io.ReadCloser
	streamErr string
}

func (p fakePull) JSONMessages(context.Context) iter.Seq2[jsonstream.Message, error] {
	return func(yield func(jsonstream.Message, error) bool) {
		if !yield(jsonstream.Message{Status: "Pulling"}, nil) {
			return
		}
		if p.streamErr != "" {
			yield(jsonstream.Message{Error: &jsonstream.Error{Message: p.streamErr}}, nil)
		}
	}
}

func (fakePull) Wait(context.Context) error { return nil }

func (f *fakeCM) ImagePull(_ context.Context, ref string, _ client.ImagePullOptions) (client.ImagePullResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail("pull"); err != nil {
		return nil, err
	}
	f.record("pull %s", ref)
	if f.pullErr == "" {
		f.images[ref] = "sha256:" + ref
	}
	return fakePull{io.NopCloser(strings.NewReader("")), f.pullErr}, nil
}

func (f *fakeCM) ImageRemove(_ context.Context, ref string, _ client.ImageRemoveOptions) (client.ImageRemoveResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, ok := f.images[ref]
	if !ok {
		return client.ImageRemoveResult{}, cerrdefs.ErrNotFound
	}
	delete(f.images, ref)
	return client.ImageRemoveResult{Items: []image.DeleteResponse{{Untagged: ref}, {Deleted: id}}}, nil
}

func (f *fakeCM) NetworkList(_ context.Context, o client.NetworkListOptions) (client.NetworkListResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []network.Summary
	for _, n := range f.networks {
		if matchLabels(n.Labels, o.Filters) {
			out = append(out, network.Summary{Network: n.Network})
		}
	}
	return client.NetworkListResult{Items: out}, f.fail("networks")
}

func (f *fakeCM) NetworkCreate(_ context.Context, name string, o client.NetworkCreateOptions) (client.NetworkCreateResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.networks[name]; ok {
		return client.NetworkCreateResult{}, cerrdefs.ErrConflict.WithMessage("network exists")
	}
	n := network.Inspect{Network: network.Network{ID: "n-" + name, Name: name, Driver: o.Driver, Internal: o.Internal,
		Labels: o.Labels, Options: o.Options}}
	n.IPAM.Config = []network.IPAMConfig{{Subnet: netip.MustParsePrefix("10.9.0.0/24"), Gateway: netip.MustParseAddr("10.9.0.1")}}
	f.networks[name] = n
	f.record("net create %s", name)
	return client.NetworkCreateResult{ID: n.ID}, nil
}

func (f *fakeCM) NetworkInspect(_ context.Context, name string, _ client.NetworkInspectOptions) (client.NetworkInspectResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.networks[name]
	if !ok {
		return client.NetworkInspectResult{}, cerrdefs.ErrNotFound
	}
	return client.NetworkInspectResult{Network: n}, nil
}

func (f *fakeCM) NetworkRemove(_ context.Context, name string, _ client.NetworkRemoveOptions) (client.NetworkRemoveResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, n := range f.networks {
		if k == name || n.ID == name {
			delete(f.networks, k)
			f.record("net rm %s", k)
			return client.NetworkRemoveResult{}, nil
		}
	}
	return client.NetworkRemoveResult{}, cerrdefs.ErrNotFound
}

func (f *fakeCM) VolumeList(context.Context, client.VolumeListOptions) (client.VolumeListResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []volume.Volume
	for _, v := range f.volumes {
		out = append(out, v)
	}
	return client.VolumeListResult{Items: out}, f.fail("volumes")
}

func (f *fakeCM) VolumeInspect(_ context.Context, name string, _ client.VolumeInspectOptions) (client.VolumeInspectResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.volumes[name]
	if !ok {
		return client.VolumeInspectResult{}, cerrdefs.ErrNotFound
	}
	return client.VolumeInspectResult{Volume: v}, nil
}

func (f *fakeCM) VolumeCreate(_ context.Context, o client.VolumeCreateOptions) (client.VolumeCreateResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := o.Name
	if name == "" {
		name = "anon1"
	}
	v := volume.Volume{Name: name, Driver: "local", Labels: o.Labels}
	f.volumes[name] = v
	f.record("vol create %s", name)
	return client.VolumeCreateResult{Volume: v}, nil
}

func (f *fakeCM) VolumeRemove(_ context.Context, name string, _ client.VolumeRemoveOptions) (client.VolumeRemoveResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.volumes[name]; !ok {
		return client.VolumeRemoveResult{}, cerrdefs.ErrNotFound
	}
	delete(f.volumes, name)
	f.record("vol rm %s", name)
	return client.VolumeRemoveResult{}, nil
}

// call runs a registered tool and decodes its JSON answer into out (when
// not nil); it returns the result text and whether it was an error.
func call(t *testing.T, s *Server, tool string, args map[string]interface{}, out any) (string, bool) {
	t.Helper()
	h, ok := s.handlers[tool]
	if !ok {
		t.Fatalf("tool %s not registered", tool)
	}
	res := h(args)
	text := res.Content[0].Text
	if !res.IsError && out != nil {
		if err := json.Unmarshal([]byte(text), out); err != nil {
			t.Fatalf("%s: decode %q: %v", tool, text, err)
		}
	}
	return text, res.IsError
}

func newCMServer(t *testing.T) (*Server, *fakeCM) {
	t.Helper()
	s := NewServer("sax", "test")
	registerCM(s)
	f := newFakeCM()
	f.install(t)
	return s, f
}

var errBoom = errors.New("boom")
