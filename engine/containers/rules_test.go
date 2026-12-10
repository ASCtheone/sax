package containers

import (
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
)

func TestResolveArgs(t *testing.T) {
	tests := []struct {
		name                   string
		imgEP, imgCmd, ep, cmd []string
		wantPath               string
		wantArgs               []string
		wantErr                bool
	}{
		{"image defaults", []string{"/ep"}, []string{"a"}, nil, nil, "/ep", []string{"a"}, false},
		{"cmd overrides image cmd", []string{"/ep"}, []string{"a"}, nil, []string{"b"}, "/ep", []string{"b"}, false},
		{"entrypoint drops image cmd", []string{"/ep"}, []string{"a"}, []string{"/x"}, nil, "/x", []string{}, false},
		{"entrypoint and cmd", nil, []string{"a"}, []string{"/x"}, []string{"y"}, "/x", []string{"y"}, false},
		{"empty entrypoint resets", []string{"/ep"}, []string{"sh"}, []string{}, nil, "sh", []string{}, false},
		{"nothing to run", nil, nil, nil, nil, "", nil, true},
	}
	for _, tt := range tests {
		path, args, err := resolveArgs(tt.imgEP, tt.imgCmd, tt.ep, tt.cmd)
		if (err != nil) != tt.wantErr {
			t.Fatalf("%s: err = %v", tt.name, err)
		}
		if tt.wantErr {
			continue
		}
		if path != tt.wantPath || strings.Join(args, " ") != strings.Join(tt.wantArgs, " ") {
			t.Errorf("%s: got %q %q, want %q %q", tt.name, path, args, tt.wantPath, tt.wantArgs)
		}
	}
}

func TestMergeEnv(t *testing.T) {
	got := mergeEnv([]string{"PATH=/bin", "A=1", "B=2"}, []string{"A=9", "C=3", "B"})
	want := "PATH=/bin A=9 B C=3"
	if strings.Join(got, " ") != want {
		t.Fatalf("mergeEnv = %q, want %q", got, want)
	}
	if got := mergeEnv(nil, nil); len(got) != 1 || !strings.HasPrefix(got[0], "PATH=") {
		t.Fatalf("default PATH missing: %q", got)
	}
}

func TestStatusText(t *testing.T) {
	now := time.Unix(10000, 0)
	tests := []struct {
		st   State
		want string
	}{
		{State{Status: container.StateCreated}, "Created"},
		{State{Status: container.StateRunning, StartedAt: now.Add(-5 * time.Second)}, "Up 5 seconds"},
		{State{Status: container.StateExited, ExitCode: 137, FinishedAt: now.Add(-3 * time.Minute)}, "Exited (137) 3 minutes ago"},
		{State{Status: container.StateDead}, "Dead"},
		{State{Status: container.StateRemoving}, "Removal In Progress"},
	}
	for _, tt := range tests {
		if got := statusText(tt.st, now); got != tt.want {
			t.Errorf("statusText(%+v) = %q, want %q", tt.st, got, tt.want)
		}
	}
}

func TestRandomName(t *testing.T) {
	taken := map[string]bool{}
	for i := 0; i < 200; i++ {
		n := randomName(func(s string) bool { return taken[s] })
		if !validName(n) || taken[n] {
			t.Fatalf("bad or reused name %q", n)
		}
		taken[n] = true
	}
}

func TestNewID(t *testing.T) {
	a, b := newID(), newID()
	if len(a) != 64 || a == b || strings.Trim(a, "0123456789abcdef") != "" {
		t.Fatalf("ids %q %q", a, b)
	}
}

func TestParseSignal(t *testing.T) {
	for in, want := range map[string]syscall.Signal{"": syscall.SIGTERM, "SIGKILL": syscall.SIGKILL, "KILL": syscall.SIGKILL, "9": syscall.SIGKILL, "hup": syscall.SIGHUP} {
		got, err := parseSignal(in, syscall.SIGTERM)
		if err != nil || got != want {
			t.Errorf("parseSignal(%q) = %v %v", in, got, err)
		}
	}
	if _, err := parseSignal("SIGNOPE", syscall.SIGTERM); err == nil {
		t.Fatal("bad signal accepted")
	}
}

func TestUnsupported(t *testing.T) {
	ok := []container.HostConfig{{}, {NetworkMode: "host"}, {NetworkMode: "none"}, {NetworkMode: "bridge"}, {NetworkMode: "default"}, {Privileged: true, AutoRemove: true}}
	for _, hc := range ok {
		if err := unsupported(&container.Config{}, &hc); err != nil {
			t.Errorf("unsupported(%+v) = %v", hc, err)
		}
	}
	port, _ := network.ParsePort("80/tcp")
	bad := []container.HostConfig{
		{Binds: []string{"/a:/b"}},
		{Mounts: []mount.Mount{{Type: mount.TypeBind}}},
		{PortBindings: network.PortMap{port: nil}},
		{NetworkMode: "container:x"},
		{RestartPolicy: container.RestartPolicy{Name: "always"}},
		{VolumesFrom: []string{"x"}},
	}
	for _, hc := range bad {
		err := unsupported(&container.Config{}, &hc)
		if err == nil || !strings.Contains(err.Error(), "sax") {
			t.Errorf("unsupported(%+v) = %v", hc, err)
		}
	}
	if err := unsupported(&container.Config{Volumes: map[string]struct{}{"/data": {}}}, &container.HostConfig{}); err == nil {
		t.Error("anonymous volumes accepted")
	}
}
