package cmmk

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/asc/sax/internal/kctl"
	"github.com/asc/sax/internal/kctl/kctltest"
)

const existingObjects = `{"kind":"List","items":[
 {"kind":"Deployment","metadata":{"name":"web","labels":{"app.kubernetes.io/managed-by":"sax-cmm","sax-cmm/project":"shop"}}},
 {"kind":"Deployment","metadata":{"name":"old","labels":{"app.kubernetes.io/managed-by":"sax-cmm","sax-cmm/project":"shop"}}},
 {"kind":"Service","metadata":{"name":"old","labels":{"app.kubernetes.io/managed-by":"sax-cmm","sax-cmm/project":"shop"}}},
 {"kind":"PersistentVolumeClaim","metadata":{"name":"olddata","labels":{"app.kubernetes.io/managed-by":"sax-cmm","sax-cmm/project":"shop"}}},
 {"kind":"Deployment","metadata":{"name":"other","labels":{"app.kubernetes.io/managed-by":"sax-cmm","sax-cmm/project":"blog"}}},
 {"kind":"ConfigMap","metadata":{"name":"kube-root-ca.crt"}}
]}`

func shopResult() Result {
	return Result{
		Objects: []Object{
			{APIVersion: "apps/v1", Kind: "Deployment", Metadata: Meta{Name: "web"}},
			{APIVersion: "v1", Kind: "Service", Metadata: Meta{Name: "web"}},
		},
		Notes: []string{"service web: depends_on is ignored"},
	}
}

func TestUp(t *testing.T) {
	f := (&kctltest.Fake{}).On("get", existingObjects, "").On("apply", "deployment.apps/web configured\n", "").
		On("delete", "deployment.apps \"old\" deleted\n", "")
	var out bytes.Buffer
	d := Deployer{Client: kctl.Client{Runner: f}, Namespace: "shop", Out: &out}
	if err := d.Up(context.Background(), "shop", shopResult(), true); err != nil {
		t.Fatal(err)
	}
	lines := f.Lines()
	want := []string{
		"get deployments,services,configmaps,secrets,persistentvolumeclaims --output json --namespace shop",
		"apply --filename - --namespace shop",
		"delete deployment/old service/old --ignore-not-found --namespace shop",
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("calls\n%q\nwant\n%q", lines, want)
	}
	var list List
	if err := json.Unmarshal([]byte(f.Calls()[1].Stdin), &list); err != nil || list.Kind != "List" || len(list.Items) != 2 {
		t.Fatalf("manifest: %v %+v", err, list)
	}
	if !strings.Contains(out.String(), "note: service web: depends_on") || !strings.Contains(out.String(), "configured") {
		t.Errorf("out %s", out.String())
	}
	// without --remove-orphans nothing is deleted
	f2 := (&kctltest.Fake{}).On("get", existingObjects, "").On("apply", "", "")
	d.Client.Runner = f2
	if err := d.Up(context.Background(), "shop", shopResult(), false); err != nil || len(f2.Calls()) != 2 {
		t.Fatalf("up without orphans: %v %v", err, f2.Lines())
	}
}

func TestUpRefusesForeignObjects(t *testing.T) {
	f := (&kctltest.Fake{}).On("get", existingObjects, "")
	d := Deployer{Client: kctl.Client{Runner: f}, Out: &bytes.Buffer{}}
	res := Result{Objects: []Object{{Kind: "Deployment", Metadata: Meta{Name: "other"}}, {Kind: "ConfigMap", Metadata: Meta{Name: "kube-root-ca.crt"}}}}
	err := d.Up(context.Background(), "shop", res, false)
	if err == nil || !strings.Contains(err.Error(), "deployment/other, configmap/kube-root-ca.crt already exist") {
		t.Fatalf("err = %v", err)
	}
	if len(f.Calls()) != 1 {
		t.Errorf("applied anyway: %v", f.Lines())
	}
	// errors from sax k pass through
	for _, fail := range []string{"get", "apply"} {
		f := (&kctltest.Fake{}).On(fail, "", "boom").On("get", `{"items":[]}`, "").On("apply", "", "")
		d.Client.Runner = f
		if err := d.Up(context.Background(), "shop", shopResult(), false); err == nil || !strings.Contains(err.Error(), "boom") {
			t.Errorf("%s failure: %v", fail, err)
		}
	}
}

func TestDown(t *testing.T) {
	for _, volumes := range []bool{false, true} {
		f := (&kctltest.Fake{}).On("delete", "", "")
		d := Deployer{Client: kctl.Client{Runner: f}, Namespace: "n", Out: &bytes.Buffer{}}
		if err := d.Down(context.Background(), "shop", volumes); err != nil {
			t.Fatal(err)
		}
		kinds := "deployments,services,configmaps,secrets"
		if volumes {
			kinds += ",persistentvolumeclaims"
		}
		want := "delete " + kinds + " --ignore-not-found --wait=true --namespace n --selector app.kubernetes.io/managed-by=sax-cmm,sax-cmm/project=shop"
		if got := f.Lines()[0]; got != want {
			t.Errorf("down -v=%t: %q", volumes, got)
		}
	}
}

const projectPods = `{"kind":"List","items":[
 {"kind":"Pod","metadata":{"name":"web-2","namespace":"n","creationTimestamp":"2026-12-30T11:00:00Z","labels":{"sax-cmm/service":"web"}},
  "spec":{"nodeName":"node-1","containers":[{"name":"web"}]},
  "status":{"phase":"Running","containerStatuses":[{"name":"web","ready":true,"restartCount":1,"state":{"running":{}}}]}},
 {"kind":"Pod","metadata":{"name":"db-1","namespace":"n","creationTimestamp":"2026-12-28T12:00:00Z","labels":{"sax-cmm/service":"db"}},
  "spec":{"containers":[{"name":"db"}]},
  "status":{"phase":"Pending","containerStatuses":[{"name":"db","state":{"waiting":{"reason":"ImagePullBackOff"}}}]}},
 {"kind":"Pod","metadata":{"name":"web-1","namespace":"n","creationTimestamp":"2026-12-30T11:59:30Z","labels":{"sax-cmm/service":"web"}},
  "spec":{"containers":[{"name":"web"}]},"status":{"phase":"Pending"}}
]}`

func TestPs(t *testing.T) {
	f := (&kctltest.Fake{}).On("get pods", projectPods, "")
	var out bytes.Buffer
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	d := Deployer{Client: kctl.Client{Runner: f}, Namespace: "n", Out: &out, Now: func() time.Time { return now }}
	if err := d.Ps(context.Background(), "shop", []string{"web", "db"}, false); err != nil {
		t.Fatal(err)
	}
	want := `NAME   SERVICE  STATUS            READY  RESTARTS  NODE    AGE
db-1   db       ImagePullBackOff  0/1    0         -       2d
web-1  web      Pending           0/1    0         -       30s
web-2  web      Running           1/1    1         node-1  1h
`
	if out.String() != want {
		t.Errorf("ps:\n%s\nwant\n%s", out.String(), want)
	}
	if got := f.Lines()[0]; !strings.HasSuffix(got, "--selector app.kubernetes.io/managed-by=sax-cmm,sax-cmm/project=shop,sax-cmm/service in (web,db)") {
		t.Errorf("ps call %q", got)
	}
	out.Reset()
	if err := d.Ps(context.Background(), "shop", nil, true); err != nil || out.String() != "db-1\nweb-1\nweb-2\n" {
		t.Errorf("ps -q: %v %q", err, out.String())
	}
	d.Client.Runner = (&kctltest.Fake{}).On("get", `{"items":[{"kind":"Pod","metadata":{"name":1}}]}`, "")
	if err := d.Ps(context.Background(), "shop", nil, false); err == nil {
		t.Error("bad pod: no error")
	}
}

func TestPodStatusAndAge(t *testing.T) {
	del := time.Now()
	cases := []struct {
		p    kctl.Pod
		want string
	}{
		{kctl.Pod{Metadata: kctl.Meta{DeletionTimestamp: &del}}, "Terminating"},
		{kctl.Pod{}, "-"},
	}
	evicted := kctl.Pod{}
	evicted.Status.Phase, evicted.Status.Reason = "Failed", "Evicted"
	cases = append(cases, struct {
		p    kctl.Pod
		want string
	}{evicted, "Evicted"})
	done := kctl.Pod{}
	done.Status.Phase = "Failed"
	done.Status.ContainerStatuses = []kctl.ContainerStatus{{State: kctl.ContainerState{Terminated: &kctl.Terminated{Reason: "Error"}}}}
	cases = append(cases, struct {
		p    kctl.Pod
		want string
	}{done, "Error"})
	for _, c := range cases {
		if got := PodStatus(c.p); got != c.want {
			t.Errorf("status %q, want %q", got, c.want)
		}
	}
	for d, want := range map[time.Duration]string{-time.Second: "0s", 5 * time.Hour: "5h", 72 * time.Hour: "3d"} {
		if got := age(d); got != want {
			t.Errorf("age(%s) = %s, want %s", d, got, want)
		}
	}
}

func TestManifestAndYAML(t *testing.T) {
	b, err := Manifest(nil)
	if err != nil || !strings.Contains(string(b), `"kind": "List"`) {
		t.Fatalf("manifest %v %s", err, b)
	}
	y, err := YAML([]Object{{APIVersion: "v1", Kind: "ConfigMap"}, {APIVersion: "v1", Kind: "Secret"}})
	if err != nil || strings.Count(string(y), "---\n") != 1 {
		t.Fatalf("yaml %v %s", err, y)
	}
	if _, err := Manifest([]Object{{Spec: func() {}}}); err == nil {
		t.Error("unencodable manifest: no error")
	}
	if _, err := YAML([]Object{{Spec: func() {}}}); err == nil {
		t.Error("unencodable yaml: no error")
	}
}
