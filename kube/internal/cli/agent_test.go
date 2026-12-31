package cli

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/asc/sax/kube/internal/agent"
	"github.com/asc/sax/kube/internal/hostnet"
	"github.com/asc/sax/kube/internal/proxy"
)

const testKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: c
  cluster: {server: "https://k.example.com:6443", %s}
contexts:
- name: c
  context: {cluster: c, user: u}
current-context: c
users:
- name: u
  user: {token: test}
`

// stubNodeCert gives the agent a self-signed node certificate (not the
// CA's), or err, and asks the API server nothing of who it is.
func stubNodeCert(t *testing.T, err error) {
	old, oldID := getNodeCert, reportIdentity
	t.Cleanup(func() { getNodeCert, reportIdentity = old, oldID })
	c := testNodeCert(t, "n1")
	getNodeCert = func(context.Context, *rest.Config, *x509.CertPool, string, string, string, time.Time) (*tls.Certificate, error) {
		if err != nil {
			return nil, err
		}
		return c, nil
	}
	reportIdentity = func(context.Context, kubernetes.Interface, string, func(string, ...any)) {}
}

// testNodeCert is a self-signed certificate for system:node:name.
func testNodeCert(t *testing.T, name string) *tls.Certificate {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "system:node:" + name, Organization: []string{"system:nodes"}},
		NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}

func TestAgentCommand(t *testing.T) {
	stubNodeCert(t, nil)
	kc := writeKubeconfig(t, "certificate-authority-data: "+base64.StdEncoding.EncodeToString(testCA(t)))
	var got agent.Options
	old := runAgent
	t.Cleanup(func() { runAgent = old })
	runAgent = func(_ context.Context, client kubernetes.Interface, _ agent.Engine, o agent.Options) error {
		got = o
		return nil
	}
	oldNet := newHostNet
	t.Cleanup(func() { newHostNet = oldNet })
	var netCfg hostnet.Config
	newHostNet = func(c hostnet.Config) (agent.HostNetwork, error) {
		netCfg = c
		return fakeNet{}, nil
	}
	e, _, errOut := testEnv(t, "")
	args := []string{"agent", "--kubeconfig", kc, "--node-name", "n1", "--node-ip", "192.0.2.5", "--labels", "zone=a, tier=web",
		"--engine", "unix:///tmp/e.sock", "--pause-image", "mirror.example.com/pause:3.10", "--max-micro-vms", "4",
		"--pod-network", "--tunnel-port", "51999"}
	if code := Run(context.Background(), args, e); code != 0 {
		t.Fatalf("%d %s", code, errOut.String())
	}
	if got.NodeName != "n1" || got.NodeIP != "192.0.2.5" || got.Labels["zone"] != "a" || got.Labels["tier"] != "web" || got.PauseImage != "mirror.example.com/pause:3.10" || got.MaxMicroVMs != 4 ||
		!strings.HasPrefix(got.Version, "v1.") || !strings.Contains(got.Version, "-sax.") {
		t.Errorf("options %+v", got)
	}
	if got.PodNetwork == nil || netCfg.Port != 51999 || netCfg.DataDir == "" || got.DataDir != netCfg.DataDir || got.ClusterDomain != "cluster.local" {
		t.Errorf("pod network %+v %+v", got.PodNetwork, netCfg)
	}
	for _, bad := range [][]string{{"--tunnel-port", "0"}, {"--pod-network", "--tunnel-port", "70000"}} {
		if code := Run(context.Background(), append([]string{"agent", "--kubeconfig", kc}, bad...), e); code != 2 {
			t.Errorf("%v: %d", bad, code)
		}
	}
	newHostNet = func(hostnet.Config) (agent.HostNetwork, error) { return nil, errors.New("no network here") }
	if code := Run(context.Background(), []string{"agent", "--kubeconfig", kc, "--pod-network"}, e); code != 1 ||
		!strings.Contains(errOut.String(), "no network here") {
		t.Errorf("a pod network that fails: %d", code)
	}
	got = agent.Options{}
	if code := Run(context.Background(), []string{"agent", "--kubeconfig", kc, "--pod-network=false"}, e); code != 0 || got.PodNetwork != nil {
		t.Errorf("no pod network: %d %v", code, got.PodNetwork)
	}
	if !strings.Contains(errOut.String(), "engine /tmp/e.sock, API servers k.example.com:6443") {
		t.Errorf("log %q", errOut.String())
	}
}

// testCA is a self-signed certificate, as PEM.
func testCA(t *testing.T) []byte {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test-ca"}, IsCA: true,
		NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func writeKubeconfig(t *testing.T, ca string) string {
	kc := filepath.Join(t.TempDir(), "kc")
	if err := os.WriteFile(kc, []byte(fmt.Sprintf(testKubeconfig, ca)), 0o600); err != nil {
		t.Fatal(err)
	}
	return kc
}

func TestAgentCAs(t *testing.T) {
	old := runAgent
	t.Cleanup(func() { runAgent = old })
	var got *x509.CertPool
	runAgent = func(_ context.Context, _ kubernetes.Interface, _ agent.Engine, o agent.Options) error {
		got = o.ClientCAs
		return nil
	}
	stubNodeCert(t, nil)
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(caFile, testCA(t), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(t.TempDir(), "bad.crt")
	if err := os.WriteFile(bad, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		ca, want string
	}{
		{"certificate-authority: " + caFile, ""},
		{"insecure-skip-tls-verify: true", "has no certificate authority"},
		{"certificate-authority: " + bad, "certificate authority has no certificate"},
	} {
		e, _, errOut := testEnv(t, "")
		got = nil
		code := Run(context.Background(), []string{"agent", "--kubeconfig", writeKubeconfig(t, c.ca), "--pod-network=false"}, e)
		if c.want == "" && (code != 0 || got == nil) || c.want != "" && !strings.Contains(errOut.String(), c.want) {
			t.Errorf("%s: %d %q", c.ca, code, errOut.String())
		}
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

type fakeNet struct{}

func (fakeNet) Up(context.Context) (agent.Tunnel, error)     { return agent.Tunnel{}, nil }
func (fakeNet) Sync(context.Context, agent.NetPlan) error    { return nil }
func (fakeNet) Services(context.Context, proxy.Tables) error { return nil }

func TestAgentNodeCertFails(t *testing.T) {
	stubNodeCert(t, errors.New("no certificate for you"))
	e, _, errOut := testEnv(t, "")
	kc := writeKubeconfig(t, "certificate-authority-data: "+base64.StdEncoding.EncodeToString(testCA(t)))
	if code := Run(context.Background(), []string{"agent", "--kubeconfig", kc, "--pod-network=false"}, e); code != 1 || !strings.Contains(errOut.String(), "no certificate for you") {
		t.Fatalf("%d %q", code, errOut.String())
	}
}
