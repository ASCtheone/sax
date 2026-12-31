package kctl_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/asc/sax/internal/kctl"
	"github.com/asc/sax/internal/kctl/kctltest"
)

func client(f *kctltest.Fake) kctl.Client {
	return kctl.Client{Runner: f, Target: kctl.Target{Kubeconfig: "/k/config", Context: "lab"}}
}

func TestSelectorArgs(t *testing.T) {
	cases := []struct {
		s    kctl.Selector
		want string
	}{
		{kctl.Selector{}, ""},
		{kctl.Selector{Name: "web", Namespace: "shop"}, "web --namespace shop"},
		{kctl.Selector{AllNamespaces: true, Namespace: "x", Labels: "a=b", Fields: "status.phase=Running"},
			"--all-namespaces --selector a=b --field-selector status.phase=Running"},
	}
	for _, c := range cases {
		if got := strings.Join(c.s.Args(), " "); got != c.want {
			t.Errorf("%+v: %q, want %q", c.s, got, c.want)
		}
	}
	if got := (kctl.Target{}).Flags(); len(got) != 0 {
		t.Errorf("empty target flags %v", got)
	}
}

func TestGet(t *testing.T) {
	f := (&kctltest.Fake{}).
		On("get pods", `{"kind":"List","items":[{"kind":"Pod","metadata":{"name":"a","namespace":"n"}},{"kind":"Pod","metadata":{"name":"b","namespace":"n"}}]}`, "").
		On("get pod/a", `{"kind":"Pod","apiVersion":"v1","metadata":{"name":"a","namespace":"n"},"status":{"phase":"Running"}}`, "").
		On("get nodes", `{"kind":"NodeList","items":[]}`, "")
	c := client(f)
	ctx := context.Background()
	objs, err := c.Get(ctx, "pods", kctl.Selector{Namespace: "n", Labels: "app=x"})
	if err != nil || len(objs) != 2 || objs[1].Ref() != "Pod/n/b" {
		t.Fatalf("list: %v %+v", err, objs)
	}
	one, err := c.Get(ctx, "pod/a", kctl.Selector{})
	if err != nil || len(one) != 1 {
		t.Fatalf("one: %v %+v", err, one)
	}
	var p kctl.Pod
	if err := one[0].Into(&p); err != nil || p.Status.Phase != "Running" {
		t.Fatalf("into: %v %+v", err, p)
	}
	b, _ := one[0].MarshalJSON()
	if !bytes.Contains(b, []byte(`"phase":"Running"`)) {
		t.Errorf("marshal lost the body: %s", b)
	}
	if b, _ := (kctl.Object{Kind: "Pod"}).MarshalJSON(); !bytes.Contains(b, []byte(`"kind":"Pod"`)) {
		t.Errorf("marshal header: %s", b)
	}
	if objs, err := c.Get(ctx, "nodes", kctl.Selector{}); err != nil || len(objs) != 0 {
		t.Fatalf("empty list: %v %v", err, objs)
	}
	want := []string{
		"get pods --output json --namespace n --selector app=x --kubeconfig /k/config --context lab",
		"get pod/a --output json --kubeconfig /k/config --context lab",
		"get nodes --output json --kubeconfig /k/config --context lab",
	}
	if got := f.Lines(); !slices.Equal(got, want) {
		t.Errorf("calls\n%q\nwant\n%q", got, want)
	}
	if _, err := c.Get(ctx, "pods", kctl.Selector{Name: "a", Labels: "x=y"}); err == nil {
		t.Error("name and selector: no error")
	}
	if err := (kctl.Object{Kind: "Pod", Raw: []byte("{")}).Into(&p); err == nil {
		t.Error("bad raw: no error")
	}
}

func TestErrors(t *testing.T) {
	f := (&kctltest.Fake{}).On("get secrets", "not json", "").On("get bad", "", "Error from server (NotFound): nope\n")
	c := client(f)
	ctx := context.Background()
	if _, err := c.Get(ctx, "secrets", kctl.Selector{}); err == nil {
		t.Error("bad json: no error")
	}
	_, err := c.Get(ctx, "bad", kctl.Selector{})
	if err == nil || err.Error() != "sax k get: Error from server (NotFound): nope" {
		t.Errorf("stderr error = %v", err)
	}
	// no stderr: the exit status
	if _, err := c.Output(ctx, "unknown"); err == nil || !strings.Contains(err.Error(), "no reply") {
		t.Errorf("unmatched = %v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.Output(cctx, "bad"); err != context.Canceled {
		t.Errorf("canceled = %v", err)
	}
}

func TestApplyDelete(t *testing.T) {
	f := (&kctltest.Fake{}).On("apply", "deployment.apps/web configured\n", "").On("delete", "deleted\n", "")
	c := kctl.Client{Runner: f}
	ctx := context.Background()
	out, err := c.Apply(ctx, []byte("kind: List"), "shop")
	if err != nil || out != "deployment.apps/web configured\n" {
		t.Fatalf("apply: %v %q", err, out)
	}
	if calls := f.Calls(); calls[0].Stdin != "kind: List" || calls[0].Line() != "apply --filename - --namespace shop" {
		t.Errorf("apply call %+v", calls[0])
	}
	if _, err := c.Delete(ctx, "deploy,svc", kctl.Selector{Namespace: "shop", Labels: "a=b"}, false); err != nil {
		t.Fatal(err)
	}
	if got := f.Lines()[1]; got != "delete deploy,svc --ignore-not-found --wait=false --namespace shop --selector a=b" {
		t.Errorf("delete = %q", got)
	}
	if out, err := c.DeleteRefs(ctx, nil, "shop"); err != nil || out != "" || len(f.Calls()) != 2 {
		t.Errorf("no refs: %v %q %d calls", err, out, len(f.Calls()))
	}
	if _, err := c.DeleteRefs(ctx, []string{"deployment/a", "service/a"}, "shop"); err != nil {
		t.Fatal(err)
	}
	if got := f.Lines()[2]; got != "delete deployment/a service/a --ignore-not-found --namespace shop" {
		t.Errorf("delete refs = %q", got)
	}
	if _, err := c.Delete(ctx, "pods", kctl.Selector{Namespace: "x"}, true); err == nil {
		t.Error("delete without selector: no error")
	}
	if _, err := c.Delete(ctx, "pods", kctl.Selector{Name: "a", AllNamespaces: true}, true); err == nil {
		t.Error("delete name and -A: no error")
	}
}

func TestWatch(t *testing.T) {
	stream := func(ctx context.Context, w io.Writer) {
		fmt.Fprintln(w, `{"type":"ADDED","object":{"kind":"Node","metadata":{"name":"n1"}}}`)
		fmt.Fprintln(w, `{"type":"MODIFIED","object":{"kind":"Node","metadata":{"name":"n1"}}}`)
	}
	f := (&kctltest.Fake{}).OnStream("get nodes", stream).OnStream("get pods", func(ctx context.Context, w io.Writer) {
		fmt.Fprintln(w, `{"type": garbage}`)
		<-ctx.Done() // a stuck sax k: stopped once the stream is bad
	})
	c := kctl.Client{Runner: f}
	var got []string
	err := c.Watch(context.Background(), "nodes", kctl.Selector{}, func(e kctl.Event) {
		got = append(got, e.Type+" "+e.Object.Metadata.Name)
	})
	if err != nil || !slices.Equal(got, []string{"ADDED n1", "MODIFIED n1"}) {
		t.Fatalf("watch: %v %v", err, got)
	}
	if line := f.Lines()[0]; line != "get nodes --watch --output-watch-events --output json" {
		t.Errorf("watch call %q", line)
	}
	done := make(chan error, 1)
	go func() {
		done <- c.Watch(context.Background(), "pods", kctl.Selector{AllNamespaces: true}, func(kctl.Event) {})
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "decode watch event") {
			t.Errorf("bad stream: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watch of a bad stream did not end")
	}
	if err := c.Watch(context.Background(), "pods", kctl.Selector{Name: "a", Labels: "b=c"}, nil); err == nil {
		t.Error("name and selector: no error")
	}
}

func TestExec(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell script stands in for sax")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "sax")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho \"$@\"\ncat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SAX_CORE", script)
	e := kctl.Default()
	if e.Path != script {
		t.Fatalf("default path %q", e.Path)
	}
	var out bytes.Buffer
	if err := e.Run(context.Background(), []string{"get", "pods"}, strings.NewReader("in\n"), &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if out.String() != "k get pods\nin\n" {
		t.Errorf("out %q", out.String())
	}
	t.Setenv("SAX_CORE", "")
	if exe, _ := os.Executable(); kctl.Default().Path != exe {
		t.Errorf("fallback path %q", kctl.Default().Path)
	}
	if kctl.New(kctl.Target{Context: "x"}).Target.Context != "x" {
		t.Error("New lost the target")
	}
}
