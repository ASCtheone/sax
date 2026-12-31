//go:build !sax_core && !sax_cm && !sax_vm

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asc/sax/internal/kctl/kctltest"
)

// fakeCluster swaps sax cmm --k's sax k for a fake.
func fakeCluster(t *testing.T, f *kctltest.Fake) {
	t.Helper()
	old := cmmKRunner
	cmmKRunner = f
	t.Cleanup(func() { cmmKRunner = old })
}

func composeProject(t *testing.T, compose string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestCMMK(t *testing.T) {
	dir := composeProject(t, "services:\n  web:\n    image: nginx\n    ports: [\"8080:80\"]\n    depends_on: [db]\n  db:\n    image: redis\n")
	f := (&kctltest.Fake{}).On("get pods", `{"items":[]}`, "").On("get", `{"items":[]}`, "").
		On("apply", "deployment.apps/web created\n", "").On("delete", "", "")
	fakeCluster(t, f)
	base := []string{"--project-directory", dir, "-p", "shop"}
	run := func(args ...string) (string, string, int) {
		var out, errOut bytes.Buffer
		code := runCMM(append(append([]string{}, base...), args...), &out, &errOut)
		return out.String(), errOut.String(), code
	}
	out, errOut, code := run("up", "--k", "-d", "--kubeconfig", "/k/admin", "--context", "lab", "-n", "shop", "--remove-orphans")
	if code != 0 || !strings.Contains(out, "note: service web: depends_on is ignored") || !strings.Contains(out, "project shop is on the cluster") {
		t.Fatalf("up --k: %d %s %s", code, out, errOut)
	}
	if _, _, code := run("down", "--k", "-v", "--namespace", "shop"); code != 0 {
		t.Fatal("down --k failed")
	}
	if out, errOut, code := run("ps", "--k", "web"); code != 0 || !strings.HasPrefix(out, "NAME") {
		t.Fatalf("ps --k: %d %q %s", code, out, errOut)
	}
	lines := f.Lines()
	if !strings.HasPrefix(lines[0], "get deployments,services,configmaps,secrets,persistentvolumeclaims --output json --namespace shop --kubeconfig /k/admin --context lab") ||
		!strings.HasPrefix(lines[1], "apply --filename - --namespace shop") ||
		!strings.HasPrefix(lines[2], "delete deployments,services,configmaps,secrets,persistentvolumeclaims --ignore-not-found --wait=true --namespace shop") ||
		!strings.Contains(lines[3], "sax-cmm/service in (web)") {
		t.Fatalf("calls %q", lines)
	}
	if out, errOut, code := run("config", "--k"); code != 0 || !strings.Contains(out, "# note:") || !strings.Contains(out, "type: NodePort") {
		t.Fatalf("config --k: %d %s %s", code, out, errOut)
	}
	if len(f.Calls()) != 4 {
		t.Errorf("config --k called sax k: %v", f.Lines())
	}
}

func TestCMMKErrors(t *testing.T) {
	dir := composeProject(t, "services:\n  web:\n    image: nginx\n    volumes: [./html:/usr/share/nginx/html]\n")
	fakeCluster(t, &kctltest.Fake{})
	for _, args := range [][]string{{"up", "--k"}, {"config", "--k"}} {
		var out, errOut bytes.Buffer
		code := runCMM(append([]string{"--project-directory", dir}, args...), &out, &errOut)
		if code != 1 || !strings.Contains(errOut.String(), "bind mount") || !strings.Contains(errOut.String(), "cannot go to a cluster") {
			t.Errorf("%v: %d %s", args, code, errOut.String())
		}
	}
	var out, errOut bytes.Buffer
	if code := runCMM([]string{"--project-directory", dir, "down", "--k", "web"}, &out, &errOut); code != 2 {
		t.Errorf("down --k web: %d", code)
	}
	if code := runCMM([]string{"--project-directory", dir, "ps", "--k", "--bogus"}, &out, &errOut); code != 2 {
		t.Errorf("ps --k --bogus: %d", code)
	}
	if code := runCMM([]string{"--project-directory", dir, "up", "--k", "--bogus"}, &out, &errOut); code != 2 {
		t.Errorf("up --k --bogus: %d", code)
	}
	if code := runCMM([]string{"--project-directory", dir, "config", "--k", "x"}, &out, &errOut); code != 2 {
		t.Errorf("config --k x: %d", code)
	}
	missing := t.TempDir()
	if code := runCMM([]string{"--project-directory", missing, "ps", "--k"}, &out, &errOut); code != 1 {
		t.Errorf("ps --k without a project: %d", code)
	}
	if !wantsCluster("up", []string{"-k"}) || wantsCluster("logs", []string{"--k"}) || wantsCluster("up", nil) {
		t.Error("wantsCluster")
	}
}
