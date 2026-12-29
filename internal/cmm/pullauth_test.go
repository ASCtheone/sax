package cmm

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestPullSendsRegistryAuth(t *testing.T) {
	f := newFakeEngine()
	r, _ := newRunner(t, f, "services:\n  a: {image: reg.example.com/a:1}\n  b: {image: nginx}\n")
	var asked []string
	r.Auth = func(ref string) (string, error) {
		asked = append(asked, ref)
		if strings.HasPrefix(ref, "reg.example.com/") {
			return "TOKEN", nil
		}
		return "", nil
	}
	if err := r.Pull(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for i, ref := range f.pulled {
		got[ref] = f.pullAuth[i]
	}
	if got["reg.example.com/a:1"] != "TOKEN" || got["nginx"] != "" || len(asked) != 2 {
		t.Fatalf("auth sent %v, asked %v", got, asked)
	}
}

func TestPullAuthErrorPullsAnonymously(t *testing.T) {
	f := newFakeEngine()
	r, _ := newRunner(t, f, "services:\n  a: {image: reg.example.com/a:1}\n")
	var out bytes.Buffer
	r.Out = &out
	r.Auth = func(string) (string, error) { return "", errors.New("helper gone") }
	if err := r.Pull(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if len(f.pullAuth) != 1 || f.pullAuth[0] != "" {
		t.Fatalf("auth %v", f.pullAuth)
	}
	if !strings.Contains(out.String(), "helper gone") {
		t.Fatalf("no warning: %q", out.String())
	}
}
