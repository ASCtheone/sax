package join

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asc/sax/kube/internal/pki"
)

type fakeCluster struct {
	*pki.PKI
	cluster string
	mu      sync.Mutex
	members []Member
	fail    error
}

func (c *fakeCluster) ClusterID() string { return c.cluster }

func (c *fakeCluster) AddMember(_ context.Context, m Member) ([]Member, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fail != nil {
		return nil, c.fail
	}
	c.members = append(c.members, m)
	return append([]Member(nil), c.members...), nil
}

func TestJoinControlPlane(t *testing.T) {
	f := newFixture(t)
	cl := &fakeCluster{PKI: f.certs, cluster: "c1", members: []Member{{ID: 1, URL: "https://10.0.0.1:6443"}}}
	mux := http.NewServeMux()
	mux.Handle(CAPath, Handler(f.tokens, f.certs, t.Logf))
	mux.Handle(ControlPlanePath, ControlPlaneHandler(f.tokens, cl, t.Logf))
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = f.srv.TLS
	srv.StartTLS()
	defer srv.Close()
	ctx := context.Background()
	cp, _ := f.tokens.CreateControlPlane(time.Hour)
	node, _ := f.tokens.Create(time.Hour)
	if !f.tokens.Valid(cp) || f.tokens.ValidControlPlane(node) {
		t.Fatal("token kinds")
	}

	res, err := Client{Server: srv.URL, Token: cp.String(), CAHash: f.hash}.JoinControlPlane(ctx, 2, "https://10.0.0.2:6443")
	if err != nil {
		t.Fatal(err)
	}
	key, _ := f.certs.CAKeyPEM()
	if res.CAKey != string(key) || res.Cluster != "c1" || len(res.Members) != 2 || res.Members[1] != (Member{ID: 2, URL: "https://10.0.0.2:6443"}) {
		t.Fatalf("response = %d members, key sent %v", len(res.Members), res.CAKey == string(key))
	}
	// the service-account signing key too, so that every server's tokens
	// are good on the others
	if saKey, _ := f.certs.SAKeyPEM(); res.SAKey == "" || res.SAKey != string(saKey) {
		t.Fatal("the service-account key isn't sent")
	}
	for name, tc := range map[string]struct {
		c   Client
		id  uint64
		url string
	}{
		"a node token": {Client{Server: srv.URL, Token: node.String(), CAHash: f.hash}, 3, "https://10.0.0.3:6443"},
		"no token":     {Client{Server: srv.URL, CAHash: f.hash}, 3, "https://10.0.0.3:6443"},
		"id 0":         {Client{Server: srv.URL, Token: cp.String(), CAHash: f.hash}, 0, "https://10.0.0.3:6443"},
		"http":         {Client{Server: srv.URL, Token: cp.String(), CAHash: f.hash}, 3, "http://10.0.0.3:6443"},
		"no port":      {Client{Server: srv.URL, Token: cp.String(), CAHash: f.hash}, 3, "https://10.0.0.3"},
		"a path":       {Client{Server: srv.URL, Token: cp.String(), CAHash: f.hash}, 3, "https://10.0.0.3:6443/x"},
		"wrong pin":    {Client{Server: srv.URL, Token: cp.String(), CAHash: "sha256:00"}, 3, "https://10.0.0.3:6443"},
	} {
		if _, err := tc.c.JoinControlPlane(ctx, tc.id, tc.url); err == nil {
			t.Errorf("%s: joined", name)
		}
	}
	adminTLS, err := f.certs.AdminTLS()
	if err != nil {
		t.Fatal(err)
	}
	admin := Client{Server: srv.URL, HTTP: &http.Client{Transport: &http.Transport{TLSClientConfig: adminTLS}}}
	if _, err := admin.JoinControlPlane(ctx, 4, "https://10.0.0.4:6443/"); err != nil {
		t.Errorf("admin: %v", err)
	}
	cl.fail = errors.New("no quorum")
	if _, err := admin.JoinControlPlane(ctx, 5, "https://10.0.0.5:6443"); err == nil || !strings.Contains(err.Error(), "no quorum") {
		t.Errorf("a failed add: %v", err)
	}
	resp, err := admin.HTTP.Get(srv.URL + ControlPlanePath)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET = %d", resp.StatusCode)
	}
	bad, _ := http.NewRequest(http.MethodPost, srv.URL+ControlPlanePath, strings.NewReader("{"))
	resp, err = admin.HTTP.Do(bad)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad JSON = %d", resp.StatusCode)
	}
}
