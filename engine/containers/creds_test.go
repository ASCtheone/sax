package containers

import (
	"context"
	"os"
	"testing"

	"github.com/moby/moby/api/types/network"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

var _ api.CredentialBackend = (*Manager)(nil)

func TestSetNetworkCredentials(t *testing.T) {
	m, _ := newTestManager(t, newFakeRuntime())
	ctx := context.Background()
	if _, err := m.NetworkCreate(ctx, network.CreateRequest{Name: "sbx", Internal: true,
		Options: map[string]string{"sax.egress.allow": "", "sax.egress.creds": "api.test"}}); err != nil {
		t.Fatal(err)
	}
	resp, err := m.SetNetworkCredentials(ctx, "sbx", api.CredentialsRequest{Credentials: []api.SandboxCredential{
		{Host: "api.test", Port: 443, Header: "Authorization", Value: "Bearer x"}}})
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(resp.CAFile); err != nil || string(b) != resp.CACert {
		t.Fatalf("CA file: %v", err)
	}
	if _, err := m.SetNetworkCredentials(ctx, "nope", api.CredentialsRequest{}); !errs.IsNotFound(err) {
		t.Errorf("unknown network: %v", err)
	}
}

var _ api.EgressBackend = (*Manager)(nil)

func TestEgressBackend(t *testing.T) {
	m, _ := newTestManager(t, newFakeRuntime())
	ctx := context.Background()
	if _, err := m.NetworkCreate(ctx, network.CreateRequest{Name: "sbx", Internal: true,
		Options: map[string]string{"sax.egress.allow": ""}}); err != nil {
		t.Fatal(err)
	}
	if allow, err := m.SetEgressPolicy(ctx, "sbx", "a.test"); err != nil || allow != "a.test" {
		t.Fatalf("%q %v", allow, err)
	}
	if log, err := m.EgressLog(ctx, "sbx", 0); err != nil || len(log) != 0 {
		t.Fatalf("%v %v", log, err)
	}
	_, stop, err := m.WatchEgress(ctx, "sbx")
	if err != nil {
		t.Fatal(err)
	}
	stop()
}
