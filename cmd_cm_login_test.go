//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"

	"github.com/asc/sax/internal/regauth"
)

type fakeLoginer struct {
	got   client.RegistryLoginOptions
	token string
	err   error
}

func (f *fakeLoginer) RegistryLogin(_ context.Context, o client.RegistryLoginOptions) (client.RegistryLoginResult, error) {
	f.got = o
	return client.RegistryLoginResult{Auth: registry.AuthResponse{IdentityToken: f.token}}, f.err
}

// useFakeLogin points login at a fake engine and a temporary config dir.
func useFakeLogin(t *testing.T) (*fakeLoginer, string) {
	t.Helper()
	f := &fakeLoginer{}
	dir := t.TempDir()
	eng, store := loginEngine, loginStore
	t.Cleanup(func() { loginEngine, loginStore = eng, store })
	loginEngine = func(string) (registryLoginer, error) { return f, nil }
	loginStore = func() (regauth.Store, error) { return regauth.Store{Dir: dir}, nil }
	return f, dir
}

func testLoginIO(stdin string, tty bool, secret string) (loginIO, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	return loginIO{stdin: strings.NewReader(stdin), out: &out, errOut: &errOut, tty: tty,
		readSecret: func() (string, error) { return secret, nil }}, &out, &errOut
}

func TestParseCMLogin(t *testing.T) {
	a, err := parseCMLogin("login", []string{"reg.io", "-u", "bob", "--password-stdin", "--machine", "m"})
	if err != nil || a.registry != "reg.io" || a.user != "bob" || !a.passwordStdin || a.machine != "m" {
		t.Fatalf("%+v %v", a, err)
	}
	for _, bad := range [][]string{{"a", "b"}, {"--password-stdin"}, {"--nope"}} {
		if _, err := parseCMLogin("login", bad); err == nil {
			t.Errorf("%v: want error", bad)
		}
	}
	if _, err := parseCMLogin("logout", []string{"-u", "x"}); err == nil {
		t.Error("logout -u: want error")
	}
}

func TestCMLoginPasswordStdin(t *testing.T) {
	f, dir := useFakeLogin(t)
	lio, out, _ := testLoginIO("s3cret\n", false, "")
	if code := doCMLogin("login", []string{"https://reg.io/v2/", "-u", "bob", "--password-stdin"}, lio); code != 0 {
		t.Fatalf("code %d", code)
	}
	if f.got.ServerAddress != "reg.io" || f.got.Username != "bob" || f.got.Password != "s3cret" {
		t.Fatalf("engine got %+v", f.got)
	}
	a, ok, err := regauth.Store{Dir: dir}.Lookup("reg.io")
	if err != nil || !ok || a.Username != "bob" || a.Password != "s3cret" {
		t.Fatalf("saved %+v %v %v", a, ok, err)
	}
	if !strings.Contains(out.String(), "Login Succeeded: reg.io as bob") || !strings.Contains(out.String(), "not encrypted") {
		t.Fatalf("out %q", out.String())
	}
	if strings.Contains(out.String(), "s3cret") {
		t.Fatal("password printed")
	}
}

func TestCMLoginPromptsAndToken(t *testing.T) {
	f, dir := useFakeLogin(t)
	f.token = "IDTOKEN"
	lio, out, errOut := testLoginIO("alice\n", true, "pw")
	if code := doCMLogin("login", nil, lio); code != 0 {
		t.Fatalf("code %d: %s", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "Username: ") || !strings.Contains(errOut.String(), "Password: ") {
		t.Fatalf("prompts %q", errOut.String())
	}
	if f.got.ServerAddress != regauth.HubKey || !strings.Contains(out.String(), "Docker Hub as alice") {
		t.Fatalf("hub: %+v %q", f.got, out.String())
	}
	a, ok, _ := regauth.Store{Dir: dir}.Lookup(regauth.HubKey)
	if !ok || a.IdentityToken != "IDTOKEN" {
		t.Fatalf("token not saved: %+v", a)
	}
}

func TestCMLoginWithHelper(t *testing.T) {
	_, dir := useFakeLogin(t)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"credsStore":"desk"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var stored string
	loginStore = func() (regauth.Store, error) {
		return regauth.Store{Dir: dir, Helper: func(_, action string, in []byte) ([]byte, error) {
			stored = action + " " + string(in)
			return nil, nil
		}}, nil
	}
	lio, out, _ := testLoginIO("pw", false, "")
	if code := doCMLogin("login", []string{"reg.io", "-u", "bob", "--password-stdin"}, lio); code != 0 {
		t.Fatalf("code %d", code)
	}
	if !strings.HasPrefix(stored, "store ") || !strings.Contains(out.String(), "docker-credential-desk") {
		t.Fatalf("stored %q out %q", stored, out.String())
	}
}

func TestCMLoginFailures(t *testing.T) {
	f, dir := useFakeLogin(t)
	cases := []struct {
		name  string
		args  []string
		stdin string
		tty   bool
		code  int
		want  string
	}{
		{"usage", []string{"a", "b"}, "", false, 2, "at most one"},
		{"no tty", []string{"reg.io"}, "", false, 1, "no terminal"},
		{"empty stdin", []string{"-u", "b", "--password-stdin"}, "\n", false, 1, "no password on stdin"},
		{"empty user", nil, "\n", true, 1, "no username"},
		{"eof user", nil, "", true, 1, "read the username"},
	}
	for _, c := range cases {
		lio, _, errOut := testLoginIO(c.stdin, c.tty, "pw")
		if code := doCMLogin("login", c.args, lio); code != c.code || !strings.Contains(errOut.String(), c.want) {
			t.Errorf("%s: code %d, %q", c.name, code, errOut.String())
		}
	}
	lio, _, errOut := testLoginIO("bob\n", true, "")
	if code := doCMLogin("login", nil, lio); code != 1 || !strings.Contains(errOut.String(), "no password") {
		t.Errorf("empty secret: %d %q", code, errOut.String())
	}
	lio, _, errOut = testLoginIO("bob\n", true, "pw")
	lio.readSecret = func() (string, error) { return "", errors.New("tty gone") }
	if code := doCMLogin("login", nil, lio); code != 1 || !strings.Contains(errOut.String(), "tty gone") {
		t.Errorf("secret error: %d %q", code, errOut.String())
	}
	f.err = errors.New("401 unauthorized")
	lio, _, errOut = testLoginIO("pw", false, "")
	if code := doCMLogin("login", []string{"reg.io", "-u", "b", "--password-stdin"}, lio); code != 1 ||
		!strings.Contains(errOut.String(), "login to reg.io failed: 401") {
		t.Errorf("rejected: %d %q", code, errOut.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); !errors.Is(err, os.ErrNotExist) {
		t.Error("a failed login was saved")
	}
	loginEngine = func(string) (registryLoginer, error) { return nil, errors.New("machine down") }
	lio, _, errOut = testLoginIO("pw", false, "")
	if code := doCMLogin("login", []string{"-u", "b", "--password-stdin"}, lio); code != 1 || !strings.Contains(errOut.String(), "machine down") {
		t.Errorf("engine: %d %q", code, errOut.String())
	}
}

func TestCMLoginSaveFails(t *testing.T) {
	_, dir := useFakeLogin(t)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	lio, _, errOut := testLoginIO("pw", false, "")
	if code := doCMLogin("login", []string{"-u", "b", "--password-stdin"}, lio); code != 1 || !strings.Contains(errOut.String(), "save the login") {
		t.Fatalf("%d %q", code, errOut.String())
	}
	if code := doCMLogin("logout", nil, lio); code != 1 {
		t.Fatalf("logout bad config: %d", code)
	}
	loginStore = func() (regauth.Store, error) { return regauth.Store{}, errors.New("no home") }
	for _, cmd := range []string{"login", "logout"} {
		lio, _, errOut := testLoginIO("pw", false, "")
		if code := doCMLogin(cmd, []string{"-u", "b", "--password-stdin"}[:map[string]int{"login": 3, "logout": 0}[cmd]], lio); code != 1 ||
			!strings.Contains(errOut.String(), "no home") {
			t.Errorf("%s: %d %q", cmd, code, errOut.String())
		}
	}
}

func TestCMLogout(t *testing.T) {
	_, dir := useFakeLogin(t)
	if _, err := (regauth.Store{Dir: dir}).Save("reg.io", "b", "p", ""); err != nil {
		t.Fatal(err)
	}
	lio, out, _ := testLoginIO("", false, "")
	if code := doCMLogin("logout", []string{"reg.io"}, lio); code != 0 || !strings.Contains(out.String(), "Removed the login for reg.io") {
		t.Fatalf("%d %q", code, out.String())
	}
	lio, out, _ = testLoginIO("", false, "")
	if code := doCMLogin("logout", []string{"reg.io"}, lio); code != 0 || !strings.Contains(out.String(), "Not logged in to reg.io") {
		t.Fatalf("again: %d %q", code, out.String())
	}
}

func TestCMLoginHelp(t *testing.T) {
	lio, out, _ := testLoginIO("", false, "")
	if code := doCMLogin("login", []string{"--help"}, lio); code != 0 || !strings.Contains(out.String(), "--password-stdin") {
		t.Fatalf("%d %q", code, out.String())
	}
}
