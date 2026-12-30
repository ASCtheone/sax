package ingress

import (
	"net/http"
	"strings"
)

// ACME HTTP-01 challenges, answered by every node's ingress: the
// controller that orders certificates puts each pending challenge's key
// authorization in a secret, by token.
const (
	// ACMEAnnotation on an Ingress asks for its TLS secrets to be
	// certificates from the ACME CA (kube-lego's and cert-manager's).
	ACMEAnnotation      = "kubernetes.io/tls-acme"
	ChallengeNamespace  = "kube-system"
	ChallengeSecret     = "sax-acme-http01"
	challengePathPrefix = "/.well-known/acme-challenge/"
)

// answerChallenge serves a pending challenge's key authorization, on any
// host, as ACME CAs ask for it; false if r isn't one.
func (t *Table) answerChallenge(w http.ResponseWriter, r *http.Request) bool {
	token, ok := strings.CutPrefix(r.URL.Path, challengePathPrefix)
	if !ok || token == "" {
		return false
	}
	auth, ok := t.challenges[token]
	if !ok {
		return false
	}
	w.Header().Set("Content-Type", "text/plain")
	_, _ = w.Write([]byte(auth))
	return true
}
