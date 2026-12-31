package cmm

import (
	"context"
	"fmt"
	"strings"

	"github.com/compose-spec/compose-go/v2/cli"
	"github.com/compose-spec/compose-go/v2/types"
)

// LoadOptions are compose's project flags: -f, -p, --profile,
// --env-file, --project-directory.
type LoadOptions struct {
	Files      []string
	Name       string
	Profiles   []string
	EnvFiles   []string
	WorkingDir string
	Services   []string // only these and their dependencies
	// Cluster loads for a sax k cluster (sax cmm --k): the engine's
	// limits do not apply, and the conversion checks its own.
	Cluster bool
}

// Load reads the compose files as docker compose does: compose.yaml (and
// overrides) when no file is given, .env, COMPOSE_* variables, profiles,
// extends and include.
func Load(ctx context.Context, o LoadOptions) (*types.Project, error) {
	opts := []cli.ProjectOptionsFn{
		cli.WithWorkingDirectory(o.WorkingDir),
		cli.WithOsEnv,
		cli.WithEnvFiles(o.EnvFiles...),
		cli.WithDotEnv,
		cli.WithConfigFileEnv,
		cli.WithDefaultConfigPath,
		cli.WithDefaultProfiles(o.Profiles...),
	}
	if o.Name != "" {
		opts = append(opts, cli.WithName(o.Name))
	}
	po, err := cli.NewProjectOptions(o.Files, opts...)
	if err != nil {
		return nil, fmt.Errorf("compose options: %w", err)
	}
	p, err := cli.ProjectFromOptions(ctx, po)
	if err != nil {
		return nil, err
	}
	if len(o.Services) > 0 {
		if p, err = p.WithSelectedServices(o.Services); err != nil {
			return nil, err
		}
	}
	if o.Cluster {
		return p, nil
	}
	if err := checkSupported(p); err != nil {
		return nil, err
	}
	return p, nil
}

// checkSupported refuses the keys sax cmm cannot honour yet, naming them,
// rather than running something different from what the file says.
func checkSupported(p *types.Project) error {
	var bad []string
	for _, s := range p.Services {
		if s.Deploy != nil && s.Deploy.Mode != "" && s.Deploy.Mode != "replicated" {
			bad = append(bad, fmt.Sprintf("services.%s.deploy.mode: %s (swarm)", s.Name, s.Deploy.Mode))
		}
		for _, l := range s.Links {
			if svc, alias, ok := strings.Cut(l, ":"); ok && alias != svc {
				bad = append(bad, fmt.Sprintf("services.%s.links: alias %q (use networks.<net>.aliases on %s)", s.Name, l, svc))
			}
		}
		if len(s.ExternalLinks) > 0 {
			bad = append(bad, fmt.Sprintf("services.%s.external_links", s.Name))
		}
		for key, n := range s.Networks {
			if n != nil && (n.Ipv6Address != "" || n.MacAddress != "") {
				bad = append(bad, fmt.Sprintf("services.%s.networks.%s: ipv6_address/mac_address", s.Name, key))
			}
		}
		if s.Provider != nil {
			bad = append(bad, fmt.Sprintf("services.%s.provider", s.Name))
		}
		if len(s.Models) > 0 {
			bad = append(bad, fmt.Sprintf("services.%s.models", s.Name))
		}
		if s.ContainerName != "" && replicas(s) > 1 {
			bad = append(bad, fmt.Sprintf("services.%s: container_name %q with %d replicas (names must be unique)", s.Name, s.ContainerName, replicas(s)))
		}
		if len(s.Gpus) > 0 {
			bad = append(bad, fmt.Sprintf("services.%s.gpus", s.Name))
		}
		for _, sec := range s.Secrets {
			if src, ok := p.Secrets[sec.Source]; ok && src.File == "" {
				bad = append(bad, fmt.Sprintf("secrets.%s: only file secrets are supported", sec.Source))
			}
		}
		for _, c := range s.Configs {
			if src, ok := p.Configs[c.Source]; ok && src.File == "" {
				bad = append(bad, fmt.Sprintf("configs.%s: only file configs are supported", c.Source))
			}
		}
	}
	for name, n := range p.Networks {
		if n.Driver != "" && n.Driver != "bridge" && !bool(n.External) {
			bad = append(bad, fmt.Sprintf("networks.%s.driver: %s (only bridge)", name, n.Driver))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("not supported by sax cmm yet:\n  %s", strings.Join(bad, "\n  "))
	}
	return nil
}
