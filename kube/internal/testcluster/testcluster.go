// Package testcluster is an API server in memory, for tests: a client to
// a real sax k server on a temporary store, through an in-memory
// connection.
package testcluster

import (
	"context"
	"net"
	"net/http"
	"path/filepath"
	"testing"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/asc/sax/kube/internal/apiserver"
	"github.com/asc/sax/kube/internal/controller"
	"github.com/asc/sax/kube/internal/store"
)

// Start serves a new cluster until the test ends, and is a client to it.
func Start(t testing.TB) kubernetes.Interface {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "k.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv := apiserver.New(st, apiserver.Build{Version: "v0.0.0-test"})
	if err := srv.Init(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	l := apiserver.NewPipeListener()
	served := make(chan error, 1)
	go func() { served <- apiserver.Serve(ctx, l, &http.Server{Handler: srv.Handler()}) }()
	client, err := kubernetes.NewForConfig(controller.Config(l.DialContext))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		<-served
		st.Close()
	})
	return client
}

// Cluster is a cluster served on a loopback port, for clients that dial
// on their own (exec's SPDY and WebSocket).
type Cluster struct {
	Client kubernetes.Interface
	Config *rest.Config
	Server *apiserver.Server
}

// StartTCP serves a new cluster on a loopback port, over plain HTTP,
// until the test ends.
func StartTCP(t testing.TB) *Cluster {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "k.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv := apiserver.New(st, apiserver.Build{Version: "v0.0.0-test"})
	if err := srv.Init(); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- apiserver.Serve(ctx, l, &http.Server{Handler: srv.Handler()}) }()
	conf := &rest.Config{Host: "http://" + l.Addr().String(), QPS: -1}
	client, err := kubernetes.NewForConfig(conf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		<-served
		st.Close()
	})
	return &Cluster{Client: client, Config: conf, Server: srv}
}
