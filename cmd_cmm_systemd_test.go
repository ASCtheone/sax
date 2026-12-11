package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSystemdQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/srv/app/compose.yaml": "/srv/app/compose.yaml",
		"/srv/my app/c.yaml":    `"/srv/my app/c.yaml"`,
		"/srv/100%/c.yaml":      "/srv/100%%/c.yaml",
		`/srv/a"b/$x`:           `"/srv/a\"b/$$x"`,
		"":                      `""`,
	} {
		if got := systemdQuote(in); got != want {
			t.Errorf("systemdQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestCMMSystemd(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my shop")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  web:\n    image: nginx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	var out, errOut bytes.Buffer
	if code := runCMM([]string{"-p", "shop", "systemd"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	unit := out.String()
	for _, want := range []string{
		"Description=compose project shop",
		"Requires=sax-engine.service",
		"After=sax-engine.service",
		"Type=oneshot", "RemainAfterExit=yes",
		"WorkingDirectory=" + dir + "\n", // a path setting: never quoted
		` cmm -f "` + filepath.Join(dir, "compose.yaml") + `" -p shop up -d --remove-orphans`,
		` cmm -f "` + filepath.Join(dir, "compose.yaml") + `" -p shop stop`,
		"WantedBy=multi-user.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit lacks %q:\n%s", want, unit)
		}
	}
	exe := strings.Fields(strings.SplitN(unit, "ExecStart=", 2)[1])[0]
	if !filepath.IsAbs(exe) {
		t.Errorf("ExecStart runs %q, not an absolute path", exe)
	}

	out.Reset()
	if code := runCMM([]string{"-p", "shop", "--profile", "debug", "systemd", "--user"}, &out, &errOut); code != 0 {
		t.Fatalf("--user: exit %d: %s", code, errOut.String())
	}
	unit = out.String()
	for _, want := range []string{
		"Requires=sax-rootless.service",
		"Environment=SAX_ENGINE_SOCK=%t/sax/engine.sock",
		"Environment=SAX_BUILDKIT_SOCK=%t/sax/buildkit/buildkitd.sock",
		"--profile debug",
		"WantedBy=default.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("--user unit lacks %q:\n%s", want, unit)
		}
	}

	// -o writes sax-cmm-<project>.service
	o := t.TempDir()
	out.Reset()
	if code := runCMM([]string{"-p", "shop", "systemd", "-o", o}, &out, &errOut); code != 0 {
		t.Fatalf("-o: exit %d: %s", code, errOut.String())
	}
	if b, err := os.ReadFile(filepath.Join(o, "sax-cmm-shop.service")); err != nil || !strings.Contains(string(b), "-p shop up -d") {
		t.Fatalf("written unit: %v\n%s", err, b)
	}
	if !strings.Contains(out.String(), "systemctl enable --now sax-cmm-shop") {
		t.Errorf("no hint after writing: %s", out.String())
	}

	if code := runCMM([]string{"-p", "shop", "systemd", "web"}, &out, &errOut); code != 2 {
		t.Errorf("unexpected argument: exit %d", code)
	}
}
