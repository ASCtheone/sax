package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/mount"
)

func fakeEnv(vars map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := vars[k]; return v, ok }
}

func fakeFiles(files map[string]string) func(string) ([]byte, error) {
	return func(p string) ([]byte, error) {
		if b, ok := files[p]; ok {
			return []byte(b), nil
		}
		return nil, fs.ErrNotExist
	}
}

func TestParseCred(t *testing.T) {
	env := fakeEnv(map[string]string{"GH_TOKEN": "ghp_1", "KEY": "k-2", "EMPTY": ""})
	files := fakeFiles(map[string]string{"/s/tok": "t-3\n"})
	tests := map[string]Cred{
		"api.github.com=env:GH_TOKEN":                {Host: "api.github.com", Port: 443, Header: "Authorization", Value: "Bearer ghp_1"},
		"api.anthropic.com=env:KEY,header=x-api-key": {Host: "api.anthropic.com", Port: 443, Header: "x-api-key", Value: "k-2"},
		"git.test:8443=file:/s/tok,scheme=token":     {Host: "git.test", Port: 8443, Header: "Authorization", Value: "token t-3"},
		"api.test=env:KEY,scheme=":                   {Host: "api.test", Port: 443, Header: "Authorization", Value: "k-2"},
		"API.Test=env:KEY,header=X-Key,scheme=Basic": {Host: "api.test", Port: 443, Header: "X-Key", Value: "Basic k-2"},
		"[2001:db8::1]:443=env:KEY":                  {Host: "2001:db8::1", Port: 443, Header: "Authorization", Value: "Bearer k-2"},
	}
	for spec, want := range tests {
		got, err := ParseCred(spec, env, files)
		if err != nil || got != want {
			t.Errorf("%s: %+v %v, want %+v", spec, got, err, want)
		}
	}
	for _, bad := range []string{
		"", "api.test", "=env:KEY", "api.test=KEY", "api.test=literal:x", "api.test=env:NOPE", "api.test=env:EMPTY",
		"api.test=file:/nope", "api.test=env:KEY,colour=red", "api.test:0=env:KEY", "api.test:x=env:KEY",
		"a b=env:KEY", "api.test=env:KEY,header=Bad Header", "http://api.test=env:KEY",
	} {
		if _, err := ParseCred(bad, env, files); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	// an error names the variable, never a value
	_, err := ParseCred("api.test=env:GH_TOKEN,colour=red", env, files)
	if err == nil || strings.Contains(err.Error(), "ghp_1") {
		t.Errorf("error %v", err)
	}
}

func TestCredTargets(t *testing.T) {
	c := []Cred{{Host: "a.test", Port: 443}, {Host: "2001:db8::1", Port: 8443}}
	if got := credTargets(c); got != "a.test:443,[2001:db8::1]:8443" {
		t.Errorf("%q", got)
	}
}

func TestRunWithCreds(t *testing.T) {
	f := newFake()
	f.images["alpine"] = true
	o := baseOptions()
	o.Detach = true
	o.Creds = []Cred{{Host: "api.github.com", Port: 443, Header: "Authorization", Value: "Bearer s3cret"}}
	if _, err := Run(context.Background(), f, o, nil, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	n := f.networks["sax-sandbox-sb"]
	if n.Options[OptEgressCreds] != "api.github.com:443" || !strings.Contains(n.Options[OptEgressAllow], "api.github.com:443") {
		t.Fatalf("network options %v", n.Options)
	}
	if f.credNet != "sax-sandbox-sb" || len(f.creds) != 1 || f.creds[0].Value != "Bearer s3cret" {
		t.Fatalf("engine got %q %+v", f.credNet, f.creds)
	}
	c := f.containers["sb"]
	for _, kv := range c.Config.Env {
		if strings.Contains(kv, "s3cret") {
			t.Fatalf("the secret is in the container's env: %s", kv)
		}
	}
	for _, want := range []string{"SSL_CERT_FILE=" + caBundlePath, "REQUESTS_CA_BUNDLE=" + caBundlePath,
		"GIT_SSL_CAINFO=" + caBundlePath, "CURL_CA_BUNDLE=" + caBundlePath, "NODE_EXTRA_CA_CERTS=" + caCertPath} {
		if !slices.Contains(c.Config.Env, want) {
			t.Errorf("env lacks %s", want)
		}
	}
	for _, want := range []mount.Mount{
		{Type: mount.TypeBind, Source: "/var/lib/sax/networks/egress/n1/ca.pem", Target: caCertPath, ReadOnly: true},
		{Type: mount.TypeBind, Source: "/var/lib/sax/networks/egress/n1/bundle.pem", Target: caBundlePath, ReadOnly: true},
	} {
		if !slices.Contains(c.HostConfig.Mounts, want) {
			t.Errorf("mounts %+v lack %+v", c.HostConfig.Mounts, want)
		}
	}
}

func TestRunCredsFailureRemovesNetwork(t *testing.T) {
	f := newFake()
	f.images["alpine"] = true
	f.credErr = errors.New("engine says no")
	o := baseOptions()
	o.Detach = true
	o.Creds = []Cred{{Host: "a.test", Port: 443, Header: "Authorization", Value: "x"}}
	if _, err := Run(context.Background(), f, o, nil, &bytes.Buffer{}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "engine says no") {
		t.Fatalf("%v", err)
	}
	if len(f.networks) != 0 || len(f.containers) != 0 {
		t.Fatalf("left behind: %v %v", f.networks, f.containers)
	}
}

// The real client calls PUT /sax/networks/{name}/credentials over the
// engine's own connection.
func TestEngineCredentials(t *testing.T) {
	var got struct {
		Credentials []Cred
	}
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.Method + " " + r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&got)
		if strings.Contains(r.URL.Path, "old") {
			http.Error(w, `{"message":"page not found"}`, http.StatusNotFound)
			return
		}
		if strings.Contains(r.URL.Path, "bad") {
			w.WriteHeader(http.StatusBadRequest)
			io := `{"message":"network bad has no credential hosts"}`
			w.Write([]byte(io))
			return
		}
		json.NewEncoder(w).Encode(CAFiles{CACert: "PEM", CAFile: "/ca", BundleFile: "/bundle"})
	}))
	defer srv.Close()
	dial := func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}
	creds := []Cred{{Host: "a.test", Port: 443, Header: "Authorization", Value: "Bearer x"}}
	files, err := putCredentials(context.Background(), dial, "sax-sandbox-sb", creds)
	if err != nil || files.BundleFile != "/bundle" || path != "PUT /sax/networks/sax-sandbox-sb/credentials" || got.Credentials[0].Value != "Bearer x" {
		t.Fatalf("%+v %v %q %+v", files, err, path, got)
	}
	if _, err := putCredentials(context.Background(), dial, "old", creds); err == nil || !strings.Contains(err.Error(), "update") {
		t.Errorf("old engine: %v", err)
	}
	if _, err := putCredentials(context.Background(), dial, "bad", creds); err == nil || !strings.Contains(err.Error(), "no credential hosts") {
		t.Errorf("refused: %v", err)
	}
}
