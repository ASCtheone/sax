package machine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func utf16le(s string) []byte {
	var b []byte
	for _, r := range utf16.Encode([]rune(s)) {
		b = append(b, byte(r), byte(r>>8))
	}
	return b
}

func TestParseWSLList(t *testing.T) {
	want := []string{"Ubuntu", "sax-default"}
	// wsl.exe -l -q writes UTF-16LE (with a BOM on some versions), CRLF
	for _, in := range [][]byte{
		utf16le("Ubuntu\r\nsax-default\r\n"),
		append([]byte{0xff, 0xfe}, utf16le("Ubuntu\r\nsax-default\r\n\r\n")...),
		[]byte("Ubuntu\nsax-default\n"), // WSL_UTF8=1
	} {
		if got := parseWSLList(in); !reflect.DeepEqual(got, want) {
			t.Fatalf("%q: got %q", in, got)
		}
	}
	if got := parseWSLList(nil); len(got) != 0 {
		t.Fatalf("empty: %q", got)
	}
}

func TestEndpoint(t *testing.T) {
	for in, want := range map[string]string{
		"/Users/a/.sax/machines/default/docker.sock": "unix:///Users/a/.sax/machines/default/docker.sock",
		`\\.\pipe\sax-default-docker`:                "npipe:////./pipe/sax-default-docker",
	} {
		if got := Endpoint(in); got != want {
			t.Errorf("Endpoint(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWSLNames(t *testing.T) {
	if got := WSLDistro("default"); got != "sax-default" {
		t.Fatal(got)
	}
	if got := wslPipe("dev", "docker"); got != `\\.\pipe\sax-dev-docker` {
		t.Fatal(got)
	}
	if got := wslRun("sax-dev", "dial", "/run/sax/engine.sock"); !reflect.DeepEqual(got,
		[]string{"-d", "sax-dev", "-u", "root", "--exec", "/usr/local/bin/sax-init", "dial", "/run/sax/engine.sock"}) {
		t.Fatal(got)
	}
}

func TestWindowsAssetsAndArgs(t *testing.T) {
	defer OverrideOS("windows")()
	dir := t.TempDir()
	env := map[string]string{"SAX_MACHINE_ASSETS": dir}
	getenv := func(k string) string { return env[k] }
	exe := filepath.Join(t.TempDir(), "sax.exe")
	_, err := FindAssets(getenv, exe)
	if err == nil || !strings.Contains(err.Error(), wslImage()) {
		t.Fatalf("missing distro image not reported: %v", err)
	}
	touch(t, filepath.Join(dir, wslImage()))
	a, err := FindAssets(getenv, exe)
	if err != nil {
		t.Fatal(err)
	}
	// sax.exe is its own helper on Windows; no kernel or initrd
	if a.Helper != exe || a.Image != filepath.Join(dir, wslImage()) || a.Kernel != "" || a.Initrd != "" {
		t.Fatalf("%+v", a)
	}
	state := filepath.Join(t.TempDir(), "dev")
	got := BuildArgs(DefaultConfig(), a, state, `C:\Users\a`)
	want := []string{"cm", "machine", WSLDaemonCommand, "-state", state, "-name", "dev", "-image", a.Image}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	path, args := ShellCommand("dev", a, state, nil)
	if path != "wsl.exe" || !reflect.DeepEqual(args, []string{"-d", "sax-dev", "-u", "root", "--cd", "~"}) {
		t.Fatalf("shell: %s %q", path, args)
	}
	_, args = ShellCommand("dev", a, state, []string{"ls", "/"})
	if !reflect.DeepEqual(args, []string{"-d", "sax-dev", "-u", "root", "--exec", "ls", "/"}) {
		t.Fatalf("command: %q", args)
	}
}

func TestDarwinShellCommand(t *testing.T) {
	defer OverrideOS("darwin")()
	a := Assets{Helper: "/x/sax-machine"}
	path, args := ShellCommand("default", a, "/s", []string{"ls"})
	if path != a.Helper || !reflect.DeepEqual(args, []string{"attach", "-state", "/s", "--", "ls"}) {
		t.Fatalf("%s %q", path, args)
	}
}

func TestRemoveUnregistersTheDistro(t *testing.T) {
	defer OverrideOS("windows")()
	m := &Manager{Root: t.TempDir()}
	if err := m.SaveConfig("dev", DefaultConfig()); err != nil {
		t.Fatal(err)
	}
	var got string
	old := unregisterWSL
	unregisterWSL = func(d string) error { got = d; return nil }
	defer func() { unregisterWSL = old }()
	if err := m.Remove("dev"); err != nil {
		t.Fatal(err)
	}
	if got != "sax-dev" {
		t.Fatalf("unregistered %q", got)
	}
}

func TestDockerSocketAndServing(t *testing.T) {
	dir := t.TempDir()
	if got := DockerSocket(dir, "dev"); got != filepath.Join(dir, "docker.sock") {
		t.Fatal(got)
	}
	if Serving(filepath.Join(dir, "docker.sock")) {
		t.Fatal("missing socket serving")
	}
	touch(t, filepath.Join(dir, "docker.sock"))
	if !Serving(filepath.Join(dir, "docker.sock")) {
		t.Fatal("socket not seen")
	}
	defer OverrideOS("windows")()
	if got := DockerSocket(dir, "dev"); got != `\\.\pipe\sax-dev-docker` {
		t.Fatal(got)
	}
}

func TestWindowsStaleStatus(t *testing.T) {
	defer OverrideOS("windows")()
	m := &Manager{Root: t.TempDir()}
	if err := m.SaveConfig("dev", DefaultConfig()); err != nil {
		t.Fatal(err)
	}
	// a live pid (this test) but no pipe: a stale machine.json
	st := Status{PID: os.Getpid(), Sockets: map[string]string{"docker": wslPipe("dev", "docker")}}
	b, _ := json.Marshal(st)
	if err := os.WriteFile(filepath.Join(m.Dir("dev"), statusFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := m.Status("dev")
	if err != nil || info.State == Running {
		t.Fatalf("%v %v", info.State, err)
	}
	if _, err := os.Stat(filepath.Join(m.Dir("dev"), statusFile)); !os.IsNotExist(err) {
		t.Fatal("stale machine.json kept")
	}
}

func TestTimeouts(t *testing.T) {
	unix, unixStop := StartTimeout(), StopTimeout()
	defer OverrideOS("windows")()
	if StartTimeout() <= wslReadyTimeout || StopTimeout() <= 20*time.Second || unix >= StartTimeout() || unixStop >= StopTimeout() {
		t.Fatal("Windows timeouts must cover the WSL helper's own")
	}
}
