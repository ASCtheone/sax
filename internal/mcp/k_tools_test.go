package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/asc/sax/internal/kctl"
	"github.com/asc/sax/internal/kctl/kctltest"
)

// newKServer is a server with the k_* tools on runner r.
func newKServer(t *testing.T, r kctl.Runner) *Server {
	t.Helper()
	old := kRunner
	kRunner = r
	t.Cleanup(func() { kRunner = old })
	s := NewServer("sax", "test")
	registerK(s)
	return s
}

const kPods = `{"kind":"List","items":[
 {"kind":"Pod","metadata":{"name":"web-1","namespace":"shop"},"status":{"phase":"Running"}},
 {"kind":"Pod","metadata":{"name":"web-2","namespace":"shop"},"status":{"phase":"Pending"}}]}`

func TestKGet(t *testing.T) {
	f := (&kctltest.Fake{}).On("get pods", kPods, "")
	s := newKServer(t, f)
	var res kGetResult
	if text, isErr := call(t, s, "k_get", map[string]interface{}{"kind": "pods", "namespace": "shop", "selector": "app=web",
		"kubeconfig": "/k/c", "context": "lab"}, &res); isErr {
		t.Fatal(text)
	}
	if res.Count != 2 || len(res.Items) != 2 || res.Items[0].Metadata.Name != "web-1" {
		t.Fatalf("get = %+v", res)
	}
	if got := f.Lines()[0]; got != "get pods --output json --namespace shop --selector app=web --kubeconfig /k/c --context lab" {
		t.Errorf("call %q", got)
	}
	call(t, s, "k_get", map[string]interface{}{"kind": "pods", "brief": true}, &res)
	if res.Items != nil || len(res.Summary) != 2 || res.Summary[1].Status != "Pending" || res.Summary[0].Ref != "Pod/shop/web-1" {
		t.Errorf("brief = %+v", res)
	}
	if text, isErr := call(t, s, "k_get", map[string]interface{}{}, nil); !isErr || !strings.Contains(text, "kind is required") {
		t.Errorf("no kind: %s", text)
	}
	var items []string
	for i := 0; i < maxKItems+5; i++ {
		items = append(items, fmt.Sprintf(`{"kind":"ConfigMap","metadata":{"name":"c%d"}}`, i))
	}
	f.Replies = append([]kctltest.Reply{{Prefix: []string{"get", "cm"}, Out: `{"items":[` + strings.Join(items, ",") + `]}`}}, f.Replies...)
	call(t, s, "k_get", map[string]interface{}{"kind": "cm"}, &res)
	if res.Count != maxKItems+5 || len(res.Items) != maxKItems || !res.Truncated {
		t.Errorf("bounded: count %d items %d truncated %v", res.Count, len(res.Items), res.Truncated)
	}
}

func TestKApplyDelete(t *testing.T) {
	f := (&kctltest.Fake{}).On("apply", "configmap/x created\n", "").On("delete", "configmap \"x\" deleted\n", "")
	s := newKServer(t, f)
	var out kOutput
	if text, isErr := call(t, s, "k_apply", map[string]interface{}{"manifest": "kind: ConfigMap", "namespace": "n"}, &out); isErr || out.Output != "configmap/x created\n" {
		t.Fatalf("apply: %s", text)
	}
	if c := f.Calls()[0]; c.Stdin != "kind: ConfigMap" || c.Line() != "apply --filename - --namespace n" {
		t.Errorf("apply call %+v", c)
	}
	if text, isErr := call(t, s, "k_delete", map[string]interface{}{"kind": "cm", "name": "x", "wait": false}, &out); isErr {
		t.Fatal(text)
	}
	if got := f.Lines()[1]; got != "delete cm --ignore-not-found --wait=false x" {
		t.Errorf("delete call %q", got)
	}
	if text, isErr := call(t, s, "k_delete", map[string]interface{}{"kind": "cm"}, nil); !isErr || !strings.Contains(text, "name or selector") {
		t.Errorf("delete everything: %s", text)
	}
	f2 := (&kctltest.Fake{}).On("apply", "", "error: bad yaml")
	s = newKServer(t, f2)
	if text, isErr := call(t, s, "k_apply", map[string]interface{}{"manifest": "x"}, nil); !isErr || !strings.Contains(text, "bad yaml") {
		t.Errorf("apply failure: %s", text)
	}
	if text, isErr := call(t, s, "k_delete", map[string]interface{}{"kind": "cm", "selector": "a=b"}, nil); !isErr {
		t.Errorf("delete failure: %s", text)
	}
}

func TestKLogs(t *testing.T) {
	f := (&kctltest.Fake{}).On("logs", "hello\n", "")
	s := newKServer(t, f)
	var res kLogsResult
	call(t, s, "k_logs", map[string]interface{}{"pod": "web-1", "namespace": "shop", "container": "web", "lines": 10.0,
		"previous": true, "timestamps": true}, &res)
	if res.Logs != "hello\n" || res.Lines != 10 || res.Pod != "web-1" {
		t.Fatalf("logs = %+v", res)
	}
	if got := f.Lines()[0]; got != "logs web-1 --tail 10 --namespace shop --container web --previous --timestamps" {
		t.Errorf("logs call %q", got)
	}
	call(t, s, "k_logs", map[string]interface{}{"pod": "p", "lines": 1e9}, &res)
	if !strings.Contains(f.Lines()[1], fmt.Sprintf("--tail %d", maxLogLines)) {
		t.Errorf("lines not clamped: %q", f.Lines()[1])
	}
	s = newKServer(t, (&kctltest.Fake{}).On("logs", "", "pod not found"))
	if text, isErr := call(t, s, "k_logs", map[string]interface{}{"pod": "p"}, nil); !isErr || !strings.Contains(text, "pod not found") {
		t.Errorf("logs failure: %s", text)
	}
}

// runFunc is a kctl.Runner from a function.
type runFunc func(ctx context.Context, args []string, stdout, stderr io.Writer) error

func (f runFunc) Run(ctx context.Context, args []string, _ io.Reader, stdout, stderr io.Writer) error {
	return f(ctx, args, stdout, stderr)
}

type exitErr int

func (e exitErr) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e exitErr) ExitCode() int { return int(e) }

func TestKExec(t *testing.T) {
	var got []string
	s := newKServer(t, runFunc(func(ctx context.Context, args []string, stdout, stderr io.Writer) error {
		got = args
		io.WriteString(stdout, "out\n")
		io.WriteString(stderr, "err\n")
		switch args[1] {
		case "fails":
			return exitErr(3)
		case "broken":
			return errors.New("no such pod")
		case "slow":
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}))
	var res kExecResult
	args := map[string]interface{}{"pod": "web-1", "cmd": []interface{}{"ls", "-l"}, "namespace": "shop", "container": "web", "kubeconfig": "/k"}
	if text, isErr := call(t, s, "k_exec", args, &res); isErr || res.ExitCode != 0 || res.Stdout != "out\n" || res.Stderr != "err\n" {
		t.Fatalf("exec: %s %+v", text, res)
	}
	if strings.Join(got, " ") != "exec web-1 --namespace shop --container web -- ls -l --kubeconfig /k" {
		t.Errorf("exec args %q", got)
	}
	call(t, s, "k_exec", with(args, "pod", "fails"), &res)
	if res.ExitCode != 3 {
		t.Errorf("exit code %d", res.ExitCode)
	}
	if text, isErr := call(t, s, "k_exec", with(args, "pod", "broken"), nil); !isErr || !strings.Contains(text, "no such pod") {
		t.Errorf("broken: %s", text)
	}
	start := time.Now()
	if text, isErr := call(t, s, "k_exec", with(args, "pod", "slow", "timeout", 1.0), nil); !isErr || !strings.Contains(text, "timed out") {
		t.Errorf("slow: %s", text)
	}
	if time.Since(start) > 10*time.Second {
		t.Error("timeout not honoured")
	}
}

const (
	kNodes = `{"items":[
 {"metadata":{"name":"n1"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},
 {"metadata":{"name":"n2"},"spec":{"unschedulable":true},"status":{"conditions":[{"type":"Ready","status":"Unknown","reason":"NodeStatusUnknown"}]}},
 {"metadata":{"name":"n3"}}]}`
	kTestPods = `{"items":[
 {"metadata":{"name":"a","namespace":"x","creationTimestamp":"2020-01-01T00:00:00Z"},"status":{"phase":"Pending"}},
 {"metadata":{"name":"b","namespace":"x"},"status":{"phase":"Running","containerStatuses":[{"name":"c","restartCount":4,"state":{"waiting":{"reason":"CrashLoopBackOff"}}}]}}]}`
	kJobs = `{"items":[{"metadata":{"name":"j","namespace":"x"},"status":{"conditions":[{"type":"Failed","status":"True","reason":"BackoffLimitExceeded"}]}}]}`
)

func TestKStatus(t *testing.T) {
	f := (&kctltest.Fake{}).On("get nodes", kNodes, "").On("get pods", kTestPods, "").On("get jobs", kJobs, "")
	s := newKServer(t, f)
	var res kStatusResult
	if text, isErr := call(t, s, "k_status", map[string]interface{}{}, &res); isErr {
		t.Fatal(text)
	}
	if len(res.Nodes) != 3 || res.Nodes[1].Ready != "Unknown" || !res.Nodes[1].Unschedulable || res.Nodes[2].Ready != "Unknown" {
		t.Errorf("nodes %+v", res.Nodes)
	}
	if res.Pods["Pending"] != 1 || res.Pods["Running"] != 1 {
		t.Errorf("pods %+v", res.Pods)
	}
	var kinds []string
	for _, p := range res.Problems {
		kinds = append(kinds, p.Kind+"@"+p.Object)
	}
	want := "JobFailed@job/x/j,NodeNotReady@node/n2,Pending@pod/x/a,CrashLoopBackOff@pod/x/b"
	if strings.Join(kinds, ",") != want {
		t.Errorf("problems %v, want %s", kinds, want)
	}
	if got := f.Lines()[1]; got != "get pods --output json --all-namespaces" {
		t.Errorf("pods call %q", got)
	}
	call(t, s, "k_status", map[string]interface{}{"namespace": "x"}, &res)
	if got := f.Lines()[4]; got != "get pods --output json --namespace x" {
		t.Errorf("namespaced pods call %q", got)
	}
	for _, failing := range []string{"get nodes", "get pods", "get jobs"} {
		f := (&kctltest.Fake{}).On(failing, "", "boom").On("get nodes", kNodes, "").On("get pods", kTestPods, "").On("get jobs", kJobs, "")
		s := newKServer(t, f)
		if text, isErr := call(t, s, "k_status", map[string]interface{}{}, nil); !isErr || !strings.Contains(text, "boom") {
			t.Errorf("%s failing: %s", failing, text)
		}
	}
	s = newKServer(t, (&kctltest.Fake{}).On("get nodes", `{"items":[{"metadata":{"name":5}}]}`, ""))
	if _, isErr := call(t, s, "k_status", map[string]interface{}{}, nil); !isErr {
		t.Error("bad node: no error")
	}
}
