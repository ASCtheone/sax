package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/asc/sax/engine/errs"
	"github.com/asc/sax/engine/ports"
)

type takeoverBackend struct {
	fakeBackend
	ref, from string
	err       error
}

func (b *takeoverBackend) TakeoverPorts(_ context.Context, ref, from string) ([]ports.Mapping, error) {
	b.ref, b.from = ref, from
	if b.err != nil {
		return nil, b.err
	}
	return []ports.Mapping{{ContainerID: ref, Proto: "tcp", HostIP: "0.0.0.0", HostPort: 8080, ContainerPort: 80}}, nil
}

func baseBackend() fakeBackend {
	return fakeBackend{fakeImages: &fakeImages{}, fakeContainers: &fakeContainers{}, fakeNetworks: &fakeNetworks{}, fakePorts: &fakePorts{}}
}

func TestTakeoverPortsEndpoint(t *testing.T) {
	cases := []struct {
		name     string
		backend  Backend
		path     string
		code     int
		contains string
	}{
		{"moves", &takeoverBackend{fakeBackend: baseBackend()}, "/sax/containers/new/ports/takeover?from=old", 200, `"container":"new"`},
		{"needs from", &takeoverBackend{fakeBackend: baseBackend()}, "/sax/containers/new/ports/takeover", 400, "from"},
		{"conflict", &takeoverBackend{fakeBackend: baseBackend(), err: errs.Conflict("old publishes no ports")}, "/sax/containers/new/ports/takeover?from=old", 409, "no ports"},
		{"unsupported backend", baseBackend(), "/sax/containers/new/ports/takeover?from=old", 404, "not implemented"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer(tc.backend)
			rec := do(t, s, http.MethodPost, tc.path)
			if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.contains) {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			if b, ok := tc.backend.(*takeoverBackend); ok && tc.code == 200 && (b.ref != "new" || b.from != "old") {
				t.Fatalf("backend got %q from %q", b.ref, b.from)
			}
		})
	}
}
