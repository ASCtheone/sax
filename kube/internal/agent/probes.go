package agent

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// prober runs a container's probes for one run of it.
type prober struct {
	startup, liveness, readiness probeState
	started                      bool // the startup probe passed (or there is none)
	ready                        bool
}

// probeState is one probe's results so far.
type probeState struct {
	last                 time.Time
	successes, failures  int32
	passing, initialized bool
}

func newProber(c *corev1.Container) *prober {
	return &prober{started: c.StartupProbe == nil, ready: c.ReadinessProbe == nil}
}

// verdict is what a round of probes found.
type verdict struct {
	kill bool   // liveness or startup failed: restart the container
	why  string // and why
	// unhealthy are this round's failed probes, as the kubelet's
	// Unhealthy events say them ("Readiness probe failed: ...")
	unhealthy []string
}

// probeFunc runs one probe once: nil is a success.
type probeFunc func(ctx context.Context, p *corev1.Probe) error

// run runs the probes that are due, for a container started at since.
func (pr *prober) run(ctx context.Context, c *corev1.Container, since, now time.Time, do probeFunc) verdict {
	var v verdict
	if !pr.started {
		ok, fail, why := pr.startup.step(ctx, c.StartupProbe, since, now, do)
		v.failed("Startup", why)
		if fail {
			v.kill, v.why = true, "startup probe failed: "+why
			return v
		} else if ok {
			pr.started = true
		}
		if !pr.started {
			return v
		}
	}
	if c.LivenessProbe != nil {
		_, fail, why := pr.liveness.step(ctx, c.LivenessProbe, since, now, do)
		v.failed("Liveness", why)
		if fail {
			v.kill, v.why = true, "liveness probe failed: "+why
			return v
		}
	}
	if c.ReadinessProbe != nil {
		_, _, why := pr.readiness.step(ctx, c.ReadinessProbe, since, now, do)
		v.failed("Readiness", why)
		pr.ready = pr.readiness.passing
	}
	return v
}

// failed notes a failed attempt of the kind of probe, if why says one.
func (v *verdict) failed(kind, why string) {
	if why != "" {
		v.unhealthy = append(v.unhealthy, probeFailed(kind, why))
	}
}

// step runs the probe if it is due, and is whether it has passed (its
// success threshold reached) or failed (its failure threshold); why is
// set for every failed attempt.
func (s *probeState) step(ctx context.Context, p *corev1.Probe, since, now time.Time, do probeFunc) (passed, failed bool, why string) {
	period := orDefault(p.PeriodSeconds, 10)
	if now.Before(since.Add(time.Duration(p.InitialDelaySeconds)*time.Second)) || (!s.last.IsZero() && now.Sub(s.last) < time.Duration(period)*time.Second) {
		return false, false, ""
	}
	s.last = now
	pctx, cancel := context.WithTimeout(ctx, time.Duration(orDefault(p.TimeoutSeconds, 1))*time.Second)
	err := do(pctx, p)
	cancel()
	if err == nil {
		s.successes++
		s.failures = 0
		if s.successes >= orDefault(p.SuccessThreshold, 1) {
			s.passing = true
		}
		return s.passing, false, ""
	}
	s.failures++
	s.successes = 0
	if s.failures >= orDefault(p.FailureThreshold, 3) {
		s.passing = false
		return false, true, err.Error()
	}
	return false, false, err.Error()
}

func orDefault(v, d int32) int32 {
	if v <= 0 {
		return d
	}
	return v
}

// probeVia is how a container's probes run: exec in it, or HTTP and TCP
// to the pod's IP.
func probeVia(e Engine, id string, c *corev1.Container, podIP string) probeFunc {
	return func(ctx context.Context, p *corev1.Probe) error {
		switch {
		case p.Exec != nil:
			code, err := e.Exec(ctx, id, p.Exec.Command)
			if err != nil {
				return err
			}
			if code != 0 {
				return fmt.Errorf("command exited with %d", code)
			}
			return nil
		case p.HTTPGet != nil:
			return httpProbe(ctx, p.HTTPGet, c, podIP)
		case p.TCPSocket != nil:
			port, err := resolvePort(p.TCPSocket.Port, c)
			if err != nil {
				return err
			}
			host := p.TCPSocket.Host
			if host == "" {
				host = podIP
			}
			var d net.Dialer
			conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
			if err != nil {
				return err
			}
			return conn.Close()
		case p.GRPC != nil:
			// a gRPC health check isn't spoken yet: the port answering will do
			var d net.Dialer
			conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(podIP, strconv.Itoa(int(p.GRPC.Port))))
			if err != nil {
				return err
			}
			return conn.Close()
		}
		return nil
	}
}

func httpProbe(ctx context.Context, g *corev1.HTTPGetAction, c *corev1.Container, podIP string) error {
	port, err := resolvePort(g.Port, c)
	if err != nil {
		return err
	}
	host := g.Host
	if host == "" {
		host = podIP
	}
	scheme := strings.ToLower(string(g.Scheme))
	if scheme == "" {
		scheme = "http"
	}
	p := g.Path
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+"://"+net.JoinHostPort(host, strconv.Itoa(port))+p, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "sax-k-probe")
	for _, h := range g.HTTPHeaders {
		if strings.EqualFold(h.Name, "Host") {
			req.Host = h.Value
			continue
		}
		req.Header.Add(h.Name, h.Value)
	}
	// probes don't check certificates, as Kubernetes' don't
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP probe failed with statuscode: %d", resp.StatusCode)
	}
	return nil
}

// resolvePort is a probe's port: a number, or a container port's name.
func resolvePort(p intstr.IntOrString, c *corev1.Container) (int, error) {
	if p.Type == intstr.Int {
		return p.IntValue(), nil
	}
	for _, cp := range c.Ports {
		if cp.Name == p.StrVal {
			return int(cp.ContainerPort), nil
		}
	}
	if n, err := strconv.Atoi(p.StrVal); err == nil {
		return n, nil
	}
	return 0, fmt.Errorf("no port named %q", p.StrVal)
}
