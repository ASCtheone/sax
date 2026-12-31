//go:build linux

package agent

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asc/sax/engine/saxvm/proto"
)

// runReq runs req through a process on one end of a pipe and returns what
// the host side saw: stdout, stderr, the exit code and any error text.
type result struct {
	stdout, stderr, errText string
	exit                    int32
	pid                     int32
}

func runReq(t *testing.T, req proto.Request, input func(net.Conn)) result {
	t.Helper()
	return runProc(t, &process{}, req, input)
}

func runWith(t *testing.T, p *process, req proto.Request) result {
	t.Helper()
	return runProc(t, p, req, nil)
}

func runProc(t *testing.T, p *process, req proto.Request, input func(net.Conn)) result {
	t.Helper()
	host, guest := net.Pipe()
	defer host.Close()
	p.conn = guest
	go func() { p.run(req); guest.Close() }()
	var r result
	r.exit = -1
	deadline := time.Now().Add(10 * time.Second)
	_ = host.SetDeadline(deadline)
	for {
		typ, b, err := proto.ReadFrame(host)
		if err != nil {
			return r
		}
		switch typ {
		case proto.TypeOK:
			r.pid, _ = proto.Code(b)
			if input != nil {
				go input(host)
			}
		case proto.TypeStdout:
			r.stdout += string(b)
		case proto.TypeStderr:
			r.stderr += string(b)
		case proto.TypeError:
			r.errText = string(b)
			return r
		case proto.TypeExit:
			r.exit, _, _ = proto.Exit(b)
			return r
		}
	}
}

func TestRunPipes(t *testing.T) {
	r := runReq(t, proto.Request{Args: []string{"sh", "-c", "echo out; echo err >&2; exit 7"}}, nil)
	if r.stdout != "out\n" || r.stderr != "err\n" || r.exit != 7 || r.pid <= 0 {
		t.Fatalf("%+v", r)
	}
}

func TestRunStdin(t *testing.T) {
	r := runReq(t, proto.Request{Args: []string{"cat"}}, func(c net.Conn) {
		_ = proto.WriteFrame(c, proto.TypeStdin, []byte("hello"))
		_ = proto.WriteFrame(c, proto.TypeStdin, nil)
	})
	if r.stdout != "hello" || r.exit != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestRunTTY(t *testing.T) {
	r := runReq(t, proto.Request{Args: []string{"sh", "-c", "test -t 0 && stty size"}, TTY: true, Size: proto.Size{Rows: 33, Cols: 101}}, nil)
	if !strings.Contains(r.stdout, "33 101") || r.exit != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestRunSignal(t *testing.T) {
	r := runReq(t, proto.Request{Args: []string{"sleep", "30"}}, func(c net.Conn) {
		_ = proto.WriteCode(c, proto.TypeSignal, 15)
	})
	if r.exit != 128+15 {
		t.Fatalf("%+v", r)
	}
}

func TestRunEnvAndCwd(t *testing.T) {
	dir := t.TempDir()
	r := runReq(t, proto.Request{Args: []string{"sh", "-c", "echo $A; pwd"}, Env: []string{"A=1"}, Cwd: dir}, nil)
	if r.stdout != "1\n"+dir+"\n" {
		t.Fatalf("%+v", r)
	}
}

// A child left holding stdout must not keep the exit from being reported.
func TestRunBackgroundChildHoldsPipe(t *testing.T) {
	start := time.Now()
	r := runReq(t, proto.Request{Args: []string{"sh", "-c", "sleep 30 & echo up"}}, nil)
	if r.stdout != "up\n" || r.exit != 0 {
		t.Fatalf("%+v", r)
	}
	if d := time.Since(start); d > drainTimeout+3*time.Second {
		t.Fatalf("exit reported after %v", d)
	}
}

func TestRunNotFound(t *testing.T) {
	if r := runReq(t, proto.Request{Args: []string{"no-such-command"}}, nil); !strings.Contains(r.errText, "not found") {
		t.Fatalf("%+v", r)
	}
	if r := runReq(t, proto.Request{}, nil); r.errText == "" {
		t.Fatalf("empty args accepted: %+v", r)
	}
}

func TestLookPathInRoot(t *testing.T) {
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "bin"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "bin", "busybox"), []byte("x"), 0o755)
	// an absolute link, as Alpine has: it must resolve inside root
	_ = os.Symlink("/bin/busybox", filepath.Join(root, "bin", "sh"))
	_ = os.WriteFile(filepath.Join(root, "bin", "data"), []byte("x"), 0o644)
	if p, err := lookPath(root, "sh", "/usr/bin:/bin"); err != nil || p != "/bin/sh" {
		t.Fatalf("sh: %q %v", p, err)
	}
	if _, err := lookPath(root, "data", "/bin"); err == nil {
		t.Fatal("non-executable found")
	}
	if p, err := lookPath(root, "/bin/sh", ""); err != nil || p != "/bin/sh" {
		t.Fatalf("absolute: %q %v", p, err)
	}
	if _, err := lookPath(root, "/bin/none", ""); err == nil {
		t.Fatal("missing absolute path found")
	}
	if p, _ := lookPath(root, "./run", ""); p != "./run" {
		t.Fatalf("relative: %q", p)
	}
	if _, err := lookPath(root, "sh", "relative:"); err == nil {
		t.Fatal("relative PATH entries searched")
	}
}

func TestAdmit(t *testing.T) {
	a := &agent{root: "/r"}
	if _, err := a.admit("", "init"); err == nil {
		t.Fatal("process admitted before setup")
	}
	a.ready, a.lastCap = true, 40
	if ad, err := a.admit("", "init"); err != nil || ad.root != "/r" || ad.lastCap != 40 || ad.cgroup != "" {
		t.Fatal(ad, err)
	}
	if _, err := a.admit("", "init"); err == nil {
		t.Fatal("second init admitted")
	}
	if _, err := a.admit("", "exec-1"); err != nil {
		t.Fatal(err)
	}
}

func TestEnvHelpers(t *testing.T) {
	env := []string{"PATH=/a", "X=1", "PATH=/b"}
	if envValue(env, "PATH") != "/b" || !hasEnv(env, "X") || hasEnv(env, "Y") {
		t.Fatal("env lookup")
	}
}
