package agent

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// apiVersion is the Docker API version the agent speaks (the engine's
// minimum).
const apiVersion = "v1.44"

// ManagedLabel marks the containers and volumes the agent makes.
const ManagedLabel = "k.sax.dev/managed"

// dockerEngine is the sax engine through its Docker API on a unix socket.
type dockerEngine struct {
	http *http.Client
	dial func(ctx context.Context) (net.Conn, error)
	// helperImage is for containers that never run (default PauseImage)
	helperImage string
	// pullStall: a pull without progress for this long is given up
	// (default defaultPullStall)
	pullStall time.Duration
}

// NewDockerEngine is the engine listening on unix socket path; it makes
// the containers that never run, to fill volumes, from helperImage
// (default PauseImage).
func NewDockerEngine(path, helperImage string) Engine {
	if helperImage == "" {
		helperImage = PauseImage
	}
	dial := func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) }}
	return &dockerEngine{http: &http.Client{Transport: tr}, dial: dial, helperImage: helperImage}
}

// apiError is the engine's {"message": ...} error.
type apiError struct {
	Status  int
	Message string `json:"message"`
}

func (e *apiError) Error() string { return fmt.Sprintf("engine: %s (%d)", e.Message, e.Status) }

// call sends a request and decodes a JSON answer into out (if not nil).
func (d *dockerEngine) call(ctx context.Context, method, path string, q url.Values, body any, out any) error {
	resp, err := d.do(ctx, method, path, q, body, "application/json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (d *dockerEngine) do(ctx context.Context, method, path string, q url.Values, body any, contentType string) (*http.Response, error) {
	var r io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		r = bytes.NewReader(b)
	case io.Reader:
		r = b
	default:
		data, err := json.Marshal(b)
		if err != nil {
			return nil, err
		}
		r = bytes.NewReader(data)
	}
	u := "http://engine/" + apiVersion + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, r)
	if err != nil {
		return nil, err
	}
	if r != nil {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := d.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("engine: %w", err)
	}
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotModified {
		defer resp.Body.Close()
		e := &apiError{Status: resp.StatusCode}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if json.Unmarshal(b, e) != nil || e.Message == "" {
			e.Message = strings.TrimSpace(string(b))
		}
		if resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, e.Message)
		}
		return nil, e
	}
	return resp, nil
}

func (d *dockerEngine) Info(ctx context.Context) (EngineInfo, error) {
	var v struct {
		ServerVersion, OperatingSystem, OSType, KernelVersion, Architecture string
		NCPU                                                                int64
		MemTotal                                                            int64
		Runtimes                                                            map[string]struct {
			Type string `json:"runtimeType"`
		}
	}
	if err := d.call(ctx, http.MethodGet, "/info", nil, nil, &v); err != nil {
		return EngineInfo{}, err
	}
	info := EngineInfo{Version: v.ServerVersion, OS: v.OSType, OSImage: v.OperatingSystem, Kernel: v.KernelVersion,
		Arch: v.Architecture, CPUs: v.NCPU, Memory: v.MemTotal}
	for _, rt := range v.Runtimes {
		info.VM = info.VM || vmShim(rt.Type)
	}
	return info, nil
}

// vmShim is whether a containerd shim runs each container in a micro-VM:
// sax's saxvm, or Kata Containers'.
func vmShim(shim string) bool {
	return strings.HasPrefix(shim, "io.containerd.saxvm") || strings.HasPrefix(shim, "io.containerd.kata")
}

// splitImage is an image reference's name and tag (or digest).
func splitImage(image string) (name, tag string) {
	if i := strings.Index(image, "@"); i >= 0 {
		return image[:i], image[i+1:]
	}
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		return image[:i], image[i+1:]
	}
	return image, "latest"
}

// Pull fetches image, reading the progress stream to its end: an error
// can come in it, after a 200.
func (d *dockerEngine) Pull(ctx context.Context, image string) error {
	// A download that stalls would hold every later pull on the node (the
	// agent pulls one at a time): one that makes no progress for
	// pullStall is given up, to be retried, as containerd's
	// image_pull_progress_timeout does.
	stall := d.pullStall
	if stall == 0 {
		stall = defaultPullStall
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := time.AfterFunc(stall, func() { cancel(errPullStalled) })
	defer timer.Stop()
	name, tag := splitImage(image)
	resp, err := d.do(ctx, http.MethodPost, "/images/create", url.Values{"fromImage": {name}, "tag": {tag}}, nil, "")
	if err != nil {
		return pullError(ctx, image, stall, err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(nil, 1<<20)
	seen := map[string]string{} // each layer's last status and offset
	for sc.Scan() {
		var msg struct {
			Error    string `json:"error"`
			Status   string `json:"status"`
			ID       string `json:"id"`
			Progress struct {
				Current int64 `json:"current"`
			} `json:"progressDetail"`
		}
		if json.Unmarshal(sc.Bytes(), &msg) != nil {
			continue
		}
		if msg.Error != "" {
			return fmt.Errorf("pull %s: %s", image, msg.Error)
		}
		// the engine repeats a stalled layer's offset: that isn't progress
		if at := fmt.Sprintf("%s %d", msg.Status, msg.Progress.Current); seen[msg.ID] != at {
			seen[msg.ID] = at
			timer.Reset(stall)
		}
	}
	return pullError(ctx, image, stall, sc.Err())
}

// defaultPullStall is how long a pull may make no progress.
const defaultPullStall = 5 * time.Minute

var errPullStalled = errors.New("no progress")

// pullError is err, said as a stall if the pull was given up for one.
func pullError(ctx context.Context, image string, stall time.Duration, err error) error {
	if err != nil && errors.Is(context.Cause(ctx), errPullStalled) {
		return fmt.Errorf("pull %s: no progress for %s", image, stall)
	}
	return err
}

func (d *dockerEngine) HasImage(ctx context.Context, image string) (bool, error) {
	err := d.call(ctx, http.MethodGet, "/images/"+url.PathEscape(image)+"/json", nil, nil, nil)
	if isNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

func (d *dockerEngine) Create(ctx context.Context, name string, s ContainerSpec) (string, error) {
	ports, bindings := map[string]struct{}{}, map[string][]map[string]string{}
	for _, p := range s.Ports {
		k := fmt.Sprintf("%d/%s", p.ContainerPort, strings.ToLower(p.Protocol))
		ports[k] = struct{}{}
		bindings[k] = append(bindings[k], map[string]string{"HostIp": p.HostIP, "HostPort": strconv.Itoa(int(p.HostPort))})
	}
	body := map[string]any{
		"Image": s.Image, "Entrypoint": s.Entrypoint, "Cmd": s.Cmd, "Env": s.Env, "WorkingDir": s.WorkingDir,
		"User": s.User, "Labels": s.Labels, "Hostname": s.Hostname, "Domainname": s.Domainname, "ExposedPorts": ports, "Tty": s.Tty,
		"OpenStdin": s.Stdin, "StdinOnce": s.StdinOnce, "AttachStdin": false,
		"HostConfig": map[string]any{
			"NetworkMode": s.NetworkMode, "IpcMode": s.IpcMode, "Binds": s.Binds, "Tmpfs": s.Tmpfs,
			"PortBindings": bindings, "NanoCpus": s.NanoCPUs, "CpuShares": s.CPUShares, "Memory": s.Memory, "MemorySwap": s.MemorySwap, "Privileged": s.Privileged,
			"ReadonlyRootfs": s.ReadOnly, "Isolation": s.Isolation, "Sysctls": s.Sysctls, "SecurityOpt": s.SecurityOpt, "GroupAdd": s.GroupAdd,
		},
	}
	var out struct{ ID string }
	if err := d.call(ctx, http.MethodPost, "/containers/create", url.Values{"name": {name}}, body, &out); err != nil {
		return "", err
	}
	return out.ID, nil
}

func (d *dockerEngine) Update(ctx context.Context, id string, r Resources) error {
	body := map[string]any{"NanoCpus": r.NanoCPUs, "CpuShares": r.CPUShares, "Memory": r.Memory, "MemorySwap": r.MemorySwap}
	return d.call(ctx, http.MethodPost, "/containers/"+id+"/update", nil, body, nil)
}

func (d *dockerEngine) Start(ctx context.Context, id string) error {
	return d.call(ctx, http.MethodPost, "/containers/"+id+"/start", nil, nil, nil)
}

func (d *dockerEngine) Stop(ctx context.Context, id string, grace time.Duration) error {
	q := url.Values{"t": {strconv.Itoa(int(grace.Seconds()))}}
	return d.call(ctx, http.MethodPost, "/containers/"+id+"/stop", q, nil, nil)
}

func (d *dockerEngine) Remove(ctx context.Context, id string) error {
	return d.call(ctx, http.MethodDelete, "/containers/"+id, url.Values{"force": {"1"}, "v": {"1"}}, nil, nil)
}

// inspected is the part of GET /containers/{id}/json the agent reads.
type inspected struct {
	ID, Name, Image string
	Config          struct{ Labels map[string]string }
	State           struct {
		Status                string
		Running, OOMKilled    bool
		ExitCode              int
		Error                 string
		StartedAt, FinishedAt string
	}
	NetworkSettings struct {
		Networks map[string]struct{ IPAddress string }
	}
}

func (in *inspected) state() ContainerState {
	st := ContainerState{ID: in.ID, Name: strings.TrimPrefix(in.Name, "/"), ImageID: in.Image, Labels: in.Config.Labels,
		Running: in.State.Running, Created: in.State.Status == "created", ExitCode: in.State.ExitCode,
		OOMKilled: in.State.OOMKilled, Error: in.State.Error}
	st.StartedAt, _ = time.Parse(time.RFC3339Nano, in.State.StartedAt)
	st.FinishedAt, _ = time.Parse(time.RFC3339Nano, in.State.FinishedAt)
	for _, n := range in.NetworkSettings.Networks {
		if n.IPAddress != "" {
			st.IP = n.IPAddress
			break
		}
	}
	return st
}

func (d *dockerEngine) Inspect(ctx context.Context, id string) (ContainerState, error) {
	var in inspected
	if err := d.call(ctx, http.MethodGet, "/containers/"+id+"/json", nil, nil, &in); err != nil {
		return ContainerState{}, err
	}
	return in.state(), nil
}

func (d *dockerEngine) List(ctx context.Context) ([]ContainerState, error) {
	filters, _ := json.Marshal(map[string][]string{"label": {ManagedLabel + "=true"}})
	var list []struct{ ID string }
	if err := d.call(ctx, http.MethodGet, "/containers/json", url.Values{"all": {"1"}, "filters": {string(filters)}}, nil, &list); err != nil {
		return nil, err
	}
	var out []ContainerState
	for _, c := range list {
		st, err := d.Inspect(ctx, c.ID)
		if isNotFound(err) {
			continue // gone meanwhile
		}
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

// Exec runs cmd detached and waits for it to finish.
func (d *dockerEngine) Exec(ctx context.Context, id string, cmd []string) (int, error) {
	var ex struct{ ID string }
	if err := d.call(ctx, http.MethodPost, "/containers/"+id+"/exec", nil, map[string]any{"Cmd": cmd}, &ex); err != nil {
		return -1, err
	}
	if err := d.call(ctx, http.MethodPost, "/exec/"+ex.ID+"/start", nil, map[string]any{"Detach": true}, nil); err != nil {
		return -1, err
	}
	for {
		var st struct {
			Running  bool
			ExitCode int
		}
		if err := d.call(ctx, http.MethodGet, "/exec/"+ex.ID+"/json", nil, nil, &st); err != nil {
			return -1, err
		}
		if !st.Running {
			return st.ExitCode, nil
		}
		select {
		case <-ctx.Done():
			return -1, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (d *dockerEngine) CreateVolume(ctx context.Context, name string, labels map[string]string) error {
	return d.call(ctx, http.MethodPost, "/volumes/create", nil, map[string]any{"Name": name, "Labels": labels}, nil)
}

// FillVolume replaces the volume's files with the tar's, through the sax
// engine's volume import; an engine before it (v1.19) gets them copied in
// through a helper container, which leaves files the tar no longer has.
func (d *dockerEngine) FillVolume(ctx context.Context, name string, tar []byte) error {
	resp, err := d.do(ctx, http.MethodPut, "/sax/volumes/"+url.PathEscape(name)+"/import", url.Values{"replace": {"1"}}, tar, "application/x-tar")
	if isNotFound(err) {
		return d.copyIntoVolume(ctx, name, tar)
	}
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// OpenVolume opens a new volume's top directory to every user (0777), as
// Kubernetes makes an emptyDir, so that a container running as a user of
// its own can write there (Argo CD's copy its binary into one). It goes
// through the engine's import without replace, which refuses a volume
// that has files: one a pod already wrote to is left as it is (when the
// agent restarts), as is any volume on an engine without the import.
func (d *dockerEngine) OpenVolume(ctx context.Context, name string) error {
	resp, err := d.do(ctx, http.MethodPut, "/sax/volumes/"+url.PathEscape(name)+"/import", nil, openDirTar, "application/x-tar")
	var apiErr *apiError
	switch {
	case err == nil:
		resp.Body.Close()
		return nil
	case isNotFound(err), errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict:
		return nil
	}
	return fmt.Errorf("open volume %s: %w", name, err)
}

// openDirTar is a tar of one entry: its top directory, mode 0777.
var openDirTar = func() []byte {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "./", Mode: 0o777, ModTime: time.Unix(0, 0)})
	_ = tw.Close()
	return buf.Bytes()
}()

// copyIntoVolume extracts tar into the volume, through a container that
// mounts it and is never started.
func (d *dockerEngine) copyIntoVolume(ctx context.Context, name string, tar []byte) error {
	if have, err := d.HasImage(ctx, d.helperImage); err != nil {
		return err
	} else if !have {
		if err := d.Pull(ctx, d.helperImage); err != nil {
			return err
		}
	}
	id, err := d.Create(ctx, "k8s-fill-"+name, ContainerSpec{Image: d.helperImage, Binds: []string{name + ":/volume"}})
	if err != nil {
		return fmt.Errorf("fill volume %s: %w", name, err)
	}
	defer func() { _ = d.Remove(context.WithoutCancel(ctx), id) }()
	resp, err := d.do(ctx, http.MethodPut, "/containers/"+id+"/archive", url.Values{"path": {"/volume"}}, tar, "application/x-tar")
	if err != nil {
		return fmt.Errorf("fill volume %s: %w", name, err)
	}
	resp.Body.Close()
	return nil
}

func (d *dockerEngine) RemoveVolume(ctx context.Context, name string) error {
	err := d.call(ctx, http.MethodDelete, "/volumes/"+url.PathEscape(name), url.Values{"force": {"1"}}, nil, nil)
	if isNotFound(err) {
		return nil
	}
	return err
}

func (d *dockerEngine) VolumePath(ctx context.Context, name string) (string, error) {
	var out struct{ Mountpoint string }
	if err := d.call(ctx, http.MethodGet, "/volumes/"+url.PathEscape(name), nil, nil, &out); err != nil {
		return "", err
	}
	if out.Mountpoint == "" {
		return "", fmt.Errorf("volume %s has no mountpoint", name)
	}
	return out.Mountpoint, nil
}

func (d *dockerEngine) RemovePodVolumes(ctx context.Context, uid string) error {
	filters, _ := json.Marshal(map[string][]string{"label": {PodUIDLabel + "=" + uid}})
	var out struct{ Volumes []struct{ Name string } }
	if err := d.call(ctx, http.MethodGet, "/volumes", url.Values{"filters": {string(filters)}}, nil, &out); err != nil {
		return err
	}
	for _, v := range out.Volumes {
		if err := d.RemoveVolume(ctx, v.Name); err != nil {
			return err
		}
	}
	return nil
}

func isNotFound(err error) bool { return errors.Is(err, ErrNotFound) }

func errorsIs(err, target error) bool { return errors.Is(err, target) }

func bytesReader(b []byte) io.Reader { return bytes.NewReader(b) }
