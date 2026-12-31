package apiserver

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	authnuser "k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/authorization/authorizer"
)

type aliceOnly struct{}

func (aliceOnly) Authorize(_ context.Context, a Attributes) (Decision, string, error) {
	if a.User.Name == "alice" {
		return DecisionAllow, "alice may", nil
	}
	if a.Verb == "get" {
		return DecisionNoOpinion, "", nil
	}
	return DecisionDeny, "no", nil
}

func TestWebhookAuthorizer(t *testing.T) {
	s, _ := testServer(t)
	a := webhookAuthorizer{s}
	at := authorizer.AttributesRecord{User: &authnuser.DefaultInfo{Name: "bob"}, Verb: "create", Resource: "configmaps", ResourceRequest: true}
	if d, _, _ := a.Authorize(context.Background(), at); d != authorizer.DecisionAllow {
		t.Fatal("without an authorizer, all is allowed")
	}
	s.SetAuthorizer(aliceOnly{})
	if d, _, _ := a.Authorize(context.Background(), at); d != authorizer.DecisionDeny {
		t.Fatal("bob may not")
	}
	at.Verb = "get"
	if d, _, _ := a.Authorize(context.Background(), at); d != authorizer.DecisionNoOpinion {
		t.Fatal("no opinion")
	}
	at.User = &authnuser.DefaultInfo{Name: "alice"}
	if d, reason, _ := a.Authorize(context.Background(), at); d != authorizer.DecisionAllow || reason != "alice may" {
		t.Fatal("alice may")
	}
}

func TestPostWebhookErrors(t *testing.T) {
	ca, cert := testCert(t)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("timeout") != "2s" {
			http.Error(w, "no timeout", http.StatusBadRequest)
			return
		}
		if r.URL.Path == "/garbage" {
			_, _ = w.Write([]byte("not json"))
			return
		}
		http.Error(w, strings.Repeat("x", 300), http.StatusInternalServerError)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	var out map[string]any
	err := postWebhook(context.Background(), webhookTarget{url: u, caBundle: ca}, 2*time.Second, map[string]any{}, &out)
	if err == nil || !strings.Contains(err.Error(), "500") || !strings.HasSuffix(err.Error(), "...") {
		t.Fatalf("500: %v", err)
	}
	u.Path = "/garbage"
	if err := postWebhook(context.Background(), webhookTarget{url: u, caBundle: ca}, 2*time.Second, map[string]any{}, &out); err == nil ||
		!strings.Contains(err.Error(), "decode the answer") {
		t.Fatalf("garbage: %v", err)
	}
	s, _ := testServer(t)
	bad := "https://[::1"
	if _, err := s.webhookTarget(admissionregistrationv1.WebhookClientConfig{URL: &bad}); err == nil {
		t.Fatal("a bad url")
	}
	plain := "http://hook.example.com"
	if _, err := s.webhookTarget(admissionregistrationv1.WebhookClientConfig{URL: &plain}); err == nil {
		t.Fatal("http")
	}
	if _, err := s.webhookTarget(admissionregistrationv1.WebhookClientConfig{}); err == nil {
		t.Fatal("no client config")
	}
}
