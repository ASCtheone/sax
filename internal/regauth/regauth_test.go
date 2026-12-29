package regauth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/registry"
)

func writeConfig(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readConfig(t *testing.T, dir string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]any{}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestKey(t *testing.T) {
	cases := map[string]string{
		"":                              HubKey,
		"docker.io":                     HubKey,
		"https://index.docker.io/v1/":   HubKey,
		"registry-1.docker.io":          HubKey,
		"nexus.example.com":             "nexus.example.com",
		"https://nexus.example.com/v2/": "nexus.example.com",
		"http://localhost:5000":         "localhost:5000",
		" ghcr.io ":                     "ghcr.io",
	}
	for in, want := range cases {
		if got := Key(in); got != want {
			t.Errorf("Key(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestKeyOf(t *testing.T) {
	cases := map[string]string{
		"nginx":                             HubKey,
		"library/nginx:1":                   HubKey,
		"docker.io/library/nginx":           HubKey,
		"ghcr.io/a/b:1":                     "ghcr.io",
		"localhost/img":                     "localhost",
		"localhost:5000/img":                "localhost:5000",
		"nexus.example.com/team/x:1": "nexus.example.com",
		"org/img@sha256:abc":                HubKey,
	}
	for in, want := range cases {
		if got := KeyOf(in); got != want {
			t.Errorf("KeyOf(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLookupFile(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, `{"auths":{
		"reg.example.com":{"auth":"`+b64("bob:s3cret:x")+`"},
		"https://url.example.com/v1/":{"auth":"`+b64("al:pw")+`"},
		"tok.example.com":{"identitytoken":"T"},
		"empty.example.com":{},
		"bad.example.com":{"auth":"%%%"}}}`)
	s := Store{Dir: dir}
	a, ok, err := s.Lookup("reg.example.com")
	if err != nil || !ok || a.Username != "bob" || a.Password != "s3cret:x" || a.Auth != "" {
		t.Fatalf("reg: %+v %v %v", a, ok, err)
	}
	if a, ok, _ := s.Lookup("url.example.com"); !ok || a.Username != "al" {
		t.Fatalf("url form: %+v %v", a, ok)
	}
	if a, ok, _ := s.Lookup("tok.example.com"); !ok || a.IdentityToken != "T" {
		t.Fatalf("token: %+v %v", a, ok)
	}
	for _, k := range []string{"empty.example.com", "none.example.com"} {
		if _, ok, err := s.Lookup(k); ok || err != nil {
			t.Fatalf("%s: ok=%v err=%v", k, ok, err)
		}
	}
	if _, _, err := s.Lookup("bad.example.com"); err == nil || strings.Contains(err.Error(), "%%%") {
		t.Fatalf("bad base64: %v", err)
	}
}

func TestLookupNoFileAndBadJSON(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	if _, ok, err := s.Lookup("x.io"); ok || err != nil {
		t.Fatalf("no file: %v %v", ok, err)
	}
	writeConfig(t, s.Dir, "  ")
	if _, ok, err := s.Lookup("x.io"); ok || err != nil {
		t.Fatalf("blank file: %v %v", ok, err)
	}
	writeConfig(t, s.Dir, "{")
	if _, _, err := s.Lookup("x.io"); err == nil {
		t.Fatal("bad JSON: want error")
	}
	if _, err := s.PullAuth("x.io/a"); err == nil {
		t.Fatal("PullAuth: want error")
	}
}

// fakeHelper is a credential helper keeping logins in memory.
type fakeHelper struct {
	creds map[string]helperCreds
	calls []string
	fail  error
}

func (f *fakeHelper) run(name, action string, stdin []byte) ([]byte, error) {
	f.calls = append(f.calls, name+" "+action)
	if f.fail != nil {
		return nil, f.fail
	}
	switch action {
	case "get":
		c, ok := f.creds[string(stdin)]
		if !ok {
			return nil, errNotFound
		}
		return json.Marshal(c)
	case "store":
		var c helperCreds
		if err := json.Unmarshal(stdin, &c); err != nil {
			return nil, err
		}
		f.creds[c.ServerURL] = c
	case "erase":
		if _, ok := f.creds[string(stdin)]; !ok {
			return nil, errNotFound
		}
		delete(f.creds, string(stdin))
	}
	return nil, nil
}

func TestLookupHelpers(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, `{"credsStore":"desk","credHelpers":{"gcr.io":"gcloud"},
		"auths":{"file.example.com":{"auth":"`+b64("f:p")+`"}}}`)
	h := &fakeHelper{creds: map[string]helperCreds{
		"reg.example.com": {Username: "u", Secret: "p"},
		"gcr.io":          {Username: tokenUser, Secret: "TOK"},
		"blank.io":        {},
	}}
	s := Store{Dir: dir, Helper: h.run}
	if a, ok, err := s.Lookup("reg.example.com"); err != nil || !ok || a.Username != "u" || a.Password != "p" {
		t.Fatalf("credsStore: %+v %v %v", a, ok, err)
	}
	if a, ok, _ := s.Lookup("gcr.io"); !ok || a.IdentityToken != "TOK" || a.Username != "" {
		t.Fatalf("credHelpers token: %+v %v", a, ok)
	}
	if a, ok, _ := s.Lookup("file.example.com"); !ok || a.Username != "f" {
		t.Fatalf("falls back to the file: %+v %v", a, ok)
	}
	if _, ok, _ := s.Lookup("blank.io"); ok {
		t.Fatal("blank helper answer is no login")
	}
	if h.calls[1] != "gcloud get" {
		t.Fatalf("calls %v", h.calls)
	}
	h.fail = errors.New("boom")
	if _, _, err := s.Lookup("reg.example.com"); err == nil {
		t.Fatal("helper failure: want error")
	}
}

func TestHelperBadAnswer(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, `{"credsStore":"desk"}`)
	s := Store{Dir: dir, Helper: func(string, string, []byte) ([]byte, error) { return []byte("nope"), nil }}
	if _, _, err := s.Lookup("x.io"); err == nil || !strings.Contains(err.Error(), "bad answer") {
		t.Fatalf("got %v", err)
	}
}

func TestPullAuth(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, `{"auths":{"reg.example.com":{"auth":"`+b64("bob:pw")+`"}}}`)
	s := Store{Dir: dir}
	got, err := s.PullAuth("reg.example.com/team/app:1")
	if err != nil || got == "" {
		t.Fatalf("PullAuth: %q %v", got, err)
	}
	raw, err := base64.URLEncoding.DecodeString(got)
	if err != nil {
		t.Fatal(err)
	}
	var a registry.AuthConfig
	if err := json.Unmarshal(raw, &a); err != nil || a.Username != "bob" || a.Password != "pw" || a.ServerAddress != "reg.example.com" {
		t.Fatalf("decoded %+v %v", a, err)
	}
	if got, err := s.PullAuth("nginx"); got != "" || err != nil {
		t.Fatalf("no login: %q %v", got, err)
	}
}

func TestSaveFileKeepsOtherFields(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, `{"currentContext":"sax","auths":{"other.io":{"auth":"`+b64("o:p")+`"}}}`)
	s := Store{Dir: dir}
	where, err := s.Save("reg.example.com", "bob", "pw", "")
	if err != nil || where.Helper != "" || where.Path != filepath.Join(dir, "config.json") {
		t.Fatalf("Save: %+v %v", where, err)
	}
	cfg := readConfig(t, dir)
	if cfg["currentContext"] != "sax" {
		t.Fatalf("lost currentContext: %v", cfg)
	}
	auths := cfg["auths"].(map[string]any)
	if auths["reg.example.com"].(map[string]any)["auth"] != b64("bob:pw") || auths["other.io"] == nil {
		t.Fatalf("auths %v", auths)
	}
	st, err := os.Stat(filepath.Join(dir, "config.json"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v %v", st.Mode(), err)
	}
	if _, err := s.Save("tok.io", "", "", "T"); err != nil {
		t.Fatal(err)
	}
	if a, ok, _ := s.Lookup("tok.io"); !ok || a.IdentityToken != "T" {
		t.Fatalf("token saved: %+v", a)
	}
}

func TestSaveNewDirAndErrors(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "new")}
	if _, err := s.Save("r.io", "u", "p", ""); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Lookup("r.io"); !ok {
		t.Fatal("not saved")
	}
	if _, err := s.Save("", "u", "p", ""); err == nil {
		t.Fatal("no key: want error")
	}
	if _, err := s.Save("r.io", "u", "", ""); err == nil {
		t.Fatal("no secret: want error")
	}
	writeConfig(t, s.Dir, "{")
	if _, err := s.Save("r.io", "u", "p", ""); err == nil {
		t.Fatal("bad JSON: want error")
	}
	if _, err := s.Remove("r.io"); err == nil {
		t.Fatal("Remove bad JSON: want error")
	}
}

func TestSaveAndRemoveWithHelper(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, `{"credsStore":"desk"}`)
	h := &fakeHelper{creds: map[string]helperCreds{}}
	s := Store{Dir: dir, Helper: h.run}
	where, err := s.Save("reg.io", "bob", "pw", "")
	if err != nil || where.Helper != "desk" {
		t.Fatalf("Save: %+v %v", where, err)
	}
	if c := h.creds["reg.io"]; c.Username != "bob" || c.Secret != "pw" {
		t.Fatalf("helper got %+v", c)
	}
	if _, err := s.Save("tok.io", "", "", "T"); err != nil || h.creds["tok.io"].Username != tokenUser {
		t.Fatalf("token: %v %+v", err, h.creds["tok.io"])
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); err != nil {
		t.Fatal(err)
	}
	if cfg := readConfig(t, dir); cfg["auths"] != nil {
		t.Fatalf("password written to the file: %v", cfg)
	}
	removed, err := s.Remove("reg.io")
	if err != nil || !removed || len(h.creds) != 1 {
		t.Fatalf("Remove: %v %v %v", removed, err, h.creds)
	}
	if err := os.Remove(filepath.Join(dir, "config.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Remove("never.io"); err != nil {
		t.Fatalf("Remove unknown: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Remove wrote a config.json: %v", err)
	}
	writeConfig(t, dir, `{"credsStore":"desk"}`)
	h.fail = errors.New("boom")
	if _, err := s.Remove("tok.io"); err == nil {
		t.Fatal("helper failure: want error")
	}
}

func TestRemoveFile(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, `{"auths":{"https://reg.io/v2/":{"auth":"`+b64("u:p")+`"},"keep.io":{}}}`)
	s := Store{Dir: dir}
	removed, err := s.Remove("reg.io")
	if err != nil || !removed {
		t.Fatalf("Remove: %v %v", removed, err)
	}
	auths := readConfig(t, dir)["auths"].(map[string]any)
	if len(auths) != 1 || auths["keep.io"] == nil {
		t.Fatalf("auths %v", auths)
	}
	if removed, _ := s.Remove("reg.io"); removed {
		t.Fatal("second Remove: want false")
	}
}

func TestRunHelperMissing(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := runHelper("nosuch", "get", nil)
	if err == nil || !strings.Contains(err.Error(), "docker-credential-nosuch is not installed") {
		t.Fatalf("got %v", err)
	}
}

func TestRunHelperExec(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake helper is a shell script")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \"$1\" in\n" +
		"get) read k; if [ \"$k\" = known ]; then echo '{\"Username\":\"u\",\"Secret\":\"s\"}'; else echo 'credentials not found in native keychain'; exit 1; fi;;\n" +
		"*) echo broken >&2; exit 3;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "docker-credential-fake"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := runHelper("fake", "get", []byte("known\n"))
	if err != nil || !strings.Contains(string(out), `"u"`) {
		t.Fatalf("known: %q %v", out, err)
	}
	if _, err := runHelper("fake", "get", []byte("other\n")); !errors.Is(err, errNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	if _, err := runHelper("fake", "store", nil); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("failure: %v", err)
	}
}
