package testcluster

import (
	"context"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
)

const haCRD = `{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition",
"metadata":{"name":"widgets.example.com"},
"spec":{"group":"example.com","scope":"Namespaced","names":{"plural":"widgets","kind":"Widget"},
"versions":[{"name":"v1","served":true,"storage":true,"schema":{"openAPIV3Schema":{"type":"object","x-kubernetes-preserve-unknown-fields":true}}}]}}`

// raw sends a JSON request to a server.
func raw(ctx context.Context, c kubernetes.Interface, verb, path, body string) ([]byte, error) {
	req := c.CoreV1().RESTClient().Verb(verb).AbsPath(path).SetHeader("Content-Type", "application/json")
	if body != "" {
		req = req.Body([]byte(body))
	}
	return req.DoRaw(ctx)
}

// A CRD made through one server of three on Raft is served by the others,
// which learn of it from the replicated store; deleting it ends that.
func TestCRDsOnRaft(t *testing.T) {
	cs := StartHA(t, 3)
	ctx := context.Background()
	if _, err := raw(ctx, cs[0], "POST", "/apis/apiextensions.k8s.io/v1/customresourcedefinitions", haCRD); err != nil {
		t.Fatal(err)
	}
	until := func(ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("timed out")
			}
		}
	}
	for _, c := range cs[1:] {
		until(func() bool {
			b, err := raw(ctx, c, "GET", "/apis/example.com/v1", "")
			return err == nil && strings.Contains(string(b), `"widgets"`)
		})
	}
	w := `{"apiVersion":"example.com/v1","kind":"Widget","metadata":{"name":"a"},"spec":{"n":1}}`
	if _, err := raw(ctx, cs[1], "POST", "/apis/example.com/v1/namespaces/default/widgets", w); err != nil {
		t.Fatal(err)
	}
	if b, err := raw(ctx, cs[2], "GET", "/apis/example.com/v1/namespaces/default/widgets/a", ""); err != nil || !strings.Contains(string(b), `"n":1`) {
		t.Fatalf("on the third server: %s %v", b, err)
	}
	if _, err := raw(ctx, cs[2], "DELETE", "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/widgets.example.com", ""); err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		until(func() bool {
			_, err := raw(ctx, c, "GET", "/apis/example.com/v1", "")
			return err != nil
		})
	}
}
