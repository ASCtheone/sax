package claudelogin

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/asc/sax/internal/sandbox"
)

var now = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

// fakeHost is a Host with the given secrets and files.
type fakeHost struct {
	env      map[string]string
	keychain map[string]string
	files    map[string]string
	saved    map[string]string
	saveErr  error
	darwin   bool
}

func (f *fakeHost) host() Host {
	if f.saved == nil {
		f.saved = map[string]string{}
	}
	return Host{
		Getenv: func(k string) string { return f.env[k] },
		Keychain: func(service string) ([]byte, error) {
			if !f.darwin {
				return nil, errors.New("no keychain")
			}
			v, ok := f.keychain[service]
			if !ok {
				return nil, errors.New("not found")
			}
			return []byte(v + "\n"), nil
		},
		ReadFile: func(p string) ([]byte, error) {
			v, ok := f.files[p]
			if !ok {
				return nil, os.ErrNotExist
			}
			return []byte(v), nil
		},
		Store: func(token string) error {
			if f.saveErr != nil {
				return f.saveErr
			}
			f.saved["token"] = token
			return nil
		},
		Home: "/home/u",
		Now:  func() time.Time { return now },
	}
}

func claudeCreds(token string, expires time.Time) string {
	return `{"claudeAiOauth":{"accessToken":"` + token + `","refreshToken":"r-secret","expiresAt":` +
		itoa(expires.UnixMilli()) + `,"scopes":["user:inference"]}}`
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestFindOrder(t *testing.T) {
	later := now.Add(5 * time.Hour)
	credFile := filepath.Join("/home/u", ".claude", ".credentials.json")
	tests := []struct {
		name       string
		h          fakeHost
		wantToken  string
		wantSource string
		wantExp    time.Time
		wantErr    string
	}{
		{name: "env wins", h: fakeHost{env: map[string]string{EnvToken: "sk-ant-oat01-env"},
			keychain: map[string]string{SaxService: "sk-ant-oat01-saved"}, darwin: true},
			wantToken: "sk-ant-oat01-env", wantSource: SourceEnv},
		{name: "saved token in the keychain", h: fakeHost{darwin: true,
			keychain: map[string]string{SaxService: "sk-ant-oat01-saved", ClaudeService: claudeCreds("at", later)}},
			wantToken: "sk-ant-oat01-saved", wantSource: SourceSaved},
		{name: "saved token in a file", h: fakeHost{files: map[string]string{"/home/u/.sax/claude-token": "sk-ant-oat01-file\n"}},
			wantToken: "sk-ant-oat01-file", wantSource: SourceSaved},
		{name: "claude code's keychain login", h: fakeHost{darwin: true, keychain: map[string]string{ClaudeService: claudeCreds("at-1", later)}},
			wantToken: "at-1", wantSource: SourceClaude, wantExp: later.Truncate(time.Millisecond)},
		{name: "claude code's credentials file", h: fakeHost{files: map[string]string{credFile: claudeCreds("at-2", later)}},
			wantToken: "at-2", wantSource: SourceClaude, wantExp: later.Truncate(time.Millisecond)},
		{name: "expired login", h: fakeHost{darwin: true, keychain: map[string]string{ClaudeService: claudeCreds("at", now.Add(-time.Minute))}},
			wantErr: "expired"},
		{name: "nearly expired login", h: fakeHost{darwin: true, keychain: map[string]string{ClaudeService: claudeCreds("at", now.Add(2*time.Minute))}},
			wantErr: "expired"},
		{name: "nothing", h: fakeHost{darwin: true}, wantErr: "no Claude login"},
		{name: "broken credentials", h: fakeHost{darwin: true, keychain: map[string]string{ClaudeService: "{"}}, wantErr: "read Claude Code's login"},
		{name: "credentials without a token", h: fakeHost{darwin: true, keychain: map[string]string{ClaudeService: `{"claudeAiOauth":{}}`}}, wantErr: "no access token"},
		{name: "blank env is unset", h: fakeHost{env: map[string]string{EnvToken: "  "}, files: map[string]string{"/home/u/.sax/claude-token": "sk-ant-oat01-file"}},
			wantToken: "sk-ant-oat01-file", wantSource: SourceSaved},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l, err := Find(tt.h.host())
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				if strings.Contains(err.Error(), "r-secret") {
					t.Fatalf("error leaks a secret: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if l.Token != tt.wantToken || l.Source != tt.wantSource || !l.Expires.Equal(tt.wantExp) {
				t.Fatalf("got %q %q %v, want %q %q %v", l.Token, l.Source, l.Expires, tt.wantToken, tt.wantSource, tt.wantExp)
			}
		})
	}
}

func TestLoginString(t *testing.T) {
	l := Login{Token: "sk-secret", Source: SourceClaude, Expires: now.Add(90 * time.Minute)}
	s := l.Describe(now)
	if strings.Contains(s, "sk-secret") || !strings.Contains(s, "1h30m") || !strings.Contains(s, "setup-token") {
		t.Fatalf("Describe = %q", s)
	}
	if s := (Login{Token: "x", Source: SourceSaved}).Describe(now); strings.Contains(s, "setup-token") || !strings.Contains(s, "saved") {
		t.Fatalf("Describe = %q", s)
	}
}

func TestSave(t *testing.T) {
	h := fakeHost{}
	if err := Save(h.host(), "  sk-ant-oat01-new\n"); err != nil {
		t.Fatal(err)
	}
	if h.saved["token"] != "sk-ant-oat01-new" {
		t.Fatalf("saved %q", h.saved["token"])
	}
	for _, bad := range []string{"", "  ", "two words", "a\nb"} {
		if err := Save(h.host(), bad); err == nil {
			t.Fatalf("Save(%q) accepted", bad)
		}
	}
	h.saveErr = errors.New("locked")
	if err := Save(h.host(), "tok"); err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("err = %v", err)
	}
}

func TestSetup(t *testing.T) {
	s := Setup(Login{Token: "sk-ant-oat01-real", Source: SourceSaved})
	if s.Cred.Host != APIHost || s.Cred.Port != 443 || s.Cred.Header != "Authorization" || s.Cred.Value != "Bearer sk-ant-oat01-real" {
		t.Fatalf("cred = %+v", s.Cred)
	}
	env := strings.Join(s.Env, " ")
	if strings.Contains(env, "real") || !strings.Contains(env, EnvToken+"="+Placeholder) || !strings.Contains(env, "DISABLE_AUTOUPDATER=1") {
		t.Fatalf("env = %v", s.Env)
	}
	if len(s.Allow) != 1 || s.Allow[0] != "@"+Preset {
		t.Fatalf("allow = %v", s.Allow)
	}
	if string(s.Config) != `{"hasCompletedOnboarding":true}` {
		t.Fatalf("config = %s", s.Config)
	}
}

func TestApply(t *testing.T) {
	s := Setup(Login{Token: "tok"})
	in := sandbox.Options{Name: "sb", Allow: []string{"github.com"}, Env: []string{EnvToken + "=mine"},
		Creds: []sandbox.Cred{{Host: "api.github.com", Port: 443}}}
	out, err := s.Apply(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Creds) != 1 || len(in.Allow) != 1 || len(in.Env) != 1 || in.HomeFiles != nil {
		t.Fatalf("Apply changed its input: %+v", in)
	}
	if len(out.Creds) != 2 || out.Creds[1].Value != "Bearer tok" || out.Allow[1] != "@claude" {
		t.Fatalf("out = %+v", out)
	}
	if out.Env[len(out.Env)-1] != EnvToken+"=mine" {
		t.Fatalf("the user's -e must come last (and win): %v", out.Env)
	}
	if len(out.HomeFiles) != 1 || out.HomeFiles[0].Name != ".claude.json" || out.HomeFiles[0].Mode != 0o600 {
		t.Fatalf("home files = %+v", out.HomeFiles)
	}
	in.Creds = append(in.Creds, sandbox.Cred{Host: APIHost, Port: 443})
	if _, err := s.Apply(in); err == nil {
		t.Fatal("a second credential for the API accepted")
	}
}

func TestWriteTokenFile(t *testing.T) {
	home := t.TempDir()
	if err := writeTokenFile(home, "tok"); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(home, tokenFile)
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("stat %v %v", st, err)
	}
	h := fakeHost{}
	host := h.host()
	host.ReadFile, host.Home = os.ReadFile, home
	l, err := Find(host)
	if err != nil || l.Token != "tok" || l.Source != SourceSaved {
		t.Fatalf("Find = %+v %v", l, err)
	}
}

func TestDefaultHost(t *testing.T) {
	h := DefaultHost()
	if h.Getenv == nil || h.Keychain == nil || h.ReadFile == nil || h.Store == nil || h.Now == nil {
		t.Fatal("DefaultHost leaves a func nil")
	}
}
