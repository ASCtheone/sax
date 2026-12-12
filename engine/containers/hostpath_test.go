package containers

import (
	"reflect"
	"testing"

	"github.com/moby/moby/api/types/mount"

	"github.com/asc/sax/engine/errs"
)

func TestWSLHostPath(t *testing.T) {
	for in, want := range map[string]string{
		`C:\Users\a\proj`:                   "/mnt/c/Users/a/proj",
		`d:/data`:                           "/mnt/d/data",
		`C:\`:                               "/mnt/c/",
		`\\wsl.localhost\sax-default\srv\x`: "/srv/x",
		`\\wsl$\SAX-DEFAULT\srv`:            "/srv",
		"//wsl.localhost/sax-default/srv":   "/srv",
		"/var/lib/x":                        "/var/lib/x",
		"data":                              "data",
		`\\server\share\x`:                  `\\server\share\x`, // not absolute: fails as a volume name
	} {
		if got, err := wslHostPath(in, "sax-default"); err != nil || got != want {
			t.Errorf("wslHostPath(%q) = %q %v, want %q", in, got, err, want)
		}
	}
	// another distro's files: an error, not an empty directory
	for _, in := range []string{`\\wsl.localhost\Ubuntu\home\me`, "//wsl$/Ubuntu/home/me"} {
		if _, err := wslHostPath(in, "sax-default"); err == nil {
			t.Errorf("%q: mapped into this distro", in)
		}
	}
}

func TestWindowsBinds(t *testing.T) {
	defer SetHostPaths("wsl:sax-default")()
	bind := func(src, dst string, rw bool, mode string) Mount {
		return Mount{Type: mount.TypeBind, Source: src, Destination: dst, RW: rw, Mode: mode, Propagation: "rprivate"}
	}
	for in, want := range map[string]Mount{
		`C:\Users\a\proj:/app`:    bind("/mnt/c/Users/a/proj", "/app", true, ""),
		`C:\Users\a\proj:/app:ro`: bind("/mnt/c/Users/a/proj", "/app", false, "ro"),
		`c:/x:/y`:                 bind("/mnt/c/x", "/y", true, ""),
		"/srv:/srv":               bind("/srv", "/srv", true, ""),
	} {
		got, err := parseBind(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q = %+v %v, want %+v", in, got, err, want)
		}
	}
	if _, err := parseBind(`C:\only`); errs.Status(err) != 400 {
		t.Errorf("no destination: %v", err)
	}
	if _, err := parseBind(`\\wsl.localhost\Ubuntu\x:/x`); errs.Status(err) != 400 {
		t.Errorf("other distro: %v", err)
	}
	if _, err := parseBind(`\\wsl.localhost\Ubuntu\x:/x`); errs.Status(err) != 400 {
		t.Errorf("other distro: %v", err)
	}
	m, err := parseMount(mount.Mount{Type: mount.TypeBind, Source: `C:\Users\a`, Target: "/a"})
	if err != nil || m.Source != "/mnt/c/Users/a" {
		t.Fatalf("--mount: %+v %v", m, err)
	}
}

func TestNoHostPathsByDefault(t *testing.T) {
	// a Linux engine reads C:\x:/app as a volume named C and fails as Docker does
	if _, err := parseBind(`C:\x:/app`); err == nil {
		t.Fatal("Windows path accepted without --host-paths=wsl")
	}
}
