package kctl_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/asc/sax/internal/kctl"
)

var now = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

func pod(t *testing.T, js string) kctl.Pod {
	t.Helper()
	var p kctl.Pod
	if err := json.Unmarshal([]byte(js), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func kinds(ps []kctl.Problem) string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Kind+":"+p.Container+":"+p.Reason)
	}
	return strings.Join(out, ",")
}

func TestPodProblems(t *testing.T) {
	meta := `"metadata":{"name":"web-1","namespace":"shop","creationTimestamp":"2026-12-30T11:50:00Z"}`
	cases := []struct {
		name, js string
		want     string
	}{
		{"running", `{` + meta + `,"status":{"phase":"Running","containerStatuses":[{"name":"web","ready":true,"state":{"running":{}}}]}}`, ""},
		{"crash loop", `{` + meta + `,"status":{"phase":"Running","containerStatuses":[{"name":"web","restartCount":5,"state":{"waiting":{"reason":"CrashLoopBackOff","message":"back-off 5m"}}}]}}`,
			"CrashLoopBackOff:web:CrashLoopBackOff"},
		{"oom last", `{` + meta + `,"status":{"phase":"Running","containerStatuses":[{"name":"web","state":{"running":{}},"lastTerminationState":{"terminated":{"exitCode":137,"reason":"OOMKilled"}}}]}}`,
			"OOMKilled:web:OOMKilled"},
		{"init oom now", `{` + meta + `,"status":{"phase":"Pending","initContainerStatuses":[{"name":"init","state":{"terminated":{"exitCode":137,"reason":"OOMKilled"}}}]}}`,
			"OOMKilled:init:OOMKilled"},
		{"image pull", `{` + meta + `,"status":{"phase":"Pending","containerStatuses":[{"name":"web","state":{"waiting":{"reason":"ImagePullBackOff"}}}]}}`,
			"ImagePull:web:ImagePullBackOff"},
		{"pending unschedulable", `{` + meta + `,"status":{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"False","reason":"Unschedulable","message":"0/3 nodes"}]}}`,
			"Pending::Unschedulable"},
		{"pending young", `{"metadata":{"name":"a","namespace":"n","creationTimestamp":"2026-12-30T11:59:00Z"},"status":{"phase":"Pending"}}`, ""},
		{"pending deleting", `{"metadata":{"name":"a","namespace":"n","creationTimestamp":"2026-12-30T11:00:00Z","deletionTimestamp":"2026-12-30T11:59:00Z"},"status":{"phase":"Pending"}}`, ""},
		{"pending no time", `{"metadata":{"name":"a","namespace":"n"},"status":{"phase":"Pending"}}`, ""},
	}
	for _, c := range cases {
		got := kctl.PodProblems(pod(t, c.js), now, 5*time.Minute)
		if kinds(got) != c.want {
			t.Errorf("%s: %s, want %s", c.name, kinds(got), c.want)
		}
	}
	p := pod(t, `{`+meta+`,"status":{"phase":"Pending"}}`)
	if got := kctl.PodProblems(p, now, 0); len(got) != 0 {
		t.Errorf("pending check off: %v", got)
	}
	got := kctl.PodProblems(p, now, time.Minute)
	if len(got) != 1 || got[0].Object != "pod/shop/web-1" || got[0].Message != "pending for 10m0s" {
		t.Errorf("pending: %+v", got)
	}
	if _, ok := p.Condition("Ready"); ok {
		t.Error("condition found in none")
	}
}

func TestNodeAndJobProblems(t *testing.T) {
	var n kctl.Node
	_ = json.Unmarshal([]byte(`{"metadata":{"name":"n2"},"status":{"conditions":[{"type":"Ready","status":"Unknown","reason":"NodeStatusUnknown","message":"stopped posting"}]}}`), &n)
	if pr, ok := kctl.NodeProblem(n); !ok || pr.Object != "node/n2" || pr.Reason != "NodeStatusUnknown" {
		t.Errorf("not ready node: %v %+v", ok, pr)
	}
	n.Status.Conditions[0].Status = "True"
	if _, ok := kctl.NodeProblem(n); ok {
		t.Error("ready node is a problem")
	}
	if _, ok := kctl.NodeProblem(kctl.Node{}); ok {
		t.Error("new node is a problem")
	}
	var j kctl.Job
	_ = json.Unmarshal([]byte(`{"metadata":{"name":"backup","namespace":"ops"},"status":{"failed":3,"conditions":[{"type":"Failed","status":"True","reason":"BackoffLimitExceeded","message":"too many"}]}}`), &j)
	if pr, ok := kctl.JobProblem(j); !ok || pr.Object != "job/ops/backup" || pr.Reason != "BackoffLimitExceeded" {
		t.Errorf("failed job: %v %+v", ok, pr)
	}
	if _, ok := kctl.JobProblem(kctl.Job{}); ok {
		t.Error("new job is a problem")
	}
}
