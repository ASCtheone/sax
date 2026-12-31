package cli

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/asc/sax/kube/internal/join"
)

// asNode is a copy of conf that authenticates with the node's
// certificate c, and nothing else: an agent acts as its node
// (system:node:NAME, in system:nodes), so the Node authorizer and
// NodeRestriction hold it to its own pods, whatever its kubeconfig's user
// is. On a control-plane server that user is the admin (the kubeconfig
// sax k init and join --control-plane gave its agent, and still give it
// on a server set up before k9.3): the admin's credentials then serve
// only to have the node's certificate signed, never for the agent's work.
func asNode(conf *rest.Config, c *tls.Certificate) (*rest.Config, error) {
	if c == nil || len(c.Certificate) == 0 || c.PrivateKey == nil {
		return nil, errors.New("the node has no certificate to act as it with")
	}
	key, err := x509.MarshalPKCS8PrivateKey(c.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("the node's key: %w", err)
	}
	var certs []byte
	for _, der := range c.Certificate {
		certs = append(certs, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	out := rest.CopyConfig(conf)
	out.Username, out.Password = "", ""
	out.BearerToken, out.BearerTokenFile = "", ""
	out.AuthProvider, out.AuthConfigPersister, out.ExecProvider = nil, nil, nil
	out.Impersonate = rest.ImpersonationConfig{}
	out.CertFile, out.KeyFile = "", ""
	out.CertData, out.KeyData = certs, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})
	return out, nil
}

// identityTimeout bounds the agent's question of who it is.
const identityTimeout = 30 * time.Second

// reportIdentity logs who the API server takes the agent for (a
// SelfSubjectReview, as kubectl auth whoami asks), and warns when that is
// not node: the evidence, in its log, that the agent is held to its own
// node. A server too old to answer leaves it unsaid; tests replace it.
var reportIdentity = func(ctx context.Context, client kubernetes.Interface, node string, logf func(string, ...any)) {
	ctx, cancel := context.WithTimeout(ctx, identityTimeout)
	defer cancel()
	r, err := client.AuthenticationV1().SelfSubjectReviews().Create(ctx, &authenticationv1.SelfSubjectReview{}, metav1.CreateOptions{})
	if err != nil {
		logf("couldn't ask the API server who this agent is: %v", err)
		return
	}
	logf("%s", identityLine(r.Status.UserInfo, node))
}

// identityLine is what reportIdentity says of u, the agent of node.
func identityLine(u authenticationv1.UserInfo, node string) string {
	groups := strings.Join(u.Groups, ", ")
	if u.Username != join.NodeUserPrefix+node || !slices.Contains(u.Groups, join.NodesGroup) || slices.Contains(u.Groups, join.AdminGroup) {
		return fmt.Sprintf("WARNING: the API server takes this agent for %s (%s), not node %s: it isn't held to its own node", u.Username, groups, node)
	}
	return fmt.Sprintf("acting as %s (%s)", u.Username, groups)
}
