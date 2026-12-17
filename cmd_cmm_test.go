//go:build !sax_core && !sax_cm && !sax_vm

package main

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asc/sax/internal/vnet"
)

// no test may reach a real machine: every socket lookup misses
func init() {
	cmmSocket = func(string) (string, error) { return "/nonexistent/sax-test/docker.sock", nil }
	cmmSessions = newFakeRunner()
	cmmStore = func() vnet.Store { return vnet.NewStore("/nonexistent/sax-test/vnet") }
	cmmViewDir = func() (string, error) { return "", errors.New("tests set their own view dir") }
}

func TestParseCMMGlobal(t *testing.T) {
	g, rest, err := parseCMMGlobal([]string{"-f", "a.yaml", "--file", "b.yaml", "-p", "proj", "--profile", "dev", "--env-file", ".env.x", "--project-directory", "/w", "--machine", "m2", "up", "-d", "web"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(g.load.Files, ",") != "a.yaml,b.yaml" || g.load.Name != "proj" || g.load.Profiles[0] != "dev" ||
		g.load.EnvFiles[0] != ".env.x" || g.load.WorkingDir != "/w" || g.machine != "m2" || strings.Join(rest, " ") != "up -d web" {
		t.Fatalf("parsed %+v %v", g, rest)
	}
}

func TestRunCMMConfigAndUsage(t *testing.T) {
	// never the developer's real machine: up must find no engine
	restore := cmmSocket
	t.Cleanup(func() { cmmSocket = restore })
	cmmSocket = func(string) (string, error) { return filepath.Join(t.TempDir(), "none.sock"), nil }
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  web: {image: nginx}\n  db: {image: redis}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := runCMM([]string{"--project-directory", dir, "config", "--services"}, &out, &errOut); code != 0 {
		t.Fatalf("config --services: %d %s", code, errOut.String())
	}
	if out.String() != "db\nweb\n" {
		t.Fatalf("services = %q", out.String())
	}
	out.Reset()
	if code := runCMM([]string{"--project-directory", dir, "-p", "x", "config"}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "name: x") || !strings.Contains(out.String(), "image: nginx") {
		t.Fatalf("config: %d %s %s", code, out.String(), errOut.String())
	}
	if code := runCMM([]string{"--project-directory", dir, "up"}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "is not running") {
		t.Fatalf("up without a machine: %d %s", code, errOut.String())
	}
	for _, args := range [][]string{nil, {"--bogus"}, {"--project-directory", dir, "frobnicate"}, {"--project-directory", dir, "ps", "--bogus"}} {
		errOut.Reset()
		if code := runCMM(args, &out, &errOut); code != 2 {
			t.Errorf("%v: code %d %s", args, code, errOut.String())
		}
	}
	if code := runCMM([]string{"--project-directory", t.TempDir(), "config"}, &out, &errOut); code != 1 {
		t.Errorf("no compose file: %d", code)
	}
	out.Reset()
	if code := runCMM([]string{"help"}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "sax cmm") {
		t.Fatalf("help: %d", code)
	}
}

func TestCMMFlagParsing(t *testing.T) {
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	d := fs.Bool("d", false, "")
	force := fs.Bool("force-recreate", false, "")
	pos, err := parseInterspersed(fs, []string{"web", "-d", "db", "--force-recreate", "--", "-x"})
	if err != nil || !*d || !*force || strings.Join(pos, " ") != "web db -x" {
		t.Fatalf("interspersed = %v %v d=%v force=%v", pos, err, *d, *force)
	}
	fs2 := flag.NewFlagSet("down", flag.ContinueOnError)
	fs2.SetOutput(io.Discard)
	if err := parseNoArgs(fs2, []string{"web"}); err == nil {
		t.Fatal("down web accepted")
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  web: {image: nginx}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	for _, args := range [][]string{
		{"up", "-d", "--force-recreate", "--no-recreate"},
		{"up", "-d", "--pull", "sometimes"},
		{"down", "web"},
		{"config", "extra"},
	} {
		errOut.Reset()
		if code := runCMM(append([]string{"--project-directory", dir}, args...), &out, &errOut); code != 2 {
			t.Errorf("%v: code %d %s", args, code, errOut.String())
		}
	}
	if code := runCMM([]string{"-h"}, &out, &errOut); code != 0 {
		t.Fatalf("-h: %d", code)
	}
}

func TestParseExec(t *testing.T) {
	o, err := parseExec([]string{"-u", "app", "-w", "/srv", "-e", "A=1", "--index", "2", "web", "ls", "-la"}, true)
	if err != nil || o.Service != "web" || strings.Join(o.Cmd, " ") != "ls -la" || o.User != "app" || o.WorkingDir != "/srv" ||
		o.Env[0] != "A=1" || o.Index != 2 || !o.TTY || !o.Interactive {
		t.Fatalf("exec = %+v %v", o, err)
	}
	if o, _ := parseExec([]string{"-T", "web", "ls"}, true); o.TTY {
		t.Fatal("-T kept a TTY")
	}
	if o, _ := parseExec([]string{"web", "ls"}, false); o.TTY {
		t.Fatal("TTY without a terminal")
	}
	if o, _ := parseExec([]string{"-d", "web", "ls"}, true); o.Interactive {
		t.Fatal("detached exec attached stdin")
	}
	if _, err := parseExec([]string{"web"}, true); err == nil {
		t.Fatal("exec without a command accepted")
	}
	if (exitCodeError{3}).Error() != "exit status 3" {
		t.Fatal("exit error text")
	}
}

func TestParseRun(t *testing.T) {
	o, err := parseRun([]string{"--rm", "--name", "x", "-e", "A=1", "--entrypoint", "", "--service-ports", "--no-deps", "web", "sh", "-c", "ls"}, true)
	if err != nil || !o.Rm || o.Name != "x" || o.Env[0] != "A=1" || o.Entrypoint == nil || len(o.Entrypoint) != 0 ||
		!o.ServicePorts || !o.NoDeps || o.Service != "web" || strings.Join(o.Cmd, " ") != "sh -c ls" || !o.TTY || !o.Interactive {
		t.Fatalf("run = %+v %v", o, err)
	}
	if o, _ := parseRun([]string{"--entrypoint", "/bin/sh", "web"}, false); len(o.Entrypoint) != 1 || o.TTY {
		t.Fatalf("entrypoint/tty = %+v", o)
	}
	if o, _ := parseRun([]string{"web"}, true); o.Entrypoint != nil {
		t.Fatal("entrypoint set without the flag")
	}
	if o, _ := parseRun([]string{"-d", "web"}, true); o.TTY || o.Interactive {
		t.Fatal("detached run attached")
	}
	if _, err := parseRun(nil, true); err == nil {
		t.Fatal("run without a service")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  web: {image: nginx}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := runCMM([]string{"--project-directory", dir, "up", "--build", "--no-build"}, &out, &errOut); code != 2 {
		t.Fatalf("--build --no-build: %d", code)
	}
}

func TestResolveEnv(t *testing.T) {
	host := map[string]string{"HOME_X": "/h"}
	got := resolveEnv([]string{"A=1", "HOME_X", "UNSET"}, func(k string) (string, bool) { v, ok := host[k]; return v, ok })
	if strings.Join(got, ",") != "A=1,HOME_X=/h" {
		t.Fatalf("resolveEnv = %v", got)
	}
}
