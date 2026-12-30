package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/client-go/kubernetes"

	"github.com/asc/sax/kube/internal/agent"
)

const testKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: c
  cluster: {server: "https://k.example.com:6443"}
contexts:
- name: c
  context: {cluster: c, user: u}
current-context: c
users:
- name: u
  user: {token: test}
`

func TestAgentCommand(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "kc")
	if err := os.WriteFile(kc, []byte(testKubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	var got agent.Options
	old := runAgent
	t.Cleanup(func() { runAgent = old })
	runAgent = func(_ context.Context, client kubernetes.Interface, _ agent.Engine, o agent.Options) error {
		got = o
		return nil
	}
	e, _, errOut := testEnv(t, "")
	args := []string{"agent", "--kubeconfig", kc, "--node-name", "n1", "--node-ip", "192.0.2.5", "--labels", "zone=a, tier=web",
		"--engine", "unix:///tmp/e.sock", "--pause-image", "mirror.example.com/pause:3.10"}
	if code := Run(context.Background(), args, e); code != 0 {
		t.Fatalf("%d %s", code, errOut.String())
	}
	if got.NodeName != "n1" || got.NodeIP != "192.0.2.5" || got.Labels["zone"] != "a" || got.Labels["tier"] != "web" || got.PauseImage != "mirror.example.com/pause:3.10" ||
		!strings.HasPrefix(got.Version, "v1.") || !strings.Contains(got.Version, "-sax.") {
		t.Errorf("options %+v", got)
	}
	if !strings.Contains(errOut.String(), "engine /tmp/e.sock, API server https://k.example.com:6443") {
		t.Errorf("log %q", errOut.String())
	}
}

func TestEngineSocket(t *testing.T) {
	for _, c := range []struct{ flag, env, want string }{
		{"", "", defaultEngine},
		{"", "unix:///x/docker.sock", "/x/docker.sock"},
		{"/y.sock", "unix:///x/docker.sock", "/y.sock"},
	} {
		if got, err := engineSocket(c.flag, c.env); err != nil || got != c.want {
			t.Errorf("%q %q: %q %v", c.flag, c.env, got, err)
		}
	}
}
