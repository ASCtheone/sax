package cmrun

import (
	"context"
	"errors"
	"io"
	"iter"
	"strings"
	"testing"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

func TestParsePublish(t *testing.T) {
	cases := []struct {
		spec, port, hostIP, hostPort string
		bad                          bool
	}{
		{spec: "80", port: "80/tcp"},
		{spec: "8080:80", port: "80/tcp", hostPort: "8080"},
		{spec: "127.0.0.1:8080:80/udp", port: "80/udp", hostIP: "127.0.0.1", hostPort: "8080"},
		{spec: "a:b:c:d", bad: true},
		{spec: "nope:1:2", bad: true},
		{spec: "x", bad: true},
	}
	for _, c := range cases {
		port, b, err := ParsePublish(c.spec)
		if (err != nil) != c.bad {
			t.Errorf("%s: err %v", c.spec, err)
			continue
		}
		if c.bad {
			continue
		}
		ip := ""
		if b.HostIP.IsValid() {
			ip = b.HostIP.String()
		}
		if port.String() != c.port || ip != c.hostIP || b.HostPort != c.hostPort {
			t.Errorf("%s: %s %s %s", c.spec, port, ip, b.HostPort)
		}
	}
}

func TestLabelMap(t *testing.T) {
	if LabelMap(nil) != nil {
		t.Fatal("nil labels")
	}
	m := LabelMap([]string{"a=1", "b", "c=x=y"})
	if m["a"] != "1" || m["b"] != "" || m["c"] != "x=y" {
		t.Fatalf("%v", m)
	}
}

func TestCreateOptions(t *testing.T) {
	o, err := CreateOptions(Spec{Image: "nginx", Name: "web", Cmd: []string{"a"}, Entrypoint: []string{},
		Env: []string{"K=V"}, Publish: []string{"8080:80", "53/udp"}, Volumes: []string{"/x:/y:ro"},
		Labels: []string{"l=1"}, Network: "net1", Runtime: "saxvm", Isolation: "vm", User: "1000", WorkDir: "/w", Restart: "on-failure:3",
		Attach: true, Interactive: true, TTY: true, Height: 40, Width: 120})
	if err != nil {
		t.Fatal(err)
	}
	c, h := o.Config, o.HostConfig
	if o.Name != "web" || c.Image != "nginx" || c.Cmd[0] != "a" || c.Entrypoint == nil || len(c.Entrypoint) != 0 ||
		c.Env[0] != "K=V" || c.Labels["l"] != "1" || c.User != "1000" || c.WorkingDir != "/w" {
		t.Fatalf("config %+v", c)
	}
	if !c.Tty || !c.OpenStdin || !c.StdinOnce || !c.AttachStdin || !c.AttachStdout || !c.AttachStderr {
		t.Fatalf("attach %+v", c)
	}
	p80 := network.MustParsePort("80/tcp")
	if _, ok := c.ExposedPorts[network.MustParsePort("53/udp")]; !ok || h.PortBindings[p80][0].HostPort != "8080" {
		t.Fatalf("ports %v %v", c.ExposedPorts, h.PortBindings)
	}
	if len(h.PortBindings) != 1 {
		t.Fatalf("an exposed-only port got a binding: %v", h.PortBindings)
	}
	if h.Runtime != "saxvm" || h.Isolation != "vm" {
		t.Fatalf("runtime %q isolation %q", h.Runtime, h.Isolation)
	}
	if h.NetworkMode != "net1" || h.Binds[0] != "/x:/y:ro" || h.ConsoleSize != [2]uint{40, 120} ||
		h.RestartPolicy != (container.RestartPolicy{Name: "on-failure", MaximumRetryCount: 3}) {
		t.Fatalf("host %+v", h)
	}
	if o, _ := CreateOptions(Spec{Image: "x"}); o.Config.Entrypoint != nil || o.Config.AttachStdout {
		t.Fatalf("defaults %+v", o.Config)
	}
}

func TestCreateOptionsErrors(t *testing.T) {
	for name, s := range map[string]Spec{
		"no image":       {},
		"bad port":       {Image: "x", Publish: []string{"a:b:c:d"}},
		"bad restart":    {Image: "x", Restart: "sometimes"},
		"retries on no":  {Image: "x", Restart: "always:2"},
		"bad retries":    {Image: "x", Restart: "on-failure:x"},
		"rm and restart": {Image: "x", Restart: "always", AutoRemove: true},
	} {
		if _, err := CreateOptions(s); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	for _, r := range []string{"no", "always", "unless-stopped", "on-failure"} {
		if _, err := CreateOptions(Spec{Image: "x", Restart: r}); err != nil {
			t.Errorf("%s: %v", r, err)
		}
	}
	if _, err := CreateOptions(Spec{Image: "x", Restart: "no", AutoRemove: true}); err != nil {
		t.Errorf("rm with restart no: %v", err)
	}
}

type fakePull struct {
	io.ReadCloser
	streamErr string
}

func (p fakePull) JSONMessages(context.Context) iter.Seq2[jsonstream.Message, error] {
	return func(yield func(jsonstream.Message, error) bool) {
		if p.streamErr != "" {
			yield(jsonstream.Message{Error: &jsonstream.Error{Message: p.streamErr}}, nil)
		}
	}
}
func (fakePull) Wait(context.Context) error { return nil }

type fakeImages struct {
	have      bool
	inspErr   error
	pullErr   error
	streamErr string
	pulls     []client.ImagePullOptions
}

func (f *fakeImages) ImageInspect(context.Context, string, ...client.ImageInspectOption) (client.ImageInspectResult, error) {
	if f.inspErr != nil {
		return client.ImageInspectResult{}, f.inspErr
	}
	if !f.have {
		return client.ImageInspectResult{}, cerrdefs.ErrNotFound
	}
	return client.ImageInspectResult{}, nil
}

func (f *fakeImages) ImagePull(_ context.Context, _ string, o client.ImagePullOptions) (client.ImagePullResponse, error) {
	f.pulls = append(f.pulls, o)
	if f.pullErr != nil {
		return nil, f.pullErr
	}
	return fakePull{io.NopCloser(strings.NewReader("")), f.streamErr}, nil
}

func TestEnsureImage(t *testing.T) {
	ctx := context.Background()
	auth := func(string) (string, error) { return "AUTH", nil }
	f := &fakeImages{have: true}
	if pulled, err := EnsureImage(ctx, f, "x", "", auth); pulled || err != nil || len(f.pulls) != 0 {
		t.Fatalf("present: %v %v", pulled, err)
	}
	f = &fakeImages{}
	if pulled, err := EnsureImage(ctx, f, "x", "missing", auth); !pulled || err != nil || f.pulls[0].RegistryAuth != "AUTH" {
		t.Fatalf("missing: %v %v %+v", pulled, err, f.pulls)
	}
	f = &fakeImages{have: true}
	if pulled, err := EnsureImage(ctx, f, "x", "always", nil); !pulled || err != nil || f.pulls[0].RegistryAuth != "" {
		t.Fatalf("always: %v %v", pulled, err)
	}
	if pulled, err := EnsureImage(ctx, &fakeImages{}, "x", "never", nil); pulled || err != nil {
		t.Fatalf("never: %v %v", pulled, err)
	}
	if _, err := EnsureImage(ctx, &fakeImages{}, "x", "sometimes", nil); err == nil {
		t.Fatal("bad policy: want error")
	}
	if _, err := EnsureImage(ctx, &fakeImages{inspErr: errors.New("down")}, "x", "", nil); err == nil {
		t.Fatal("inspect error: want error")
	}
}

func TestEnsureImageAuthErrors(t *testing.T) {
	ctx := context.Background()
	bad := func(string) (string, error) { return "", errors.New("helper gone") }
	f := &fakeImages{}
	if _, err := EnsureImage(ctx, f, "x", "", bad); err != nil || f.pulls[0].RegistryAuth != "" {
		t.Fatalf("public image with a broken login: %v", err)
	}
	f = &fakeImages{streamErr: "401 Unauthorized"}
	_, err := EnsureImage(ctx, f, "x", "", bad)
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "helper gone") {
		t.Fatalf("private image with a broken login: %v", err)
	}
	if _, err := EnsureImage(ctx, &fakeImages{pullErr: errors.New("refused")}, "x", "", nil); err == nil ||
		!strings.Contains(err.Error(), "refused") {
		t.Fatalf("pull error: %v", err)
	}
}
