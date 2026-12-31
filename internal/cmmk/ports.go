package cmmk

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
)

// The node port range of a sax k cluster, as Kubernetes'.
const (
	nodePortMin = 30000
	nodePortMax = 32767
)

// port is a container port and, if published, the host port asked for.
type port struct {
	target    int
	protocol  string // TCP or UDP
	published int
}

// ports are the service's ports and expose entries, once each.
func (c *converter) ports(s types.ServiceConfig) []port {
	seen := map[string]int{}
	var out []port
	add := func(p port) {
		key := fmt.Sprintf("%d/%s", p.target, p.protocol)
		if i, ok := seen[key]; ok {
			if out[i].published == 0 {
				out[i].published = p.published
			}
			return
		}
		seen[key] = len(out)
		out = append(out, p)
	}
	for _, sp := range s.Ports {
		add(port{target: int(sp.Target), protocol: protocol(sp.Protocol), published: c.published(s.Name, sp)})
	}
	for _, e := range s.Expose {
		num, proto, _ := strings.Cut(e, "/")
		n, err := strconv.Atoi(num)
		if err != nil || n <= 0 {
			c.note("service %s: expose %q is left out (port ranges are not supported)", s.Name, e)
			continue
		}
		add(port{target: n, protocol: protocol(proto)})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].target < out[j].target })
	return out
}

func protocol(p string) string {
	if strings.EqualFold(p, "udp") {
		return "UDP"
	}
	return "TCP"
}

// published is the host port asked for, 0 for none or a range.
func (c *converter) published(service string, sp types.ServicePortConfig) int {
	if sp.Published == "" {
		return 0
	}
	n, err := strconv.Atoi(sp.Published)
	if err != nil || n <= 0 {
		c.note("service %s: published ports %s are not published (ranges are not supported)", service, sp.Published)
		return 0
	}
	return n
}

func containerPorts(ps []port) []ContainerPort {
	var out []ContainerPort
	for _, p := range ps {
		out = append(out, ContainerPort{ContainerPort: p.target, Protocol: p.protocol})
	}
	return out
}

// serviceObject is the Service in front of the service's pods, under the
// service's name so the others reach it as in compose. It is a NodePort
// Service when a port is published: a published port in the node port
// range is kept, any other is picked by the cluster.
func (c *converter) serviceObject(s types.ServiceConfig, name string, ps []port) (Object, bool) {
	if len(ps) == 0 {
		return Object{}, false
	}
	spec := ServiceSpec{Type: "ClusterIP", Selector: map[string]string{LabelProject: c.p.Name, LabelService: name}}
	for _, p := range ps {
		sp := ServicePort{Name: fmt.Sprintf("%s-%d", strings.ToLower(p.protocol), p.target), Protocol: p.protocol, Port: p.target, TargetPort: p.target}
		if p.published > 0 {
			spec.Type = "NodePort"
			if p.published >= nodePortMin && p.published <= nodePortMax {
				sp.NodePort = p.published
			} else {
				c.note("service %s: port %d is published on a node port the cluster picks (%d is outside %d-%d); see sax k get svc %s",
					s.Name, p.target, p.published, nodePortMin, nodePortMax, name)
			}
		}
		spec.Ports = append(spec.Ports, sp)
	}
	return Object{APIVersion: "v1", Kind: "Service", Metadata: c.meta(name, name), Spec: spec}, true
}
