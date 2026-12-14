package vmm

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/asc/sax/engine/saxvm/proto"
)

// The test binary plays virtiofsd and cloud-hypervisor when FAKE_ROLE is set.
func TestMain(m *testing.M) {
	switch os.Getenv("FAKE_ROLE") {
	case "virtiofsd":
		fakeVirtiofsd()
	case "clh":
		fakeCLH()
	case "clh-dies":
		_ = os.WriteFile(filepath.Join(os.Getenv("FAKE_DIR"), "console.log"), []byte("Kernel panic"), 0o600)
		os.Exit(1)
	default:
		os.Exit(m.Run())
	}
}

func arg(prefix string) string {
	for i, a := range os.Args {
		if a == prefix && i+1 < len(os.Args) {
			return os.Args[i+1]
		}
		if v, ok := strings.CutPrefix(a, prefix); ok && strings.HasSuffix(prefix, "=") {
			return v
		}
	}
	return ""
}

func fakeVirtiofsd() {
	l, err := net.Listen("unix", arg("--socket-path="))
	if err != nil {
		os.Exit(2)
	}
	defer l.Close()
	time.Sleep(time.Minute)
}

func fakeCLH() {
	vs := strings.TrimPrefix(strings.Split(arg("--vsock"), ",")[1], "socket=")
	c, err := net.Dial("unix", vs+"_1024")
	if err != nil {
		os.Exit(3)
	}
	_ = proto.WriteFrame(c, proto.TypeOK, nil)
	time.Sleep(time.Minute)
}

// shortDir is a temp dir with a short path: socket paths are limited to
// 104 bytes on macOS.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "svm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// fakeConfig makes executables that re-run this test binary as role.
func fakeConfig(t *testing.T, clhRole string) (Config, Spec) {
	t.Helper()
	dir := shortDir(t)
	self, _ := os.Executable()
	script := func(name, role string) string {
		p := filepath.Join(dir, name)
		body := "#!/bin/sh\nFAKE_ROLE=" + role + " FAKE_DIR=" + filepath.Join(dir, "s") + " exec " + self + " \"$@\"\n"
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	c := Config{CloudHypervisor: script("clh", clhRole), Virtiofsd: script("vfsd", "virtiofsd"), Kernel: "k", CPUs: 1, MemoryMiB: 128}
	return c, Spec{Dir: filepath.Join(dir, "s"), ShareDir: dir, Initrd: "i"}
}

func TestStart(t *testing.T) {
	c, s := fakeConfig(t, "clh")
	vm, ctl, err := Start(context.Background(), c, s)
	if err != nil {
		t.Fatal(err)
	}
	if typ, _, err := proto.ReadFrame(ctl); err != nil || typ != proto.TypeOK {
		t.Fatalf("hello %d %v", typ, err)
	}
	if vm.Pid() <= 0 || vm.Vsock() != filepath.Join(s.Dir, "vsock.sock") {
		t.Fatalf("pid %d vsock %s", vm.Pid(), vm.Vsock())
	}
	vm.Kill()
	select {
	case <-vm.Done():
	default:
		t.Fatal("Done not closed after Kill")
	}
	vm.Kill() // twice is fine
}

func TestStartVMDies(t *testing.T) {
	c, s := fakeConfig(t, "clh-dies")
	_, _, err := Start(context.Background(), c, s)
	if err == nil || !strings.Contains(err.Error(), "exited before its agent") || !strings.Contains(err.Error(), "Kernel panic") {
		t.Fatalf("want an exit error with the console, got %v", err)
	}
}

func TestStartVirtiofsdFails(t *testing.T) {
	c, s := fakeConfig(t, "clh")
	c.Virtiofsd = "/usr/bin/false"
	if _, _, err := Start(context.Background(), c, s); err == nil || !strings.Contains(err.Error(), "virtiofsd") {
		t.Fatalf("want a virtiofsd error, got %v", err)
	}
	c.Virtiofsd = filepath.Join(t.TempDir(), "missing")
	if _, _, err := Start(context.Background(), c, s); err == nil {
		t.Fatal("missing virtiofsd accepted")
	}
}

func TestCLHArgs(t *testing.T) {
	c := Config{Kernel: "/k", CPUs: 2, MaxCPUs: 8, MemoryMiB: 512}
	s := Spec{Dir: "/run/saxvm/x", Initrd: "/i", NICs: []NIC{{MAC: "02:00:00:00:00:01"}, {MAC: "02:00:00:00:00:02"}}}
	args := CLHArgs(c, s, "/run/saxvm/x/fs.sock", "/run/saxvm/x/vsock.sock")
	for _, want := range []string{"size=512M,shared=on", "boot=2,max=8", "path=/run/saxvm/x/api.sock", "tag=sax,socket=/run/saxvm/x/fs.sock", "cid=3,socket=/run/saxvm/x/vsock.sock",
		"fd=3,mac=02:00:00:00:00:01", "fd=4,mac=02:00:00:00:00:02", "file=/run/saxvm/x/console.log"} {
		if !slices.Contains(args, want) {
			t.Errorf("missing %q in %v", want, args)
		}
	}
	v := VirtiofsdArgs("/s", "/d")
	if !slices.Contains(v, "--sandbox=namespace") || !slices.Contains(v, "--shared-dir=/d") {
		t.Errorf("virtiofsd args %v", v)
	}
}
