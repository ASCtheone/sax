package build

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseArgs(t *testing.T) {
	lookupEnv = func(k string) (string, bool) { return map[string]string{"FROM_ENV": "e"}[k], k == "FROM_ENV" }
	defer func() { lookupEnv = os.LookupEnv }()
	c, err := ParseArgs([]string{"-t", "app", ".", "--tag=reg/app:v2", "-f", "x/Dockerfile.dev", "--build-arg", "A=1",
		"--build-arg=FROM_ENV", "--build-arg", "MISSING", "--label", "team=core", "--target=dev", "--no-cache", "--pull", "--progress", "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if c.ContextDir != "." || strings.Join(c.Tags, ",") != "app,reg/app:v2" || c.Dockerfile != "x/Dockerfile.dev" || c.Target != "dev" ||
		!c.NoCache || !c.Pull || c.Progress != "plain" || c.Quiet {
		t.Fatalf("parsed = %+v", c)
	}
	if c.BuildArgs["A"] != "1" || c.BuildArgs["FROM_ENV"] != "e" || len(c.BuildArgs) != 2 || c.Labels["team"] != "core" {
		t.Fatalf("args/labels = %v %v", c.BuildArgs, c.Labels)
	}
	q, err := ParseArgs([]string{"-q", "--pull=false", "--", "ctx"})
	if err != nil || !q.Quiet || q.Progress != "quiet" || q.Pull || q.ContextDir != "ctx" {
		t.Fatalf("quiet = %+v %v", q, err)
	}
	g, err := ParseArgs([]string{"-tapp", "-qt", "two", "-f=D", "--iidfile", "/tmp/i", "--no-cache=false", "--", "-ctx"})
	if err != nil || strings.Join(g.Tags, ",") != "app,two" || !g.Quiet || g.Dockerfile != "D" || g.IIDFile != "/tmp/i" || g.NoCache || g.ContextDir != "-ctx" {
		t.Fatalf("shorts = %+v %v", g, err)
	}
	if _, err := ParseArgs([]string{"--secret", "id=x", "."}); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("later flag = %v", err)
	}
	for _, bad := range [][]string{
		{}, {"a", "b"}, {"-"}, {"--bogus", "."}, {"-t"}, {"-qt"}, {"-x", "."}, {"--progress", "fancy", "."}, {"--pull=maybe", "."},
		{"--build-arg", "=x", "."}, {"-f", "-", "."}, {"--tag"},
	} {
		if _, err := ParseArgs(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestSolveOpt(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "Dev.Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	opt, names, err := solveOpt(Options{ContextDir: dir, Tags: []string{"app", "ghcr.io/o/r:v1"}, BuildArgs: map[string]string{"A": "1"},
		Labels: map[string]string{"l": "v"}, Target: "t", NoCache: true, Pull: true})
	if err != nil {
		t.Fatal(err)
	}
	a := opt.FrontendAttrs
	if opt.Frontend != "dockerfile.v0" || a["filename"] != "Dockerfile" || a["target"] != "t" || a["build-arg:A"] != "1" ||
		a["label:l"] != "v" || a["image-resolve-mode"] != "pull" || a["no-cache"] != "" {
		t.Fatalf("attrs = %v", a)
	}
	if _, ok := a["no-cache"]; !ok {
		t.Fatal("no-cache missing")
	}
	exp := opt.Exports[0]
	if exp.Type != "image" || exp.Attrs["unpack"] != "true" || exp.Attrs["name"] != "docker.io/library/app:latest,ghcr.io/o/r:v1" ||
		strings.Join(names, ",") != exp.Attrs["name"] {
		t.Fatalf("export = %+v", exp)
	}
	if opt.LocalMounts["context"] == nil || opt.LocalMounts["dockerfile"] == nil {
		t.Fatal("local mounts")
	}
	// another Dockerfile, no tags: a dangling name
	opt, _, err = solveOpt(Options{ContextDir: dir, Dockerfile: filepath.Join(dir, "sub", "Dev.Dockerfile")})
	if err != nil || opt.FrontendAttrs["filename"] != "Dev.Dockerfile" || opt.Exports[0].Attrs["dangling-name-prefix"] != DanglingPrefix {
		t.Fatalf("dangling = %+v %v", opt, err)
	}
	for _, o := range []Options{
		{ContextDir: filepath.Join(dir, "nope")},
		{ContextDir: dir, Dockerfile: filepath.Join(dir, "missing")},
		{ContextDir: dir, Dockerfile: filepath.Join(dir, "sub")},
		{ContextDir: dir, Tags: []string{"Bad Tag"}},
		{ContextDir: dir, Tags: []string{"app@sha256:" + strings.Repeat("a", 64)}},
	} {
		if _, _, err := solveOpt(o); err == nil {
			t.Errorf("%+v accepted", o)
		}
	}
	// only a lowercase dockerfile: BuildKit's fallback name
	low := t.TempDir()
	_ = os.WriteFile(filepath.Join(low, "dockerfile"), []byte("FROM scratch\n"), 0o644)
	if opt, _, err := solveOpt(Options{ContextDir: low}); err != nil || opt.FrontendAttrs["filename"] != "dockerfile" {
		t.Fatalf("lowercase = %v %v", opt.FrontendAttrs, err)
	}
	if displayMode("") != "auto" || displayMode("plain") != "plain" {
		t.Fatal("displayMode")
	}
}

func TestRunErrors(t *testing.T) {
	if _, err := Run(context.Background(), "unix:///nonexistent", Options{ContextDir: "/nonexistent"}, os.Stderr); err == nil {
		t.Fatal("bad context accepted")
	}
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0o644)
	ctx, cancel := context.WithTimeout(context.Background(), 2e9)
	defer cancel()
	if _, err := Run(ctx, "unix://"+filepath.Join(dir, "no.sock"), Options{ContextDir: dir, Progress: "quiet"}, os.Stderr); err == nil {
		t.Fatal("missing daemon built")
	}
}

func TestParsePublishFlags(t *testing.T) {
	c, err := ParseArgs([]string{"--platform", "linux/amd64,linux/arm64", "--platform=linux/arm64/v8", "--push", "--sbom",
		"--provenance=mode=max", "-t", "ghcr.io/o/r:v1", "."})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.Platforms, ",") != "linux/amd64,linux/arm64" || !c.Push || !c.SBOM || c.Provenance != "max" {
		t.Fatalf("= %+v", c.Options)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--provenance", "."}, "min"},
		{[]string{"--provenance=true", "."}, "min"},
		{[]string{"--provenance=mode=min", "."}, "min"},
		{[]string{"--provenance=false", "."}, ""},
		{[]string{"--sbom=false", "--provenance=0", "."}, ""},
	} {
		c, err := ParseArgs(tc.args)
		if err != nil || c.Provenance != tc.want || c.SBOM {
			t.Errorf("%v = %q %v %v", tc.args, c.Provenance, c.SBOM, err)
		}
	}
	for _, bad := range [][]string{
		{"--platform", "windows/amd64", "."}, {"--platform", "linux/bogus", "."}, {"--platform", "", "."}, {"--platform", "linux/amd64,", "."},
		{"--provenance=mode=huge", "."}, {"--provenance=maybe", "."}, {"--push", "."}, {"--push=maybe", "-t", "a", "."},
	} {
		if _, err := ParseArgs(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if _, err := ParseArgs([]string{"--push", "-t", "a", "."}); err != nil {
		t.Errorf("push with a tag: %v", err)
	}
}

func TestSolveOptPublish(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	opt, _, err := solveOpt(Options{ContextDir: dir, Tags: []string{"ghcr.io/o/r:v1"}, Platforms: []string{"linux/amd64", "linux/arm64"},
		Push: true, SBOM: true, Provenance: "max"})
	if err != nil {
		t.Fatal(err)
	}
	a, e := opt.FrontendAttrs, opt.Exports[0].Attrs
	if a["platform"] != "linux/amd64,linux/arm64" || a["attest:sbom"] != "" || a["attest:provenance"] != "mode=max" {
		t.Errorf("frontend = %v", a)
	}
	if _, ok := a["attest:sbom"]; !ok {
		t.Error("no sbom attestation")
	}
	if e["push"] != "true" || e["unpack"] != "true" {
		t.Errorf("export = %v", e)
	}
	opt, _, _ = solveOpt(Options{ContextDir: dir, Tags: []string{"a"}})
	for _, k := range []string{"platform", "attest:sbom", "attest:provenance"} {
		if _, ok := opt.FrontendAttrs[k]; ok {
			t.Errorf("%s set without its flag", k)
		}
	}
	if _, ok := opt.Exports[0].Attrs["push"]; ok {
		t.Error("push set without --push")
	}
}
