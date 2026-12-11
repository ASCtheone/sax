package cmm

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
)

// networking is the network mode and endpoints of s: host, none,
// container:<id> and service:<name> modes, else its project networks in
// priority order, the first giving the mode, each with the service name
// as an alias (all are sent at create, as compose does for API >= 1.44).
func networking(p *types.Project, s types.ServiceConfig, serviceContainer func(string) (string, error)) (container.NetworkMode, *network.NetworkingConfig, error) {
	switch {
	case s.NetworkMode == "host" || s.NetworkMode == "none":
		return container.NetworkMode(s.NetworkMode), nil, nil
	case strings.HasPrefix(s.NetworkMode, "container:"):
		return container.NetworkMode(s.NetworkMode), nil, nil
	case strings.HasPrefix(s.NetworkMode, "service:"):
		id, err := serviceContainer(strings.TrimPrefix(s.NetworkMode, "service:"))
		if err != nil {
			return "", nil, fmt.Errorf("services.%s.network_mode: %w", s.Name, err)
		}
		return container.NetworkMode("container:" + id), nil, nil
	case s.NetworkMode != "":
		return "", nil, fmt.Errorf("services.%s.network_mode: %q not supported", s.Name, s.NetworkMode)
	}
	names := sortedNetworks(s)
	if len(names) == 0 {
		return container.NetworkMode("none"), nil, nil
	}
	nc := &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{}}
	for _, key := range names {
		n, ok := p.Networks[key]
		if !ok {
			return "", nil, fmt.Errorf("services.%s.networks: undefined network %q", s.Name, key)
		}
		ep := &network.EndpointSettings{Aliases: []string{s.Name}}
		if c := s.Networks[key]; c != nil {
			ep.Aliases = append(ep.Aliases, c.Aliases...)
			if c.Ipv4Address != "" {
				ip, err := netip.ParseAddr(c.Ipv4Address)
				if err != nil {
					return "", nil, fmt.Errorf("services.%s.networks.%s.ipv4_address: %w", s.Name, key, err)
				}
				ep.IPAMConfig = &network.EndpointIPAMConfig{IPv4Address: ip}
			}
		}
		nc.EndpointsConfig[n.Name] = ep
	}
	return container.NetworkMode(p.Networks[names[0]].Name), nc, nil
}

// sortedNetworks: highest priority first, then by name, as compose.
func sortedNetworks(s types.ServiceConfig) []string {
	names := make([]string, 0, len(s.Networks))
	for k := range s.Networks {
		names = append(names, k)
	}
	prio := func(k string) int {
		if c := s.Networks[k]; c != nil {
			return c.Priority
		}
		return 0
	}
	sort.Slice(names, func(i, j int) bool {
		if prio(names[i]) != prio(names[j]) {
			return prio(names[i]) > prio(names[j])
		}
		return names[i] < names[j]
	})
	return names
}
