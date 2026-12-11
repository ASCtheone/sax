package containers

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
)

func TestApplyChanges(t *testing.T) {
	base := container.Config{
		Env:        []string{"PATH=/usr/bin", "A=1"},
		Cmd:        []string{"sh"},
		WorkingDir: "/srv",
		Labels:     map[string]string{"keep": "1"},
	}
	p80, _ := network.ParsePort("80/tcp")
	p53, _ := network.ParsePort("53/udp")
	p8000, _ := network.ParsePort("8000/tcp")
	p8001, _ := network.ParsePort("8001/tcp")
	tests := []struct {
		name    string
		changes []string
		check   func(t *testing.T, c container.Config)
		wantErr string
	}{
		{name: "none", check: func(t *testing.T, c container.Config) {
			if !reflect.DeepEqual(c, base) {
				t.Errorf("got %+v", c)
			}
		}},
		{name: "env replaces and appends, expanded from the previous env", changes: []string{"ENV A=2 B=$A-x", "ENV C 3"}, check: func(t *testing.T, c container.Config) {
			want := []string{"PATH=/usr/bin", "A=2", "B=1-x", "C=3"}
			if !reflect.DeepEqual(c.Env, want) {
				t.Errorf("env %v", c.Env)
			}
		}},
		{name: "cmd shell form", changes: []string{"CMD echo hi"}, check: func(t *testing.T, c container.Config) {
			if !reflect.DeepEqual(c.Cmd, []string{"/bin/sh", "-c", "echo hi"}) {
				t.Errorf("cmd %q", c.Cmd)
			}
		}},
		{name: "entrypoint clears cmd", changes: []string{`ENTRYPOINT ["/app"]`}, check: func(t *testing.T, c container.Config) {
			if !reflect.DeepEqual(c.Entrypoint, []string{"/app"}) || c.Cmd != nil {
				t.Errorf("ep %q cmd %q", c.Entrypoint, c.Cmd)
			}
		}},
		{name: "cmd then entrypoint keeps cmd", changes: []string{`CMD ["-v"]`, `ENTRYPOINT ["/app"]`}, check: func(t *testing.T, c container.Config) {
			if !reflect.DeepEqual(c.Cmd, []string{"-v"}) {
				t.Errorf("cmd %q", c.Cmd)
			}
		}},
		{name: "shell form uses the config's shell", changes: []string{"ENTRYPOINT run"}, check: func(t *testing.T, c container.Config) {
			if !reflect.DeepEqual(c.Entrypoint, []string{"/bin/sh", "-c", "run"}) {
				t.Errorf("ep %q", c.Entrypoint)
			}
		}},
		{name: "expose with ranges and env", changes: []string{"ENV P=53/udp", "EXPOSE 80 $P 8000-8001"}, check: func(t *testing.T, c container.Config) {
			want := network.PortSet{p80: {}, p53: {}, p8000: {}, p8001: {}}
			if !reflect.DeepEqual(c.ExposedPorts, want) {
				t.Errorf("ports %v", c.ExposedPorts)
			}
		}},
		{name: "label, user, volume, stopsignal, onbuild", changes: []string{"LABEL a=b", "USER app", `VOLUME ["/data"]`, "STOPSIGNAL SIGINT", "ONBUILD RUN make"},
			check: func(t *testing.T, c container.Config) {
				if c.Labels["a"] != "b" || c.Labels["keep"] != "1" || c.User != "app" || c.StopSignal != "SIGINT" {
					t.Errorf("got %+v", c)
				}
				if _, ok := c.Volumes["/data"]; !ok || !reflect.DeepEqual(c.OnBuild, []string{"RUN make"}) {
					t.Errorf("volumes %v onbuild %v", c.Volumes, c.OnBuild)
				}
			}},
		{name: "workdir relative joins", changes: []string{"WORKDIR app", "WORKDIR ../x"}, check: func(t *testing.T, c container.Config) {
			if c.WorkingDir != "/srv/x" {
				t.Errorf("workdir %q", c.WorkingDir)
			}
		}},
		{name: "healthcheck", changes: []string{"HEALTHCHECK --interval=5s CMD true"}, check: func(t *testing.T, c container.Config) {
			h := c.Healthcheck
			if h == nil || h.Interval != 5*time.Second || !reflect.DeepEqual(h.Test, []string{"CMD-SHELL", "true"}) {
				t.Errorf("health %+v", h)
			}
		}},
		{name: "RUN refused", changes: []string{"RUN make"}, wantErr: "RUN is not a valid change command"},
		{name: "unknown instruction", changes: []string{"FOO bar"}, wantErr: "FOO is not a valid change command"},
		{name: "bad signal", changes: []string{"STOPSIGNAL SIGNOPE"}, wantErr: "signal"},
		{name: "bad port", changes: []string{"EXPOSE 99999"}, wantErr: "port"},
		{name: "empty volume", changes: []string{`VOLUME [""]`}, wantErr: "VOLUME specified can not be an empty string"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := cloneConfig(base)
			got, err := applyChanges(in, tt.changes)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(in, base) {
				t.Errorf("input mutated: %+v", in)
			}
			tt.check(t, got)
		})
	}
}

func TestMergeCommitConfig(t *testing.T) {
	p80, _ := network.ParsePort("80/tcp")
	p443, _ := network.ParsePort("443/tcp")
	ctr := container.Config{
		User: "root", Env: []string{"A=1", "B=2"}, Cmd: []string{"sh"}, Entrypoint: []string{"/ep"},
		ExposedPorts: network.PortSet{p80: {}}, Labels: map[string]string{"x": "1"}, WorkingDir: "/w",
		Volumes: map[string]struct{}{"/v": {}}, StopSignal: "SIGTERM",
		Healthcheck: &container.HealthConfig{Test: []string{"CMD", "true"}, Interval: time.Second, Retries: 3},
	}
	user := container.Config{Env: []string{"A=9"}, ExposedPorts: network.PortSet{p443: {}}, Labels: map[string]string{"x": "2"},
		Healthcheck: &container.HealthConfig{Interval: 2 * time.Second}}
	got := mergeCommitConfig(user, ctr)
	if got.User != "root" || got.WorkingDir != "/w" || got.StopSignal != "SIGTERM" {
		t.Errorf("scalars %+v", got)
	}
	if !reflect.DeepEqual(got.Env, []string{"A=9", "B=2"}) {
		t.Errorf("env %v", got.Env)
	}
	if !reflect.DeepEqual(got.ExposedPorts, network.PortSet{p80: {}, p443: {}}) {
		t.Errorf("ports %v", got.ExposedPorts)
	}
	if got.Labels["x"] != "2" || !reflect.DeepEqual(got.Cmd, []string{"sh"}) || !reflect.DeepEqual(got.Entrypoint, []string{"/ep"}) {
		t.Errorf("got %+v", got)
	}
	if h := got.Healthcheck; h.Interval != 2*time.Second || h.Retries != 3 || len(h.Test) != 2 {
		t.Errorf("health %+v", h)
	}
	if _, ok := got.Volumes["/v"]; !ok {
		t.Errorf("volumes %v", got.Volumes)
	}
	if len(user.Env) != 1 || len(user.ExposedPorts) != 1 || user.Healthcheck.Retries != 0 {
		t.Errorf("user config mutated: %+v", user)
	}
	if ctr.Healthcheck.Interval != time.Second {
		t.Errorf("container config mutated")
	}
}
