// Package claudelogin finds the host's Claude Code login for a sandbox
// and sets the sandbox up to use it without ever holding it: the
// engine's egress proxy adds the token to requests to api.anthropic.com,
// and Claude Code in the sandbox only has a placeholder.
package claudelogin

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/asc/sax/internal/sandbox"
)

const (
	// EnvToken is the variable Claude Code reads an OAuth token from
	// (claude setup-token makes one that lasts a year).
	EnvToken = "CLAUDE_CODE_OAUTH_TOKEN"
	// Placeholder is the sandbox's token: Claude Code sends it, the
	// proxy replaces it.
	Placeholder = "sk-ant-oat01-sax-proxy"
	// APIHost gets the token.
	APIHost = "api.anthropic.com"
	// Preset is the sandbox preset of Claude Code's hosts.
	Preset = "claude"
	// SaxService is the Keychain item sax cm claude login saves a token in.
	SaxService = "sax-claude-token"
	// ClaudeService is Claude Code's own Keychain item.
	ClaudeService = "Claude Code-credentials"
	// tokenFile is the saved token where there is no Keychain, under $HOME.
	tokenFile = ".sax/claude-token"
	// claudeCredFile is Claude Code's login where there is no Keychain.
	claudeCredFile = ".claude/.credentials.json"
	// minLeft is how long a login must still last to be used.
	minLeft = 5 * time.Minute
)

// Where a login came from.
const (
	SourceEnv    = "$" + EnvToken
	SourceSaved  = "saved token (sax cm claude login)"
	SourceClaude = "Claude Code's login"
)

// Host is where logins are read and saved; DefaultHost is this machine.
type Host struct {
	Getenv   func(string) string
	Keychain func(service string) ([]byte, error) // a generic password's value
	ReadFile func(string) ([]byte, error)
	Store    func(token string) error
	Home     string
	Now      func() time.Time
}

// Login is a token and where it came from; Expires is zero for one that
// lasts (a setup-token).
type Login struct {
	Token   string
	Source  string
	Expires time.Time
}

// Describe says where the login came from and, for a short one, how
// long it lasts. It never shows the token.
func (l Login) Describe(now time.Time) string {
	if l.Expires.IsZero() {
		return "Claude login: " + l.Source
	}
	left := strings.TrimSuffix(l.Expires.Sub(now).Round(time.Minute).String(), "0s")
	return fmt.Sprintf("Claude login: %s, valid for %s more (for longer runs: claude setup-token, then sax cm claude login)", l.Source, left)
}

var tokenRE = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]+$`)

// Find returns the login a sandbox should use: $CLAUDE_CODE_OAUTH_TOKEN,
// else the token sax cm claude login saved, else Claude Code's own
// login (its access token, which lasts hours: Claude Code on this
// machine refreshes it, sax doesn't).
func Find(h Host) (Login, error) {
	if t := strings.TrimSpace(h.Getenv(EnvToken)); t != "" {
		return Login{Token: t, Source: SourceEnv}, nil
	}
	if t := saved(h); t != "" {
		return Login{Token: t, Source: SourceSaved}, nil
	}
	data, err := h.Keychain(ClaudeService)
	if err != nil {
		if data, err = h.ReadFile(filepath.Join(h.Home, claudeCredFile)); err != nil {
			return Login{}, errors.New("no Claude login: log in with claude on this machine, or run claude setup-token and save the token with sax cm claude login")
		}
	}
	return claudeLogin(data, h.Now())
}

func saved(h Host) string {
	if b, err := h.Keychain(SaxService); err == nil {
		if t := strings.TrimSpace(string(b)); t != "" {
			return t
		}
	}
	if b, err := h.ReadFile(filepath.Join(h.Home, tokenFile)); err == nil {
		return strings.TrimSpace(string(b))
	}
	return ""
}

// claudeLogin reads Claude Code's credentials: only the access token is
// used, never the refresh token.
func claudeLogin(data []byte, now time.Time) (Login, error) {
	var c struct {
		OAuth struct {
			AccessToken string `json:"accessToken"`
			ExpiresAt   int64  `json:"expiresAt"`
		} `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return Login{}, errors.New("read Claude Code's login: it isn't the JSON Claude Code writes")
	}
	if c.OAuth.AccessToken == "" {
		return Login{}, errors.New("Claude Code's login has no access token: log in with claude again")
	}
	l := Login{Token: c.OAuth.AccessToken, Source: SourceClaude}
	if c.OAuth.ExpiresAt > 0 {
		l.Expires = time.UnixMilli(c.OAuth.ExpiresAt)
		if l.Expires.Sub(now) < minLeft {
			return Login{}, errors.New("Claude Code's login has expired: run claude once on this machine to refresh it, or save a setup-token with sax cm claude login")
		}
	}
	return l, nil
}

// Save checks token and saves it for later sandboxes.
func Save(h Host, token string) error {
	token = strings.TrimSpace(token)
	if !tokenRE.MatchString(token) {
		return errors.New("that isn't a token: paste the one claude setup-token prints")
	}
	if err := h.Store(token); err != nil {
		return fmt.Errorf("save the token: %w", err)
	}
	return nil
}

// Sandbox is what a sandbox needs to use a login.
type Sandbox struct {
	Cred   sandbox.Cred // the proxy adds the token
	Env    []string     // Claude Code's placeholder
	Allow  []string     // Claude Code's hosts
	Config []byte       // ~/.claude.json: onboarding done
}

// Setup is l for a sandbox.
func Setup(l Login) Sandbox {
	return Sandbox{
		Cred:   sandbox.Cred{Host: APIHost, Port: 443, Header: "Authorization", Value: "Bearer " + l.Token},
		Env:    []string{EnvToken + "=" + Placeholder, "DISABLE_AUTOUPDATER=1"},
		Allow:  []string{"@" + Preset},
		Config: []byte(`{"hasCompletedOnboarding":true}`),
	}
}

// Apply returns o using s: the proxy's credential, Claude Code's hosts,
// the placeholder (before o's own -e, which wins) and its config. o
// must not already have a credential for the API.
func (s Sandbox) Apply(o sandbox.Options) (sandbox.Options, error) {
	for _, c := range o.Creds {
		if c.Host == s.Cred.Host && c.Port == s.Cred.Port {
			return o, fmt.Errorf("--claude adds %s's credential: drop the --cred for it", APIHost)
		}
	}
	out := o
	out.Creds = append(slices.Clone(o.Creds), s.Cred)
	out.Allow = append(slices.Clone(o.Allow), s.Allow...)
	out.Env = append(slices.Clone(s.Env), o.Env...)
	out.HomeFiles = append(slices.Clone(o.HomeFiles), sandbox.HomeFile{Name: ".claude.json", Data: s.Config, Mode: 0o600})
	return out, nil
}
