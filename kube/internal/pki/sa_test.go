package pki

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServiceAccountKey(t *testing.T) {
	p := New(t.TempDir())
	if err := p.Ensure([]string{"10.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	key, err := p.ServiceAccountKey()
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(p.Dir, SAKey)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the key's file: %v %v", fi, err)
	}
	// kept across starts
	if err := p.Ensure([]string{"10.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	again, err := p.ServiceAccountKey()
	if err != nil || !again.Equal(key) {
		t.Fatalf("the key changed: %v", err)
	}
	// another control-plane server gets the same key
	pem, err := p.SAKeyPEM()
	if err != nil {
		t.Fatal(err)
	}
	q := New(t.TempDir())
	if err := q.InstallSAKey(pem); err != nil {
		t.Fatal(err)
	}
	if err := q.InstallSAKey(pem); err != nil {
		t.Fatalf("the same key again: %v", err)
	}
	if got, err := q.ServiceAccountKey(); err != nil || !got.Equal(key) {
		t.Fatalf("installed key: %v", err)
	}
	// not a key; another cluster's
	if err := q.InstallSAKey([]byte("nope")); err == nil {
		t.Fatal("garbage installed")
	}
	other := New(t.TempDir())
	if err := other.Ensure(nil); err != nil {
		t.Fatal(err)
	}
	otherPEM, _ := other.SAKeyPEM()
	if err := q.InstallSAKey(otherPEM); err == nil || !strings.Contains(err.Error(), "another") {
		t.Fatalf("another cluster's key: %v", err)
	}
	if _, err := New(t.TempDir()).ServiceAccountKey(); err == nil {
		t.Fatal("no key: no error")
	}
}
