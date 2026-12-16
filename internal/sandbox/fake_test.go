package sandbox

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"iter"
	"net"
	"net/netip"
	"strings"
	"sync"

	cerrdefs "github.com/containerd/errdefs"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

// fakeEngine keeps images, networks and containers in memory.
type fakeEngine struct {
	mu         sync.Mutex
	images     map[string]bool
	labels     map[string]map[string]string // image labels, by image
	networks   map[string]client.NetworkCreateOptions
	netInUse   map[string]bool
	noGateway  bool
	containers map[string]client.ContainerCreateOptions
	started    []string
	pulled     []string
	exitCode   int
	output     string
	pullErr    error
	streamErr  string
	createErr  error
	startErr   error
	egressPort string          // recorded on created networks, as the engine does
	foreign    map[string]bool // containers of other owners, by name
	ctrInspErr error
	inspectErr error
	listed     client.ContainerListOptions
	log        []string
	credNet    string
	creds      []Cred
	credErr    error
	decisions  []Decision
	logTail    int
	policySet  string
	keep       string // a credential host the engine keeps on the list
}

func (f *fakeEngine) EgressLog(_ context.Context, network string, tail int, follow bool, each func(Decision) error) error {
	f.mu.Lock()
	f.logTail = tail
	ds := append([]Decision(nil), f.decisions...)
	f.mu.Unlock()
	if _, ok := f.networks[network]; !ok {
		return errors.New("network " + network + " not found")
	}
	for _, d := range ds {
		if err := each(d); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeEngine) SetEgressPolicy(_ context.Context, network, allow string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.networks[network]
	if !ok {
		return "", errors.New("network " + network + " not found")
	}
	f.policySet = allow
	if f.keep != "" && !strings.Contains(allow, f.keep) {
		allow += "," + f.keep
	}
	n.Options[OptEgressAllow] = allow
	f.networks[network] = n
	return allow, nil
}

func (f *fakeEngine) SetNetworkCredentials(_ context.Context, network string, creds []Cred) (CAFiles, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.credErr != nil {
		return CAFiles{}, f.credErr
	}
	f.credNet, f.creds = network, creds
	dir := "/var/lib/sax/networks/egress/n1/"
	return CAFiles{CACert: "PEM", CAFile: dir + "ca.pem", BundleFile: dir + "bundle.pem"}, nil
}

func newFake() *fakeEngine {
	return &fakeEngine{images: map[string]bool{}, networks: map[string]client.NetworkCreateOptions{},
		netInUse: map[string]bool{}, containers: map[string]client.ContainerCreateOptions{}}
}

func (f *fakeEngine) record(s string) {
	f.log = append(f.log, s)
}

func (f *fakeEngine) ImageInspect(_ context.Context, id string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.inspectErr != nil {
		return client.ImageInspectResult{}, f.inspectErr
	}
	if !f.images[id] {
		return client.ImageInspectResult{}, cerrdefs.ErrNotFound
	}
	res := client.ImageInspectResult{}
	if l, ok := f.labels[id]; ok {
		res.Config = &dockerspec.DockerOCIImageConfig{}
		res.Config.Labels = l
	}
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

func (f *fakeEngine) ImagePull(_ context.Context, ref string, _ client.ImagePullOptions) (client.ImagePullResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pullErr != nil {
		return nil, f.pullErr
	}
	f.pulled = append(f.pulled, ref)
	if f.streamErr == "" {
		f.images[ref] = true
	}
	return fakePull{io.NopCloser(strings.NewReader("")), f.streamErr}, nil
}

func (f *fakeEngine) NetworkInspect(_ context.Context, id string, _ client.NetworkInspectOptions) (client.NetworkInspectResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o, ok := f.networks[id]
	if !ok {
		return client.NetworkInspectResult{}, cerrdefs.ErrNotFound
	}
	var res client.NetworkInspectResult
	res.Network.Name, res.Network.Labels, res.Network.Internal, res.Network.Options = id, o.Labels, o.Internal, o.Options
	if !f.noGateway {
		res.Network.IPAM = network.IPAM{Config: []network.IPAMConfig{
			{Subnet: netip.MustParsePrefix("fd00::/64"), Gateway: netip.MustParseAddr("fd00::1")},
			{Subnet: netip.MustParsePrefix("172.30.0.0/16"), Gateway: netip.MustParseAddr("172.30.0.1")},
		}}
	}
	return res, nil
}

func (f *fakeEngine) NetworkCreate(_ context.Context, name string, o client.NetworkCreateOptions) (client.NetworkCreateResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.networks[name]; ok {
		return client.NetworkCreateResult{}, cerrdefs.ErrConflict
	}
	if f.egressPort != "" {
		o.Options = map[string]string{OptEgressAllow: o.Options[OptEgressAllow], OptEgressPort: f.egressPort}
	}
	f.networks[name] = o
	f.record("network create " + name)
	return client.NetworkCreateResult{ID: name}, nil
}

func (f *fakeEngine) NetworkRemove(_ context.Context, id string, _ client.NetworkRemoveOptions) (client.NetworkRemoveResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.networks[id]; !ok {
		return client.NetworkRemoveResult{}, cerrdefs.ErrNotFound
	}
	if f.netInUse[id] {
		return client.NetworkRemoveResult{}, errors.New("has active endpoints")
	}
	delete(f.networks, id)
	f.record("network rm " + id)
	return client.NetworkRemoveResult{}, nil
}

func (f *fakeEngine) ContainerCreate(_ context.Context, o client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return client.ContainerCreateResult{}, f.createErr
	}
	f.containers[o.Name] = o
	f.record("create " + o.Name)
	return client.ContainerCreateResult{ID: o.Name}, nil
}

func (f *fakeEngine) ContainerStart(_ context.Context, id string, _ client.ContainerStartOptions) (client.ContainerStartResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return client.ContainerStartResult{}, f.startErr
	}
	f.started = append(f.started, id)
	return client.ContainerStartResult{}, nil
}

func (f *fakeEngine) ContainerInspect(_ context.Context, id string, _ client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ctrInspErr != nil {
		return client.ContainerInspectResult{}, f.ctrInspErr
	}
	var res client.ContainerInspectResult
	if f.foreign[id] {
		res.Container.ID, res.Container.Config = id, &container.Config{}
		return res, nil
	}
	c, ok := f.containers[id]
	if !ok {
		return res, cerrdefs.ErrNotFound
	}
	res.Container.ID, res.Container.Config = id, c.Config
	return res, nil
}

func (f *fakeEngine) ContainerRemove(_ context.Context, id string, _ client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.containers[id]; !ok {
		return client.ContainerRemoveResult{}, cerrdefs.ErrNotFound
	}
	delete(f.containers, id)
	f.record("rm " + id)
	return client.ContainerRemoveResult{}, nil
}

func (f *fakeEngine) ContainerList(_ context.Context, o client.ContainerListOptions) (client.ContainerListResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listed = o
	var res client.ContainerListResult
	for name, c := range f.containers {
		res.Items = append(res.Items, container.Summary{Names: []string{"/" + name}, Image: c.Config.Image,
			Labels: c.Config.Labels, State: container.StateRunning})
	}
	return res, nil
}

func (f *fakeEngine) ContainerAttach(_ context.Context, _ string, _ client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
	ours, theirs := net.Pipe()
	go func() {
		hdr := make([]byte, 8)
		hdr[0] = 1 // stdout
		binary.BigEndian.PutUint32(hdr[4:], uint32(len(f.output)))
		_, _ = theirs.Write(append(hdr, f.output...))
		_ = theirs.Close()
	}()
	return client.ContainerAttachResult{HijackedResponse: client.NewHijackedResponse(ours, "")}, nil
}

func (f *fakeEngine) ContainerWait(_ context.Context, _ string, _ client.ContainerWaitOptions) client.ContainerWaitResult {
	res := make(chan container.WaitResponse, 1)
	res <- container.WaitResponse{StatusCode: int64(f.exitCode)}
	return client.ContainerWaitResult{Result: res, Error: make(chan error)}
}
