package cmm

import (
	"context"
	"fmt"
	"io"
	"net/netip"
	"sort"

	"github.com/compose-spec/compose-go/v2/types"
	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

// Runner runs compose operations for one project against an engine,
// reporting progress to Out.
type Runner struct {
	Engine  Engine
	Project *types.Project
	Out     io.Writer
	Builder Builder   // builds images for build: services; nil, none can be built
	Ports   PortMover // sax's port takeover, for up --rollout; nil, none
	// Auth is the X-Registry-Auth value for pulling ref ("": anonymous);
	// nil pulls anonymously.
	Auth func(ref string) (string, error)
}

func (r *Runner) say(kind, name, what string) {
	sayMu.Lock()
	defer sayMu.Unlock()
	fmt.Fprintf(r.Out, " ✔ %-9s %-30s %s\n", kind, name, what)
}

// ensureNetworks creates the project's networks; external ones must exist.
func (r *Runner) ensureNetworks(ctx context.Context) error {
	for _, key := range sortedKeys(r.Project.Networks) {
		n := r.Project.Networks[key]
		found, err := r.Engine.NetworkList(ctx, client.NetworkListOptions{Filters: client.Filters{}.Add("name", n.Name)})
		if err != nil {
			return fmt.Errorf("list networks: %w", err)
		}
		if hasNetwork(found.Items, n.Name) {
			continue
		}
		if n.External {
			return fmt.Errorf("network %s declared as external, but could not be found", n.Name)
		}
		o, err := networkOptions(r.Project.Name, key, n)
		if err != nil {
			return err
		}
		if _, err := r.Engine.NetworkCreate(ctx, n.Name, o); err != nil {
			return fmt.Errorf("create network %s: %w", n.Name, err)
		}
		r.say("Network", n.Name, "Created")
	}
	return nil
}

func hasNetwork(items []network.Summary, name string) bool {
	for _, n := range items {
		if n.Name == name { // the name filter matches substrings
			return true
		}
	}
	return false
}

func networkOptions(project, key string, n types.NetworkConfig) (client.NetworkCreateOptions, error) {
	labels := map[string]string{labelProject: project, labelNetwork: key, labelVersion: composeVersion}
	for k, v := range n.Labels {
		labels[k] = v
	}
	o := client.NetworkCreateOptions{Driver: n.Driver, Options: n.DriverOpts, Internal: n.Internal,
		Attachable: n.Attachable, Labels: labels, EnableIPv4: n.EnableIPv4, EnableIPv6: n.EnableIPv6}
	if len(n.Ipam.Config) > 0 || n.Ipam.Driver != "" {
		ipam := &network.IPAM{Driver: n.Ipam.Driver, Options: n.Ipam.Options}
		for _, pool := range n.Ipam.Config {
			c, err := ipamConfig(pool)
			if err != nil {
				return o, fmt.Errorf("networks.%s.ipam: %w", key, err)
			}
			ipam.Config = append(ipam.Config, c)
		}
		o.IPAM = ipam
	}
	return o, nil
}

// ensureVolumes creates the project's named volumes; external ones must exist.
func (r *Runner) ensureVolumes(ctx context.Context) error {
	for _, key := range sortedKeys(r.Project.Volumes) {
		v := r.Project.Volumes[key]
		_, err := r.Engine.VolumeInspect(ctx, v.Name, client.VolumeInspectOptions{})
		if err == nil {
			continue
		}
		if !cerrdefs.IsNotFound(err) {
			return fmt.Errorf("inspect volume %s: %w", v.Name, err)
		}
		if v.External {
			return fmt.Errorf("external volume %q not found", v.Name)
		}
		labels := map[string]string{labelProject: r.Project.Name, labelVolume: key, labelVersion: composeVersion}
		for k, val := range v.Labels {
			labels[k] = val
		}
		if _, err := r.Engine.VolumeCreate(ctx, client.VolumeCreateOptions{Name: v.Name, Driver: v.Driver, DriverOpts: v.DriverOpts, Labels: labels}); err != nil {
			return fmt.Errorf("create volume %s: %w", v.Name, err)
		}
		r.say("Volume", v.Name, "Created")
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func ipamConfig(pool *types.IPAMPool) (network.IPAMConfig, error) {
	var c network.IPAMConfig
	var err error
	if pool.Subnet != "" {
		if c.Subnet, err = netip.ParsePrefix(pool.Subnet); err != nil {
			return c, err
		}
	}
	if pool.IPRange != "" {
		if c.IPRange, err = netip.ParsePrefix(pool.IPRange); err != nil {
			return c, err
		}
	}
	if pool.Gateway != "" {
		if c.Gateway, err = netip.ParseAddr(pool.Gateway); err != nil {
			return c, err
		}
	}
	for name, a := range pool.AuxiliaryAddresses {
		ip, err := netip.ParseAddr(a)
		if err != nil {
			return c, err
		}
		if c.AuxAddress == nil {
			c.AuxAddress = map[string]netip.Addr{}
		}
		c.AuxAddress[name] = ip
	}
	return c, nil
}
