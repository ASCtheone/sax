//go:build !sax_core && !sax_cm && !sax_vm

package main

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/asc/sax/internal/kctl"
	"github.com/asc/sax/internal/kctl/kctltest"
)

const kviewPodList = `{"items":[
 {"kind":"Pod","metadata":{"name":"web-1","namespace":"shop"},"status":{"phase":"Running"}},
 {"kind":"Pod","metadata":{"name":"web-2","namespace":"shop"},"status":{"phase":"Pending"}},
 {"kind":"Pod","metadata":{"name":"old","namespace":"shop","deletionTimestamp":"2026-12-30T11:00:00Z"},"status":{"phase":"Running"}}]}`

// kviewSetup swaps in a fake sax k and a temporary view marker folder.
func kviewSetup(t *testing.T, pods string) *kctltest.Fake {
	t.Helper()
	f := (&kctltest.Fake{}).On("get pods", pods, "")
	oldRunner, oldDir := kviewRunner, cmmViewDir
	views := t.TempDir()
	kviewRunner = f
	cmmViewDir = func() (string, error) { return views, nil }
	t.Cleanup(func() { kviewRunner, cmmViewDir = oldRunner, oldDir })
	return f
}

func tabNames(run *fakeRunner, session string) []string {
	var out []string
	for _, tab := range run.tabs[session] {
		out = append(out, tab.Name)
	}
	return out
}

func TestKView(t *testing.T) {
	f := kviewSetup(t, kviewPodList)
	run := newFakeRunner()
	o := kviewOptions{target: kctl.Target{Kubeconfig: "/k/c"}, scope: kctl.Selector{Namespace: "shop", Labels: "app=web"}, shell: "sh"}
	var out bytes.Buffer
	if err := kview(context.Background(), &out, run, o, true); err != nil {
		t.Fatal(err)
	}
	const session = "k-shop-app-web"
	if got := tabNames(run, session); !slices.Equal(got, []string{"web-1", "web-2"}) {
		t.Fatalf("tabs %v", got)
	}
	in := run.tabs[session][0].Input
	if !strings.Contains(in, " k logs --follow --all-containers --prefix web-1 --namespace shop --kubeconfig /k/c") {
		t.Errorf("logs tab input %q", in)
	}
	if !slices.Equal(run.attached, []string{session}) || !strings.Contains(out.String(), "session "+session) {
		t.Errorf("attached %v out %s", run.attached, out.String())
	}
	if got := f.Lines()[0]; got != "get pods --output json --namespace shop --selector app=web --kubeconfig /k/c" {
		t.Errorf("list call %q", got)
	}
	// again: open tabs stay
	out.Reset()
	if err := kview(context.Background(), &out, run, o, false); err != nil || !strings.Contains(out.String(), "web-1  open") {
		t.Fatalf("second run: %v %s", err, out.String())
	}
	// a shell per running pod, in its own session
	o.exec, o.container, o.name = true, "web", "shells"
	if err := kview(context.Background(), &out, run, o, false); err != nil {
		t.Fatal(err)
	}
	if got := tabNames(run, "shells"); !slices.Equal(got, []string{"web-1"}) {
		t.Fatalf("exec tabs %v", got)
	}
	if in := run.tabs["shells"][0].Input; !strings.Contains(in, " k exec --stdin --tty web-1 --container web --namespace shop --kubeconfig /k/c -- sh") {
		t.Errorf("exec tab input %q", in)
	}
	// a session of that name kview did not open is left alone
	run.alive["k-other"] = true
	o.name = "k-other"
	if err := kview(context.Background(), &out, run, o, false); err == nil || !strings.Contains(err.Error(), "not opened by sax kview") {
		t.Errorf("foreign session: %v", err)
	}
}

func TestKViewErrors(t *testing.T) {
	kviewSetup(t, `{"items":[]}`)
	run := newFakeRunner()
	if err := kview(context.Background(), &bytes.Buffer{}, run, kviewOptions{}, false); err == nil || err.Error() != "no pods match" {
		t.Errorf("no pods: %v", err)
	}
	kviewSetup(t, `{"items":[{"kind":"Pod","metadata":{"name":"x"},"status":7}]}`)
	if err := kview(context.Background(), &bytes.Buffer{}, run, kviewOptions{}, false); err == nil {
		t.Error("bad pod: no error")
	}
	f := kviewSetup(t, "")
	f.Replies = []kctltest.Reply{{Prefix: []string{"get"}, Err: "connection refused"}}
	if err := kview(context.Background(), &bytes.Buffer{}, run, kviewOptions{}, false); err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Errorf("unreachable: %v", err)
	}
}

func TestKViewNameAndTabs(t *testing.T) {
	cases := map[string]kctl.Selector{
		"k-default":                {},
		"k-all":                    {AllNamespaces: true},
		"k-shop-app-web-tier-in-a": {Namespace: "shop", Labels: "app=web,tier in (a)"},
	}
	for want, s := range cases {
		if got := kviewName(s); got != want {
			t.Errorf("kviewName(%+v) = %q, want %q", s, got, want)
		}
	}
	if got := kviewName(kctl.Selector{Namespace: strings.Repeat("n", 80)}); len(got) != 64 {
		t.Errorf("long name %d chars", len(got))
	}
	var p kctl.Pod
	p.Metadata.Name, p.Metadata.Namespace = "a", "b"
	if tab := kviewTab(kviewOptions{scope: kctl.Selector{AllNamespaces: true}}, p); tab.Name != "b/a" {
		t.Errorf("all-namespaces tab %q", tab.Name)
	}
}

func TestRunKView(t *testing.T) {
	kviewSetup(t, kviewPodList)
	old := cmmSessions
	cmmSessions = newFakeRunner()
	t.Cleanup(func() { cmmSessions = old })
	var out, errOut bytes.Buffer
	if code := runKView([]string{"-n", "shop", "-d"}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "session k-shop") {
		t.Fatalf("run: %d %s %s", code, out.String(), errOut.String())
	}
	for _, args := range [][]string{{"help"}, {"--help"}} {
		out.Reset()
		if code := runKView(args, &out, &errOut); code != 0 || !strings.HasPrefix(out.String(), "usage: sax kview") {
			t.Errorf("%v: %d", args, code)
		}
	}
	for _, args := range [][]string{{"-n", "a", "-A"}, {"extra"}, {"--bogus"}} {
		if code := runKView(args, &out, &errOut); code != 2 {
			t.Errorf("%v: code %d", args, code)
		}
	}
	kviewSetup(t, `{"items":[]}`)
	if code := runKView(nil, &out, &errOut); code != 1 {
		t.Errorf("no pods: code %d", code)
	}
}

func TestCMMKView(t *testing.T) {
	dir := composeProject(t, "services:\n  web:\n    image: nginx\n")
	kviewSetup(t, kviewPodList)
	run := cmmSessions.(*fakeRunner)
	var out, errOut bytes.Buffer
	if code := runCMM([]string{"--project-directory", dir, "-p", "shop", "view", "--k", "-n", "shop", "-d"}, &out, &errOut); code != 0 {
		t.Fatalf("view --k: %d %s", code, errOut.String())
	}
	if got := tabNames(run, "cmmk-shop"); !slices.Equal(got, []string{"web-1", "web-2"}) {
		t.Errorf("tabs %v", got)
	}
	if code := runCMM([]string{"--project-directory", dir, "view", "--k", "web"}, &out, &errOut); code != 2 {
		t.Errorf("view --k web: %d", code)
	}
}
