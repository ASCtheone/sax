package cmm

import (
	"context"
	"fmt"
	"io"
	"iter"
	"strconv"
	"strings"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/api/types/volume"
	"github.com/moby/moby/client"
)

// fakeEngine keeps containers, networks, volumes and images in memory.
type fakeEngine struct {
	mu            sync.Mutex
	next          int
	containers    map[string]*fakeCtr
	networks      map[string]map[string]string // name -> labels
	volumes       map[string]map[string]string
	images        map[string]bool
	imageIDs      map[string]string // overrides sha256:<ref>
	netInUse      map[string]bool
	logOpts       []client.ContainerLogsOptions
	pulled        []string
	pullAuth      []string // X-Registry-Auth sent with each pull
	pullErr       error
	pullStreamErr string                            // reported inside the pull's progress stream
	health        map[string]container.HealthStatus // by name: what inspect reports
	exitCode      map[string]int                    // by name: exits at once with this code
	log           []string
}

type fakeCtr struct {
	id, name string
	opts     client.ContainerCreateOptions
	state    container.ContainerState
	started  string // RFC3339Nano of the last start
}

func newFakeEngine() *fakeEngine {
	return &fakeEngine{containers: map[string]*fakeCtr{}, networks: map[string]map[string]string{},
		volumes: map[string]map[string]string{}, images: map[string]bool{}, imageIDs: map[string]string{}, netInUse: map[string]bool{}, health: map[string]container.HealthStatus{},
		exitCode: map[string]int{}}
}

func (f *fakeEngine) record(s string, a ...any) { f.log = append(f.log, fmt.Sprintf(s, a...)) }

func matches(labels map[string]string, flt client.Filters) bool {
	for v := range flt["label"] {
		k, want, _ := strings.Cut(v, "=")
		if labels[k] != want {
			return false
		}
	}
	return true
}

func (f *fakeEngine) ContainerList(_ context.Context, o client.ContainerListOptions) (client.ContainerListResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []container.Summary
	for _, c := range f.containers {
		if !o.All && c.state != container.StateRunning {
			continue
		}
		if !matches(c.opts.Config.Labels, o.Filters) {
			continue
		}
		sum := container.Summary{ID: c.id, Names: []string{"/" + c.name}, Labels: c.opts.Config.Labels,
			State: c.state, Image: c.opts.Config.Image, Status: string(c.state)}
		sum.HostConfig.NetworkMode = string(c.opts.HostConfig.NetworkMode)
		for port, bs := range c.opts.HostConfig.PortBindings {
			for _, b := range bs {
				if hp, err := strconv.Atoi(b.HostPort); err == nil && c.state == container.StateRunning {
					sum.Ports = append(sum.Ports, container.PortSummary{PrivatePort: port.Num(), PublicPort: uint16(hp), Type: string(port.Proto())})
				}
			}
		}
		out = append(out, sum)
	}
	return client.ContainerListResult{Items: out}, nil
}

func (f *fakeEngine) ContainerCreate(_ context.Context, o client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.containers {
		if c.name == o.Name {
			return client.ContainerCreateResult{}, cerrdefs.ErrConflict.WithMessage("name in use")
		}
	}
	f.next++
	id := fmt.Sprintf("%064d", f.next)
	f.containers[id] = &fakeCtr{id: id, name: o.Name, opts: o, state: container.StateCreated}
	f.record("create %s", o.Name)
	return client.ContainerCreateResult{ID: id}, nil
}

func (f *fakeEngine) ContainerStart(_ context.Context, id string, _ client.ContainerStartOptions) (client.ContainerStartResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[id]
	if !ok {
		return client.ContainerStartResult{}, cerrdefs.ErrNotFound
	}
	c.state = container.StateRunning
	c.started = time.Now().Format(time.RFC3339Nano)
	if _, exits := f.exitCode[c.name]; exits {
		c.state = container.StateExited
	}
	f.record("start %s", c.name)
	return client.ContainerStartResult{}, nil
}

func (f *fakeEngine) ContainerStop(_ context.Context, id string, _ client.ContainerStopOptions) (client.ContainerStopResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c, ok := f.containers[id]; ok {
		c.state = container.StateExited
		f.record("stop %s", c.name)
	}
	return client.ContainerStopResult{}, nil
}

func (f *fakeEngine) ContainerRemove(_ context.Context, id string, o client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[id]
	if !ok {
		return client.ContainerRemoveResult{}, cerrdefs.ErrNotFound
	}
	delete(f.containers, id)
	f.record("rm %s v=%t", c.name, o.RemoveVolumes)
	return client.ContainerRemoveResult{}, nil
}

func (f *fakeEngine) ContainerInspect(_ context.Context, id string, _ client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.lookupLocked(id)
	if c == nil {
		return client.ContainerInspectResult{}, cerrdefs.ErrNotFound
	}
	st := &container.State{Status: c.state, Running: c.state == container.StateRunning, ExitCode: f.exitCode[c.name], StartedAt: c.started}
	if h, ok := f.health[c.name]; ok {
		st.Health = &container.Health{Status: h}
	}
	return client.ContainerInspectResult{Container: container.InspectResponse{ID: c.id, Name: "/" + c.name, State: st, HostConfig: c.opts.HostConfig}}, nil
}

// lookupLocked finds a container by ID or name.
func (f *fakeEngine) lookupLocked(ref string) *fakeCtr {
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

func (f *fakeEngine) ContainerRename(_ context.Context, id string, o client.ContainerRenameOptions) (client.ContainerRenameResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.lookupLocked(id)
	if c == nil {
		return client.ContainerRenameResult{}, cerrdefs.ErrNotFound
	}
	if other := f.lookupLocked(o.NewName); other != nil {
		return client.ContainerRenameResult{}, cerrdefs.ErrConflict.WithMessage("name in use")
	}
	f.record("rename %s %s", c.name, o.NewName)
	c.name = o.NewName
	return client.ContainerRenameResult{}, nil
}

// TakeoverPorts is the engine's port takeover: id inherits from's bindings.
func (f *fakeEngine) TakeoverPorts(_ context.Context, id, from string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	nc, oc := f.lookupLocked(id), f.lookupLocked(from)
	if nc == nil || oc == nil {
		return cerrdefs.ErrNotFound
	}
	if nc.state != container.StateRunning || oc.state != container.StateRunning {
		return cerrdefs.ErrConflict.WithMessage("not running")
	}
	nhc, ohc := *nc.opts.HostConfig, *oc.opts.HostConfig
	nhc.PortBindings, ohc.PortBindings = ohc.PortBindings, nil
	nc.opts.HostConfig, oc.opts.HostConfig = &nhc, &ohc
	f.record("takeover %s from %s", nc.name, oc.name)
	return nil
}

func (f *fakeEngine) NetworkList(_ context.Context, o client.NetworkListOptions) (client.NetworkListResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []network.Summary
	for name, labels := range f.networks {
		if names := o.Filters["name"]; len(names) > 0 {
			hit := false
			for n := range names {
				hit = hit || strings.Contains(name, n)
			}
			if !hit {
				continue
			}
		}
		if !matches(labels, o.Filters) {
			continue
		}
		out = append(out, network.Summary{Network: network.Network{Name: name, ID: "id-" + name, Labels: labels}})
	}
	return client.NetworkListResult{Items: out}, nil
}

func (f *fakeEngine) NetworkCreate(_ context.Context, name string, o client.NetworkCreateOptions) (client.NetworkCreateResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.networks[name] = o.Labels
	f.record("net create %s", name)
	return client.NetworkCreateResult{ID: "id-" + name}, nil
}

func (f *fakeEngine) NetworkRemove(_ context.Context, id string, _ client.NetworkRemoveOptions) (client.NetworkRemoveResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := strings.TrimPrefix(id, "id-")
	if f.netInUse[name] {
		return client.NetworkRemoveResult{}, cerrdefs.ErrConflict.WithMessage("has active endpoints")
	}
	delete(f.networks, name)
	f.record("net rm %s", name)
	return client.NetworkRemoveResult{}, nil
}

func (f *fakeEngine) VolumeInspect(_ context.Context, id string, _ client.VolumeInspectOptions) (client.VolumeInspectResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	labels, ok := f.volumes[id]
	if !ok {
		return client.VolumeInspectResult{}, cerrdefs.ErrNotFound
	}
	return client.VolumeInspectResult{Volume: volume.Volume{Name: id, Labels: labels}}, nil
}

func (f *fakeEngine) VolumeCreate(_ context.Context, o client.VolumeCreateOptions) (client.VolumeCreateResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.volumes[o.Name] = o.Labels
	f.record("vol create %s", o.Name)
	return client.VolumeCreateResult{}, nil
}

func (f *fakeEngine) VolumeRemove(_ context.Context, id string, _ client.VolumeRemoveOptions) (client.VolumeRemoveResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.volumes, id)
	f.record("vol rm %s", id)
	return client.VolumeRemoveResult{}, nil
}

func (f *fakeEngine) ImageInspect(_ context.Context, id string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.images[id] {
		return client.ImageInspectResult{}, cerrdefs.ErrNotFound
	}
	res := client.ImageInspectResult{}
	res.ID = "sha256:" + id
	if v := f.imageIDs[id]; v != "" {
		res.ID = v
	}
	return res, nil
}

func (f *fakeEngine) ImagePull(_ context.Context, ref string, o client.ImagePullOptions) (client.ImagePullResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pullErr != nil {
		return nil, f.pullErr
	}
	f.pulled = append(f.pulled, ref)
	f.pullAuth = append(f.pullAuth, o.RegistryAuth)
	if f.pullStreamErr != "" {
		return fakePull{io.NopCloser(strings.NewReader("")), f.pullStreamErr}, nil
	}
	f.images[ref] = true
	return fakePull{io.NopCloser(strings.NewReader("")), ""}, nil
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

var _ Engine = (*fakeEngine)(nil)
