package cmmk

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
)

// The labels on every object, so down and ps find exactly the project's.
const (
	LabelManagedBy = "app.kubernetes.io/managed-by"
	ManagedBy      = "sax-cmm"
	LabelProject   = "sax-cmm/project"
	LabelService   = "sax-cmm/service"
	labelName      = "app.kubernetes.io/name"
)

// extension is the compose extension with sax k settings:
// x-sax-k.runtime on a service, x-sax-k.size on a volume.
const extension = "x-sax-k"

// RuntimeVM is the RuntimeClass of micro-VM pods.
const RuntimeVM = "saxvm"

// Options are the conversion's inputs besides the project.
type Options struct {
	// ReadFile reads the files configs and secrets come from; nil refuses
	// them, so Convert touches nothing outside its arguments.
	ReadFile func(path string) ([]byte, error)
}

// Result is the objects for a project, ConfigMaps and Secrets first, and
// notes on what did not carry over.
type Result struct {
	Objects []Object
	Notes   []string
}

// Selector is the label selector of a project's objects.
func Selector(project string) string {
	return LabelManagedBy + "=" + ManagedBy + "," + LabelProject + "=" + project
}

// converter collects a conversion's objects, notes and errors.
type converter struct {
	p       *types.Project
	o       Options
	notes   []string
	errs    []error
	names   map[string]string // Kubernetes name of a service, by compose name
	volumes map[string]bool   // compose volumes the services mount
	configs map[string]bool
	secrets map[string]bool
}

// Convert turns project p into Kubernetes objects, in the spirit of
// kompose: a Deployment per service, a Service for its ports, claims for
// named volumes, ConfigMaps and Secrets for configs and secrets. What
// cannot work on a cluster (bind mounts, services without an image) is
// an error naming every case; what is dropped is a note.
func Convert(p *types.Project, o Options) (Result, error) {
	c := &converter{p: p, o: o, names: map[string]string{}, volumes: map[string]bool{}, configs: map[string]bool{}, secrets: map[string]bool{}}
	if !validLabel(p.Name) {
		return Result{}, fmt.Errorf("project name %q is not a valid Kubernetes label value", p.Name)
	}
	services := p.ServiceNames()
	sort.Strings(services)
	c.nameServices(services)
	var workloads []Object
	for _, name := range services {
		workloads = append(workloads, c.service(p.Services[name])...)
	}
	objs := append(c.configMaps(), c.secretObjects()...)
	objs = append(objs, c.claims()...)
	objs = append(objs, workloads...)
	if err := errors.Join(c.errs...); err != nil {
		return Result{}, err
	}
	return Result{Objects: objs, Notes: c.notes}, nil
}

func (c *converter) note(format string, args ...any) {
	c.notes = append(c.notes, fmt.Sprintf(format, args...))
}

func (c *converter) fail(format string, args ...any) {
	c.errs = append(c.errs, fmt.Errorf(format, args...))
}

// nameServices gives each service its Kubernetes name, which is also its
// DNS name in the cluster, so services reach each other as in compose.
func (c *converter) nameServices(services []string) {
	taken := map[string]string{}
	for _, s := range services {
		n := dnsName(s)
		if other, dup := taken[n]; dup {
			c.fail("services %s and %s both become %q in Kubernetes", other, s, n)
			continue
		}
		taken[n] = s
		c.names[s] = n
		if n != s {
			c.note("service %s is named %s in the cluster (Kubernetes names are lowercase letters, digits and '-')", s, n)
		}
	}
}

// labels are the project's labels, with the service's when given.
func (c *converter) labels(service string) map[string]string {
	l := map[string]string{LabelManagedBy: ManagedBy, LabelProject: c.p.Name}
	if service != "" {
		l[LabelService] = service
		l[labelName] = service
	}
	return l
}

// meta is an object's metadata: its name and the project's labels.
func (c *converter) meta(name, service string) Meta {
	return Meta{Name: name, Labels: c.labels(service)}
}

// service is a compose service's Deployment, and its Service when it has
// ports.
func (c *converter) service(s types.ServiceConfig) []Object {
	name := c.names[s.Name]
	if name == "" {
		return nil
	}
	c.unsupported(s)
	if s.Image == "" {
		c.fail("service %s has no image: a cluster cannot use a local build; build and push it, then set image", s.Name)
		return nil
	}
	if s.Build != nil {
		c.note("service %s: the cluster pulls %s; push it after building (sax cmm build)", s.Name, s.Image)
	}
	if len(s.DependsOn) > 0 {
		c.note("service %s: depends_on is ignored; pods start together and must retry until what they need is up", s.Name)
	}
	ports := c.ports(s)
	objs := []Object{c.deployment(s, name, ports)}
	if svc, ok := c.serviceObject(s, name, ports); ok {
		objs = append(objs, svc)
	} else {
		c.note("service %s has no ports or expose: no Service, so the others cannot reach it by name", s.Name)
	}
	return objs
}

// unsupported notes compose keys the cluster has no use for.
func (c *converter) unsupported(s types.ServiceConfig) {
	if s.NetworkMode != "" && s.NetworkMode != "bridge" && s.NetworkMode != "default" {
		c.note("service %s: network_mode %s is ignored; each pod has its own network", s.Name, s.NetworkMode)
	}
	if s.Deploy != nil && s.Deploy.Mode != "" && s.Deploy.Mode != "replicated" {
		c.fail("service %s: deploy.mode %s is not supported; a Deployment is replicated", s.Name, s.Deploy.Mode)
	}
	if len(s.VolumesFrom) > 0 {
		c.fail("service %s: volumes_from has no Kubernetes equivalent; mount the named volumes instead", s.Name)
	}
	if len(s.Devices) > 0 || len(s.Gpus) > 0 {
		c.note("service %s: devices and gpus are ignored", s.Name)
	}
	if restartNever(s) {
		c.note("service %s: restart %q becomes Always; a Deployment's pods always restart", s.Name, restartOf(s))
	}
}

// restartOf is the service's restart policy as written.
func restartOf(s types.ServiceConfig) string {
	if s.Deploy != nil && s.Deploy.RestartPolicy != nil && s.Deploy.RestartPolicy.Condition != "" {
		return s.Deploy.RestartPolicy.Condition
	}
	return s.Restart
}

func restartNever(s types.ServiceConfig) bool {
	r := restartOf(s)
	return r == "no" || r == "none" || strings.HasPrefix(r, "on-failure")
}

// runtimeClass reads x-sax-k.runtime: vm (a micro-VM) or container.
func (c *converter) runtimeClass(s types.ServiceConfig) string {
	ext, _ := s.Extensions[extension].(map[string]any)
	switch rt, _ := ext["runtime"].(string); rt {
	case "", "container":
		return ""
	case "vm", RuntimeVM:
		return RuntimeVM
	default:
		c.fail("service %s: %s.runtime %q: want vm or container", s.Name, extension, rt)
		return ""
	}
}

var invalidName = regexp.MustCompile(`[^a-z0-9-]+`)

// dnsName is s as a DNS label: lowercase letters, digits and '-', at most
// 63 characters.
func dnsName(s string) string {
	n := strings.Trim(invalidName.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(n) > 63 {
		n = strings.TrimRight(n[:63], "-")
	}
	if n == "" {
		return "x"
	}
	return n
}

var labelValue = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]{0,61}[A-Za-z0-9])?$`)

func validLabel(s string) bool { return labelValue.MatchString(s) }
