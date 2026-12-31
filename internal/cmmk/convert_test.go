package cmmk

import (
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/asc/sax/internal/cmm"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// load reads the compose project in dir.
func load(t *testing.T, dir, name string) *types.Project {
	t.Helper()
	p, err := cmm.Load(context.Background(), cmm.LoadOptions{WorkingDir: dir, Name: name, Cluster: true})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// render is a result as the golden files hold it: the notes, then YAML.
func render(t *testing.T, r Result) string {
	t.Helper()
	y, err := YAML(r.Objects)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, n := range r.Notes {
		b.WriteString("# note: " + n + "\n")
	}
	b.Write(y)
	return b.String()
}

// TestConvertGolden converts the example projects in testdata and
// compares with want.yaml (go test -update rewrites them).
func TestConvertGolden(t *testing.T) {
	for _, name := range []string{"shop", "minimal"} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join("testdata", name)
			res, err := Convert(load(t, dir, name), Options{ReadFile: os.ReadFile})
			if err != nil {
				t.Fatal(err)
			}
			got := render(t, res)
			golden := filepath.Join(dir, "want.yaml")
			if *update {
				if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Errorf("%s differs from %s:\n%s", name, golden, got)
			}
		})
	}
}

// project writes a compose file and loads it.
func project(t *testing.T, compose string, env ...string) *types.Project {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	p := load(t, dir, "demo")
	for i := 0; i+1 < len(env); i += 2 {
		p.Environment[env[i]] = env[i+1]
	}
	return p
}

func TestConvertErrors(t *testing.T) {
	cases := []struct {
		name, compose string
		opts          Options
		want          []string
	}{
		{"bind mount", "services:\n  web:\n    image: nginx\n    volumes: [./site:/usr/share/nginx/html]\n",
			Options{}, []string{"bind mount", "use a named volume, or configs"}},
		{"no image", "services:\n  app:\n    build: .\n", Options{}, []string{"service app has no image"}},
		{"runtime", "services:\n  a:\n    image: x\n    x-sax-k: {runtime: wasm}\n", Options{}, []string{`x-sax-k.runtime "wasm"`}},
		{"clash", "services:\n  a_b:\n    image: x\n  a-b:\n    image: x\n", Options{}, []string{`both become "a-b"`}},
		{"global", "services:\n  a:\n    image: x\n    deploy: {mode: global}\n", Options{}, []string{"deploy.mode global"}},
		{"volumes_from", "services:\n  a:\n    image: x\n  b:\n    image: x\n    volumes_from: [a]\n", Options{}, []string{"volumes_from"}},
		{"config file without reader", "services:\n  a:\n    image: x\n    configs: [c]\nconfigs:\n  c:\n    file: ./c.txt\n",
			Options{}, []string{"config c: no content"}},
		{"config file unreadable", "services:\n  a:\n    image: x\n    configs: [c]\nconfigs:\n  c:\n    file: ./c.txt\n",
			Options{ReadFile: func(string) ([]byte, error) { return nil, errors.New("gone") }}, []string{"config c: gone"}},
		{"secret env unset", "services:\n  a:\n    image: x\n    secrets: [s]\nsecrets:\n  s:\n    environment: NOPE_UNSET_VAR\n",
			Options{}, []string{"environment variable NOPE_UNSET_VAR is not set"}},
		{"image volume", "services:\n  a:\n    image: x\n    volumes:\n      - type: image\n        source: alpine\n        target: /img\n",
			Options{}, []string{"volume type image"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Convert(project(t, c.compose), c.opts)
			if err == nil {
				t.Fatal("no error")
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q lacks %q", err, w)
				}
			}
		})
	}
	bad := &types.Project{Name: "-bad-"}
	if _, err := Convert(bad, Options{}); err == nil {
		t.Error("bad project name: no error")
	}
}

func TestConvertDetails(t *testing.T) {
	p := project(t, `services:
  a:
    image: x
    user: postgres
    network_mode: host
    restart: on-failure
    cpus: 1.5
    mem_limit: 1g
    ports: ["8000-8001:80-81", "53:53/udp", "80"]
    expose: ["7000-7001"]
    secrets:
      - source: s
        target: token
    configs: [bin]
    volumes:
      - vol:/v
    deploy:
      update_config: {order: start-first}
  b:
    image: y
    healthcheck: {test: ["NONE"]}
    pull_policy: missing
    privileged: true
    cap_add: [NET_ADMIN]
  c:
    image: z
    healthcheck: {test: "exit 0"}
    pull_policy: never
volumes:
  vol:
    driver: nfs
    driver_opts: {size: 2Gi}
secrets:
  s:
    environment: TOKEN
configs:
  bin:
    file: ./bin
`, "TOKEN", "t0k")
	res, err := Convert(p, Options{ReadFile: func(string) ([]byte, error) { return []byte{0xff}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	got := render(t, res)
	for _, want := range []string{
		`user "postgres" is left out`, "network_mode host is ignored", `restart "on-failure" becomes Always`,
		`expose "7000-7001" is left out`, "port 53 is published on a node port",
		"driver nfs is ignored", "storage: 2Gi", "cpu: 1500m", `memory: "1073741824"`, "mountPath: /run/secrets/token",
		"binaryData:", "content: dDBr", "imagePullPolicy: IfNotPresent", "imagePullPolicy: Never", "privileged: true",
		"- NET_ADMIN", "- exit 0", "protocol: UDP",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Recreate") || strings.Contains(got, "NONE") {
		t.Errorf("start-first or a NONE healthcheck leaked:\n%s", got)
	}
}

func TestNames(t *testing.T) {
	cases := map[string]string{"web": "web", "Hello_World": "hello-world", "a..b": "a-b", "__": "x",
		strings.Repeat("a", 70): strings.Repeat("a", 63)}
	for in, want := range cases {
		if got := dnsName(in); got != want {
			t.Errorf("dnsName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := Selector("shop"); got != "app.kubernetes.io/managed-by=sax-cmm,sax-cmm/project=shop" {
		t.Errorf("selector %q", got)
	}
	if u, g, ok := numericUser("1:x"); ok || u != nil || g != nil {
		t.Error("1:x parsed")
	}
}
