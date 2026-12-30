package pki

import (
	"path/filepath"
	"testing"
)

func TestInstallCA(t *testing.T) {
	src := New(filepath.Join(t.TempDir(), "pki"))
	if err := src.Ensure([]string{"10.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	ca, _ := src.CAPEM()
	key, err := src.CAKeyPEM()
	if err != nil {
		t.Fatal(err)
	}
	dst := New(filepath.Join(t.TempDir(), "pki"))
	if err := dst.InstallCA(ca, key); err != nil {
		t.Fatal(err)
	}
	if err := dst.Ensure([]string{"10.0.0.2"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := dst.CAPEM(); string(got) != string(ca) {
		t.Fatal("Ensure replaced the installed CA")
	}
	server := certOf(t, dst, ServerCert)
	if err := server.CheckSignatureFrom(certOf(t, src, CACert)); err != nil {
		t.Fatalf("the second server's certificate: %v", err)
	}
	if err := dst.InstallCA(ca, key); err != nil {
		t.Fatalf("installing the same CA again: %v", err)
	}
	other := New(filepath.Join(t.TempDir(), "pki"))
	if err := other.Ensure(nil); err != nil {
		t.Fatal(err)
	}
	oca, _ := other.CAPEM()
	okey, _ := other.CAKeyPEM()
	if err := dst.InstallCA(oca, okey); err == nil {
		t.Fatal("replaced the CA with another cluster's")
	}
	if err := dst.InstallCA(ca, okey); err == nil {
		t.Fatal("installed a CA with the wrong key")
	}
	if _, err := New(t.TempDir()).CAKeyPEM(); err == nil {
		t.Fatal("a CA key where there is none")
	}
}
