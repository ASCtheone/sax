package testcluster

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"

	"github.com/asc/sax/kube/internal/apiserver"
	"github.com/asc/sax/kube/internal/controller"
	"github.com/asc/sax/kube/internal/replica"
	"github.com/asc/sax/kube/internal/store"
)

// StartHA serves a cluster of n API servers on one replicated store, each
// server with its own replica, until the test ends; it returns a client
// to each.
func StartHA(t testing.TB, n int) []kubernetes.Interface {
	t.Helper()
	trs := make([]*replica.HTTP, n)
	members := make([]replica.Member, n)
	for i := range trs {
		id := uint64(i + 1)
		trs[i] = replica.NewHTTP(id, http.DefaultClient, t.Logf)
		peer := httptest.NewServer(trs[i])
		t.Cleanup(peer.Close)
		members[i] = replica.Member{ID: id, URL: peer.URL}
	}
	reps := make([]*replica.Replica, n)
	for i := range reps {
		dir := t.TempDir()
		st, err := store.Open(filepath.Join(dir, "k.db"))
		if err != nil {
			t.Fatal(err)
		}
		r, err := replica.Start(replica.Config{ID: members[i].ID, Dir: dir, Store: st, Transport: trs[i],
			Bootstrap: members, Tick: 10 * time.Millisecond, Logf: t.Logf})
		if err != nil {
			t.Fatal(err)
		}
		trs[i].SetReceiver(r)
		reps[i] = r
		t.Cleanup(func() { trs[i].Close(); r.Close() })
	}
	waitLeader(t, reps)
	clients := make([]kubernetes.Interface, n)
	for i, r := range reps {
		srv := apiserver.New(r, apiserver.Build{Version: "v0.0.0-test"})
		if i == 0 {
			if err := srv.Init(); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		synced := make(chan struct{})
		go func() { srv.SyncCRDs(ctx, func(string, ...any) {}); close(synced) }()
		l := apiserver.NewPipeListener()
		served := make(chan error, 1)
		go func() { served <- apiserver.Serve(ctx, l, &http.Server{Handler: srv.Handler()}) }()
		t.Cleanup(func() { cancel(); <-served; <-synced })
		c, err := kubernetes.NewForConfig(controller.Config(l.DialContext))
		if err != nil {
			t.Fatal(err)
		}
		clients[i] = c
	}
	return clients
}

func waitLeader(t testing.TB, reps []*replica.Replica) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		lead := reps[0].Leader()
		agreed := lead != 0
		for _, r := range reps {
			agreed = agreed && r.Leader() == lead
		}
		if agreed {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(fmt.Errorf("no leader"))
		}
		time.Sleep(10 * time.Millisecond)
	}
}
