package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeMachine struct {
	down  error
	fail  string // a command that fails
	stdin []byte
	runs  [][]string
}

func (f *fakeMachine) Running(context.Context, string) error { return f.down }

func (f *fakeMachine) Run(_ context.Context, name string, stdin io.Reader, argv ...string) ([]byte, error) {
	f.runs = append(f.runs, append([]string{name}, argv...))
	if stdin != nil {
		f.stdin, _ = io.ReadAll(stdin)
	}
	if f.fail != "" && strings.Contains(strings.Join(argv, " "), f.fail) {
		return []byte("it broke"), errors.New("exit status 1")
	}
	return []byte("joined https://k.example.com:6443 as node mac-1\n"), nil
}

func TestMachineJoin(t *testing.T) {
	e, out, errOut := testEnv(t, "sxk")
	h := newFakeHost(t, "192.0.2.9", nil)
	e.Host, e.MacHost = h.Host, true
	bin := filepath.Join(t.TempDir(), "sax-k-linux-arm64")
	if err := os.WriteFile(bin, []byte("ELF"), 0o755); err != nil {
		t.Fatal(err)
	}
	e.Getenv = func(k string) string { return map[string]string{LinuxBinaryEnv: bin}[k] }
	m := &fakeMachine{}
	e.Machine = m
	tok := "abcdef.0123456789abcdef"
	args := []string{"join", "https://k.example.com:6443", "--token", tok, "--ca-cert-hash", "sha256:00", "--agent-args", "--labels=os=mac"}
	if code := Run(context.Background(), args, e); code != 0 {
		t.Fatalf("join: %d %s", code, errOut.String())
	}
	if string(m.stdin) != "ELF" || len(m.runs) != 2 || m.runs[0][0] != DefaultMachine || !strings.Contains(strings.Join(m.runs[0], " "), "cat > "+machineBinary+".new") {
		t.Fatalf("copy %q %v", m.stdin, m.runs)
	}
	want := "default env " + ServiceDirEnv + "=" + machineServiceDir + " " + machineBinary + " join https://k.example.com:6443 --token " + tok +
		" --ca-cert-hash sha256:00 --node-name machine-1 --behind-nat --agent-args --labels=os=mac"
	if got := strings.Join(m.runs[1], " "); got != want {
		t.Fatalf("join in the machine:\n%s\nwant\n%s", got, want)
	}
	if !strings.Contains(out.String(), "joined https://k.example.com:6443 as node mac-1") || !strings.Contains(out.String(), "behind NAT") {
		t.Fatalf("out %q", out.String())
	}
	for _, tc := range []struct {
		name string
		args []string
		m    *fakeMachine
		env  map[string]string
		code int
		msg  string
	}{
		{"no token", []string{"join", "https://k.example.com:6443"}, &fakeMachine{}, nil, 2, "--token"},
		{"control plane", append(args, "--control-plane"), &fakeMachine{}, nil, 2, "not a control-plane server"},
		{"bad token", []string{"join", "https://k.example.com:6443", "--token", "x", "--ca-cert-hash", "sha256:00"}, &fakeMachine{}, nil, 2, ""},
		{"shell", append(args, "--node-name", "a;b"), &fakeMachine{}, nil, 2, "shell characters"},
		{"down", args, &fakeMachine{down: errors.New("sax machine default isn't running")}, nil, 1, "isn't running"},
		{"copy fails", args, &fakeMachine{fail: "cat >"}, nil, 1, "put sax-k in machine default"},
		{"join fails", args, &fakeMachine{fail: " join "}, nil, 1, "it broke"},
		{"no binary", args, &fakeMachine{}, map[string]string{}, 1, "reinstall the k module"},
	} {
		e2, _, errOut2 := testEnv(t, "sxk")
		e2.Host, e2.MacHost, e2.Machine = h.Host, true, tc.m
		env := tc.env
		if env == nil {
			env = map[string]string{LinuxBinaryEnv: bin}
		}
		e2.Getenv = func(k string) string { return env[k] }
		if code := Run(context.Background(), tc.args, e2); code != tc.code || !strings.Contains(errOut2.String(), tc.msg) {
			t.Errorf("%s: %d %q", tc.name, code, errOut2.String())
		}
	}
}

func TestLinuxBinaryBesideOrShared(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	exe := filepath.Join(root, "libexec", "sax-k")
	shared := filepath.Join(root, "share", "sax", "k", linuxBinaryName)
	for _, p := range []string{exe, shared} {
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte("x"), 0o755)
	}
	e, _, _ := testEnv(t, "sxk")
	e.Host = &Host{Executable: exe}
	if p, err := linuxBinary(e); err != nil || filepath.Clean(p) != shared {
		t.Fatalf("shared: %q %v", p, err)
	}
	beside := filepath.Join(root, "libexec", linuxBinaryName)
	_ = os.WriteFile(beside, []byte("x"), 0o755)
	if p, err := linuxBinary(e); err != nil || p != beside {
		t.Fatalf("beside: %q %v", p, err)
	}
}

func TestInstallInMachine(t *testing.T) {
	dir := t.TempDir()
	h := (&Host{Executable: machineBinary}).InMachine(filepath.Join(dir, "services"), filepath.Join(dir, "etc"))
	if s := h.UnitState(context.Background(), agentUnit); s != "inactive" {
		t.Fatalf("before: %s", s)
	}
	if err := h.install(context.Background(), agentUnit, "agent", agentDescription, []string{"--node-name", "mac-1", "--behind-nat"}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "services", agentUnit+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var spec struct{ Argv []string }
	if err := json.Unmarshal(b, &spec); err != nil || strings.Join(spec.Argv, " ") != machineBinary+" k agent --node-name mac-1 --behind-nat" {
		t.Fatalf("service %s %v", b, err)
	}
	if !h.installed(agentUnit) || h.UnitState(context.Background(), agentUnit) != "active" {
		t.Fatal("not installed")
	}
	if (&Host{}).InMachine("x", "").EtcDir != machineEtcDir {
		t.Fatal("default etc dir")
	}
}

func TestJoinBehindNATNotControlPlane(t *testing.T) {
	e, _, errOut := testEnv(t, "sxk")
	e.Host = newFakeHost(t, "192.0.2.9", nil).Host
	args := []string{"join", "https://k.example.com:6443", "--token", "abcdef.0123456789abcdef", "--ca-cert-hash", "sha256:00", "--control-plane", "--behind-nat"}
	if code := Run(context.Background(), args, e); code != 2 || !strings.Contains(errOut.String(), "behind NAT") {
		t.Fatalf("%d %q", code, errOut.String())
	}
}
