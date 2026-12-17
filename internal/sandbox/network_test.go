package sandbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestCreateNetwork(t *testing.T) {
	f := newFake()
	creds := []Cred{{Host: "api.anthropic.com", Port: 443, Header: "Authorization", Value: "Bearer s"}}
	n, err := CreateNetwork(context.Background(), f, "cc", []string{"*"}, creds)
	if err != nil {
		t.Fatal(err)
	}
	opts := f.networks["sax-sandbox-cc"]
	if n.Name != "sax-sandbox-cc" || n.Proxy != "172.30.0.1:3128" || opts.Options[OptEgressCreds] != "api.anthropic.com:443" ||
		opts.Options[OptEgressAllow] != "*,api.anthropic.com:443" || opts.Labels[LabelName] != "cc" || len(f.containers) != 0 {
		t.Fatalf("network %+v, options %+v", n, opts)
	}
	args := strings.Join(n.DockerArgs(), " ")
	for _, want := range []string{"--network sax-sandbox-cc", "-e HTTPS_PROXY=http://172.30.0.1:3128", ":" + caCertPath + ":ro", "-e NODE_EXTRA_CA_CERTS=" + caCertPath} {
		if !strings.Contains(args, want) {
			t.Errorf("args lack %q: %s", want, args)
		}
	}
	if strings.Contains(args, "Bearer") {
		t.Fatal("the secret must not be in the args")
	}
}

func TestCreateNetworkWithoutCreds(t *testing.T) {
	n, err := CreateNetwork(context.Background(), newFake(), "open", []string{"@npm"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if args := n.DockerArgs(); slices.Contains(args, "-v") {
		t.Fatalf("no CA without creds: %v", args)
	}
}

func TestCreateNetworkRefusals(t *testing.T) {
	if _, err := CreateNetwork(context.Background(), newFake(), "bad name", nil, nil); err == nil {
		t.Fatal("bad name accepted")
	}
	if _, err := CreateNetwork(context.Background(), newFake(), "x", []string{"@nope"}, nil); err == nil {
		t.Fatal("unknown preset accepted")
	}
	f := newFake()
	f.credErr = errors.New("no proxy")
	if _, err := CreateNetwork(context.Background(), f, "x", nil, []Cred{{Host: "a.com", Port: 443, Header: "Authorization", Value: "v"}}); err == nil {
		t.Fatal("cred failure ignored")
	}
	if _, ok := f.networks["sax-sandbox-x"]; ok {
		t.Fatal("a failed network must be removed")
	}
}
