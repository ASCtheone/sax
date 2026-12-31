package apiserver

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"

	"github.com/asc/sax/kube/internal/store"
)

// webhookMaxResponse bounds a webhook's answer.
const webhookMaxResponse = maxBody

// webhookTarget is where a webhook's requests go: the URL to post to,
// the name its certificate must carry, and the CAs it must chain to
// (none: the system's).
type webhookTarget struct {
	url        *url.URL
	serverName string
	caBundle   []byte
}

// webhookTarget resolves a client config. A service is dialed at one of
// its ready endpoints, as the pod's IP: the API server reaches pods
// directly, its machine being a node on the pod network (WireGuard to
// the other nodes). A server whose machine has no route there (no agent
// on it, or its tunnels down) fails to dial, within the webhook's
// timeout, and the webhook's failurePolicy decides: Fail refuses the
// write (500), Ignore lets it through. A url webhook avoids that.
func (s *Server) webhookTarget(cc admissionregistrationv1.WebhookClientConfig) (webhookTarget, error) {
	if cc.URL != nil {
		u, err := url.Parse(*cc.URL)
		if err != nil {
			return webhookTarget{}, fmt.Errorf("webhook url: %w", err)
		}
		if u.Scheme != "https" {
			return webhookTarget{}, fmt.Errorf("webhook url %s: not https", u.Redacted())
		}
		return webhookTarget{url: u, caBundle: cc.CABundle}, nil
	}
	svc := cc.Service
	if svc == nil {
		return webhookTarget{}, errors.New("webhook has neither a url nor a service")
	}
	port := webhookDefaultPort
	if svc.Port != nil {
		port = *svc.Port
	}
	addr, err := s.serviceAddress(svc.Namespace, svc.Name, port)
	if err != nil {
		return webhookTarget{}, err
	}
	u := &url.URL{Scheme: "https", Host: addr}
	if svc.Path != nil {
		u.Path = *svc.Path
	}
	return webhookTarget{url: u, serverName: svc.Name + "." + svc.Namespace + ".svc", caBundle: cc.CABundle}, nil
}

// serviceAddress is a ready endpoint of service ns/name's port, from its
// EndpointSlices; an ExternalName service's name.
func (s *Server) serviceAddress(ns, name string, port int32) (string, error) {
	obj, err := s.getStored(s.byGV[corev1.SchemeGroupVersion]["services"], ns, name)
	if err != nil {
		return "", fmt.Errorf("service %s/%s: %w", ns, name, err)
	}
	svc := obj.(*corev1.Service)
	if svc.Spec.Type == corev1.ServiceTypeExternalName {
		return net.JoinHostPort(svc.Spec.ExternalName, strconv.Itoa(int(port))), nil
	}
	var portName string
	found := false
	for _, p := range svc.Spec.Ports {
		if p.Port == port {
			portName, found = p.Name, true
			break
		}
	}
	if !found {
		return "", fmt.Errorf("service %s/%s has no port %d", ns, name, port)
	}
	addrs, err := s.readyEndpoints(ns, name, portName)
	if err != nil {
		return "", err
	}
	if len(addrs) == 0 {
		return "", fmt.Errorf("service %s/%s has no ready endpoints for port %d", ns, name, port)
	}
	return addrs[rand.IntN(len(addrs))], nil
}

// readyEndpoints is the host:port of every ready endpoint of service
// ns/name's port portName.
func (s *Server) readyEndpoints(ns, name, portName string) ([]string, error) {
	res := s.byGV[discoveryv1.SchemeGroupVersion]["endpointslices"]
	l, err := s.st.List(res.prefix(ns), store.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("service %s/%s's endpoints: %w", ns, name, err)
	}
	var addrs []string
	for _, kv := range l.Items {
		obj, err := res.decodeStored(kv)
		if err != nil {
			continue
		}
		es := obj.(*discoveryv1.EndpointSlice)
		if es.Labels[discoveryv1.LabelServiceName] != name {
			continue
		}
		for _, p := range es.Ports {
			if p.Port == nil || (p.Name == nil && portName != "") || (p.Name != nil && *p.Name != portName) {
				continue
			}
			for _, ep := range es.Endpoints {
				if ep.Conditions.Ready != nil && !*ep.Conditions.Ready {
					continue
				}
				for _, a := range ep.Addresses {
					addrs = append(addrs, net.JoinHostPort(a, strconv.Itoa(int(*p.Port))))
				}
			}
		}
	}
	return addrs, nil
}

// webhookTransports are shared by every webhook with the same server
// name and CAs, so that calls reuse connections.
var webhookTransports = struct {
	sync.Mutex
	m map[string]*http.Transport
}{m: map[string]*http.Transport{}}

// webhookMaxTransports bounds the cache; past it, it starts over.
const webhookMaxTransports = 256

func webhookTransport(t webhookTarget) (*http.Transport, error) {
	key := t.serverName + "\x00" + string(t.caBundle)
	webhookTransports.Lock()
	defer webhookTransports.Unlock()
	if tr := webhookTransports.m[key]; tr != nil {
		return tr, nil
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: t.serverName}
	if len(t.caBundle) > 0 {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(t.caBundle) {
			return nil, errors.New("caBundle holds no PEM certificate")
		}
		cfg.RootCAs = pool
	}
	tr := &http.Transport{TLSClientConfig: cfg, DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		ForceAttemptHTTP2: true, MaxIdleConnsPerHost: 4, IdleConnTimeout: 90 * time.Second}
	if len(webhookTransports.m) >= webhookMaxTransports {
		for k, old := range webhookTransports.m {
			old.CloseIdleConnections()
			delete(webhookTransports.m, k)
		}
	}
	webhookTransports.m[key] = tr
	return tr, nil
}

// postWebhook posts in as JSON to t and decodes the answer into out,
// within timeout; it adds Kubernetes' timeout parameter.
func postWebhook(ctx context.Context, t webhookTarget, timeout time.Duration, in, out any) error {
	tr, err := webhookTransport(t)
	if err != nil {
		return err
	}
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	u := *t.url
	q := u.Query()
	q.Set("timeout", timeout.String())
	u.RawQuery = q.Encode()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mediaJSON)
	req.Header.Set("Accept", mediaJSON)
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, webhookMaxResponse+1))
	if err != nil {
		return fmt.Errorf("read the answer: %w", err)
	}
	if len(data) > webhookMaxResponse {
		return fmt.Errorf("the answer is over %d bytes", webhookMaxResponse)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the server answered %s: %s", resp.Status, truncate(string(data), 256))
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decode the answer: %w", err)
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
