package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/asc/sax/kube/internal/agent"
)

// A control-plane server's agent, given the admin's kubeconfig (as sax k
// init gave it, before k9.3), acts as its node: the server takes it for
// system:node:NAME and the Node authorizer refuses it a secret no pod of
// its uses.
func TestServerAgentActsAsNode(t *testing.T) {
	e := startServer(t)
	admin := filepath.Join(e.DataDir, kubeconfigFile)
	conf, err := clientcmd.BuildConfigFromFlags("", admin)
	if err != nil {
		t.Fatal(err)
	}
	adminClient := kubernetes.NewForConfigOrDie(conf)
	ctx := context.Background()
	if _, err := adminClient.CoreV1().Secrets("default").Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "s"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	old := runAgent
	t.Cleanup(func() { runAgent = old })
	clients := make(chan kubernetes.Interface, 1)
	runAgent = func(_ context.Context, client kubernetes.Interface, _ agent.Engine, _ agent.Options) error {
		clients <- client
		return nil
	}
	ae, _, errOut := testEnv(t, "")
	actx, cancel := context.WithCancel(ctx)
	defer cancel()
	if code := Run(actx, []string{"agent", "--kubeconfig", admin, "--data-dir", t.TempDir(), "--node-name", "n1", "--node-ip", "127.0.0.1",
		"--pod-network=false"}, ae); code != 0 {
		t.Fatalf("agent: %d %s", code, errOut.String())
	}
	client := <-clients
	r, err := client.AuthenticationV1().SelfSubjectReviews().Create(ctx, &authenticationv1.SelfSubjectReview{}, metav1.CreateOptions{})
	if err != nil || r.Status.UserInfo.Username != "system:node:n1" || !slices.Contains(r.Status.UserInfo.Groups, "system:nodes") {
		t.Fatalf("the agent is %+v (%v)", r, err)
	}
	if _, err := client.CoreV1().Secrets("default").Get(ctx, "s", metav1.GetOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("the agent read a secret no pod of its uses: %v", err)
	}
	if _, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{}); err != nil {
		t.Errorf("the agent lists nodes: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(errOut.String(), "acting as system:node:n1 (system:nodes") {
		if time.Now().After(deadline) {
			t.Fatalf("no identity in the log: %q", errOut.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestAsNode(t *testing.T) {
	c := testNodeCert(t, "n1")
	admin := &rest.Config{Host: "https://k.example.com:6443", BearerToken: "tok", BearerTokenFile: "/tok", Username: "u", Password: "p",
		Impersonate:     rest.ImpersonationConfig{UserName: "someone"},
		TLSClientConfig: rest.TLSClientConfig{CAData: []byte("ca"), CertFile: "/admin.crt", KeyFile: "/admin.key", ServerName: "sax-k"}}
	got, err := asNode(admin, c)
	if err != nil {
		t.Fatal(err)
	}
	if got.BearerToken != "" || got.BearerTokenFile != "" || got.Username != "" || got.Password != "" || got.Impersonate.UserName != "" ||
		got.CertFile != "" || got.KeyFile != "" {
		t.Errorf("the kubeconfig's credentials kept: %+v", got)
	}
	if got.Host != admin.Host || string(got.CAData) != "ca" || got.ServerName != "sax-k" {
		t.Errorf("the server's settings lost: %+v", got)
	}
	pair, err := tls.X509KeyPair(got.CertData, got.KeyData)
	if err != nil || !bytes.Equal(pair.Certificate[0], c.Certificate[0]) {
		t.Fatalf("not the node's certificate: %v", err)
	}
	// the original is untouched
	if admin.CertFile != "/admin.crt" || admin.BearerToken != "tok" || admin.CertData != nil {
		t.Errorf("asNode changed its input: %+v", admin)
	}
	for _, bad := range []*tls.Certificate{nil, {}, {Certificate: c.Certificate}} {
		if _, err := asNode(admin, bad); err == nil {
			t.Errorf("%v: no error", bad)
		}
	}
	if _, err := asNode(admin, &tls.Certificate{Certificate: c.Certificate, PrivateKey: "not a key"}); err == nil {
		t.Error("a bad key: no error")
	}
}

func TestIdentityLine(t *testing.T) {
	for _, c := range []struct {
		user   string
		groups []string
		warn   bool
	}{
		{"system:node:n1", []string{"system:nodes", "system:authenticated"}, false},
		{"sax-k-admin", []string{"system:masters", "system:authenticated"}, true},
		{"system:node:n2", []string{"system:nodes"}, true},
		{"system:node:n1", []string{"system:authenticated"}, true},
		{"system:node:n1", []string{"system:nodes", "system:masters"}, true},
	} {
		got := identityLine(authenticationv1.UserInfo{Username: c.user, Groups: c.groups}, "n1")
		if strings.HasPrefix(got, "WARNING") != c.warn || !strings.Contains(got, c.user) {
			t.Errorf("%s %v: %q", c.user, c.groups, got)
		}
	}
}

func TestReportIdentity(t *testing.T) {
	client := fake.NewSimpleClientset()
	client.PrependReactor("create", "selfsubjectreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &authenticationv1.SelfSubjectReview{Status: authenticationv1.SelfSubjectReviewStatus{
			UserInfo: authenticationv1.UserInfo{Username: "system:node:n1", Groups: []string{"system:nodes", "system:authenticated"}}}}, nil
	})
	var log []string
	logf := func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) }
	reportIdentity(context.Background(), client, "n1", logf)
	if len(log) != 1 || log[0] != "acting as system:node:n1 (system:nodes, system:authenticated)" {
		t.Errorf("log %q", log)
	}
	old := fake.NewSimpleClientset()
	old.PrependReactor("create", "selfsubjectreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("the server could not find the requested resource")
	})
	log = nil
	reportIdentity(context.Background(), old, "n1", logf)
	if len(log) != 1 || !strings.Contains(log[0], "couldn't ask") {
		t.Errorf("log %q", log)
	}
}
