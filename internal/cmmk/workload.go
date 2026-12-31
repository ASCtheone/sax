package cmmk

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/compose-spec/compose-go/v2/types"
)

// deployment is a service's Deployment.
func (c *converter) deployment(s types.ServiceConfig, name string, ports []port) Object {
	vols, mounts, writes := c.podVolumes(s)
	ctr := Container{
		Name: name, Image: s.Image, ImagePullPolicy: pullPolicy(s.PullPolicy),
		Command: s.Entrypoint, Args: s.Command, WorkingDir: s.WorkingDir,
		Env: env(s.Environment), Ports: containerPorts(ports), ReadinessProbe: c.probe(s),
		Resources: resources(s), VolumeMounts: mounts, SecurityContext: c.securityContext(s),
		Stdin: s.StdinOpen, TTY: s.Tty,
	}
	selector := map[string]string{LabelProject: c.p.Name, LabelService: name}
	spec := DeploymentSpec{
		Replicas: s.GetScale(),
		Selector: LabelSelector{MatchLabels: selector},
		Template: PodTemplate{
			Metadata: Meta{Labels: c.labels(name), Annotations: annotations(s.Labels)},
			Spec: PodSpec{Containers: []Container{ctr}, Volumes: vols, RuntimeClassName: c.runtimeClass(s),
				Hostname: s.Hostname, HostAliases: hostAliases(s.ExtraHosts), TerminationGracePeriodSeconds: grace(s.StopGracePeriod)},
		},
	}
	if writes && !startFirst(s) {
		// as sax cmm up --rollout: a service writing a volume stops before
		// its replacement starts, so two never write it at once
		spec.Strategy = &Strategy{Type: "Recreate"}
	}
	return Object{APIVersion: "apps/v1", Kind: "Deployment", Metadata: c.meta(name, name), Spec: spec}
}

func startFirst(s types.ServiceConfig) bool {
	return s.Deploy != nil && s.Deploy.UpdateConfig != nil && s.Deploy.UpdateConfig.Order == "start-first"
}

func pullPolicy(p string) string {
	switch p {
	case types.PullPolicyAlways:
		return "Always"
	case types.PullPolicyNever:
		return "Never"
	case types.PullPolicyMissing, types.PullPolicyIfNotPresent:
		return "IfNotPresent"
	}
	return ""
}

// env is the service's environment, sorted; variables without a value
// (unset in the shell compose read) are left out, as compose does.
func env(m types.MappingWithEquals) []EnvVar {
	var out []EnvVar
	for k, v := range m {
		if v != nil {
			out = append(out, EnvVar{Name: k, Value: *v})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// annotations carry the container labels: label values in Kubernetes
// are too restricted for them.
func annotations(l types.Labels) map[string]string {
	if len(l) == 0 {
		return nil
	}
	out := make(map[string]string, len(l))
	for k, v := range l {
		out[k] = v
	}
	return out
}

func hostAliases(h types.HostsList) []HostAlias {
	byIP := map[string][]string{}
	for host, ips := range h {
		for _, ip := range ips {
			byIP[ip] = append(byIP[ip], host)
		}
	}
	var out []HostAlias
	for ip, hosts := range byIP {
		sort.Strings(hosts)
		out = append(out, HostAlias{IP: ip, Hostnames: hosts})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].IP < out[j].IP })
	return out
}

func grace(d *types.Duration) *int64 {
	if d == nil {
		return nil
	}
	s := int64(math.Ceil(time.Duration(*d).Seconds()))
	return &s
}

// probe is the healthcheck as a readiness probe: compose's healthy is
// the pod's ready. It is no liveness probe, as docker does not restart an
// unhealthy container either.
func (c *converter) probe(s types.ServiceConfig) *Probe {
	hc := s.HealthCheck
	if hc == nil || hc.Disable || len(hc.Test) == 0 {
		return nil
	}
	var cmd []string
	switch hc.Test[0] {
	case "NONE":
		return nil
	case "CMD":
		cmd = hc.Test[1:]
	case "CMD-SHELL":
		cmd = []string{"/bin/sh", "-c", strings.Join(hc.Test[1:], " ")}
	default:
		cmd = []string{"/bin/sh", "-c", strings.Join(hc.Test, " ")}
	}
	p := &Probe{Exec: ExecAction{Command: cmd}, PeriodSeconds: seconds(hc.Interval), TimeoutSeconds: seconds(hc.Timeout),
		InitialDelaySeconds: seconds(hc.StartPeriod)}
	if hc.Retries != nil {
		p.FailureThreshold = int(*hc.Retries)
	}
	return p
}

// seconds is d rounded up to whole seconds, 0 when unset.
func seconds(d *types.Duration) int {
	if d == nil {
		return 0
	}
	return int(math.Ceil(time.Duration(*d).Seconds()))
}

// resources are deploy.resources (or cpus, mem_limit, mem_reservation):
// limits and reservations become limits and requests.
func resources(s types.ServiceConfig) *Resources {
	var lim, res types.Resource
	if s.Deploy != nil {
		if l := s.Deploy.Resources.Limits; l != nil {
			lim = *l
		}
		if r := s.Deploy.Resources.Reservations; r != nil {
			res = *r
		}
	}
	if lim.NanoCPUs == 0 {
		lim.NanoCPUs = types.NanoCPUs(s.CPUS)
	}
	if lim.MemoryBytes == 0 {
		lim.MemoryBytes = s.MemLimit
	}
	if res.MemoryBytes == 0 {
		res.MemoryBytes = s.MemReservation
	}
	r := &Resources{Limits: quantities(lim), Requests: quantities(res)}
	if r.Limits == nil && r.Requests == nil {
		return nil
	}
	return r
}

// quantities are a resource's cpu (millicores) and memory (bytes).
func quantities(r types.Resource) map[string]string {
	out := map[string]string{}
	if r.NanoCPUs > 0 {
		out["cpu"] = fmt.Sprintf("%dm", int64(math.Round(float64(r.NanoCPUs)*1000)))
	}
	if r.MemoryBytes > 0 {
		out["memory"] = strconv.FormatInt(int64(r.MemoryBytes), 10)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// securityContext is privileged, user, read_only, cap_add and cap_drop.
func (c *converter) securityContext(s types.ServiceConfig) *SecurityContext {
	sc := SecurityContext{}
	set := false
	if s.Privileged {
		sc.Privileged, set = ptr(true), true
	}
	if s.ReadOnly {
		sc.ReadOnlyRootFilesystem, set = ptr(true), true
	}
	if len(s.CapAdd) > 0 || len(s.CapDrop) > 0 {
		sc.Capabilities, set = &Capabilities{Add: s.CapAdd, Drop: s.CapDrop}, true
	}
	if s.User != "" {
		uid, gid, ok := numericUser(s.User)
		if !ok {
			c.note("service %s: user %q is left out; Kubernetes takes a numeric uid[:gid]", s.Name, s.User)
		} else {
			sc.RunAsUser, sc.RunAsGroup, set = uid, gid, true
		}
	}
	if !set {
		return nil
	}
	return &sc
}

// numericUser parses uid[:gid].
func numericUser(u string) (uid, gid *int64, ok bool) {
	us, gs, hasGroup := strings.Cut(u, ":")
	n, err := strconv.ParseInt(us, 10, 64)
	if err != nil {
		return nil, nil, false
	}
	uid = &n
	if hasGroup {
		g, err := strconv.ParseInt(gs, 10, 64)
		if err != nil {
			return nil, nil, false
		}
		gid = &g
	}
	return uid, gid, true
}

func ptr[T any](v T) *T { return &v }
