package cmm

import (
	"context"
	"fmt"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// pullPolicies are the --pull values sax cmm takes; refresh, daily and
// weekly pull every time (sax keeps no pull dates yet).
var pullPolicies = map[string]bool{"": true, types.PullPolicyAlways: true, types.PullPolicyMissing: true,
	types.PullPolicyIfNotPresent: true, types.PullPolicyNever: true, types.PullPolicyBuild: true,
	types.PullPolicyRefresh: true, "daily": true, "weekly": true}

// ValidPull reports whether p is a pull policy sax cmm understands.
func ValidPull(p string) bool { return pullPolicies[p] }

// ensureImage pulls the service's image per pull_policy (or the --pull
// flag) and returns its ID; a service with build: and no image yet needs
// sax cmm build.
func (r *Runner) ensureImage(ctx context.Context, s types.ServiceConfig, flag string) (string, error) {
	ref := imageName(r.Project, s)
	policy := s.PullPolicy
	if flag != "" {
		policy = flag
	}
	id, present, err := r.imageID(ctx, ref)
	if err != nil {
		return "", err
	}
	switch policy {
	case types.PullPolicyNever:
		if !present {
			return "", fmt.Errorf("image %s not found and pull_policy is never", ref)
		}
		return id, nil
	case types.PullPolicyAlways, types.PullPolicyRefresh, "daily", "weekly":
		if s.Build != nil && s.Image == "" {
			break
		}
		return r.pullID(ctx, s, ref)
	}
	if present {
		return id, nil
	}
	if s.Build != nil {
		return "", fmt.Errorf("service %q needs its image built: sax cmm build %s (or up without --no-build)", s.Name, s.Name)
	}
	return r.pullID(ctx, s, ref)
}

func (r *Runner) imageID(ctx context.Context, ref string) (string, bool, error) {
	res, err := r.Engine.ImageInspect(ctx, ref)
	if cerrdefs.IsNotFound(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("inspect image %s: %w", ref, err)
	}
	return res.ID, true, nil
}

func (r *Runner) pullID(ctx context.Context, s types.ServiceConfig, ref string) (string, error) {
	if err := r.pull(ctx, s, ref); err != nil {
		return "", err
	}
	id, _, err := r.imageID(ctx, ref)
	return id, err
}

// pull pulls ref for s's platform; errors the registry reports inside the
// progress stream (no matching manifest...) fail the pull.
func (r *Runner) pull(ctx context.Context, s types.ServiceConfig, ref string) error {
	o := client.ImagePullOptions{}
	if s.Platform != "" {
		p, err := parsePlatform(s.Platform)
		if err != nil {
			return fmt.Errorf("services.%s.platform: %w", s.Name, err)
		}
		o.Platforms = []ocispec.Platform{p}
	}
	o.RegistryAuth = r.registryAuth(ref)
	resp, err := r.Engine.ImagePull(ctx, ref, o)
	if err != nil {
		return fmt.Errorf("pull %s: %w", ref, err)
	}
	defer resp.Close()
	for jm, err := range resp.JSONMessages(ctx) {
		if err != nil {
			return fmt.Errorf("pull %s: %w", ref, err)
		}
		if jm.Error != nil {
			return fmt.Errorf("pull %s: %s", ref, jm.Error.Message)
		}
	}
	r.say("Image", ref, "Pulled")
	return nil
}

// registryAuth is the saved login for ref's registry; one that cannot be
// read is reported and the pull goes on anonymously, as public images
// need none.
func (r *Runner) registryAuth(ref string) string {
	if r.Auth == nil {
		return ""
	}
	a, err := r.Auth(ref)
	if err != nil {
		r.say("Image", ref, "registry login unreadable, pulling anonymously: "+err.Error())
		return ""
	}
	return a
}

// parsePlatform reads os/arch[/variant].
func parsePlatform(s string) (ocispec.Platform, error) {
	parts := strings.Split(s, "/")
	if len(parts) < 2 || len(parts) > 3 || parts[0] == "" || parts[1] == "" {
		return ocispec.Platform{}, fmt.Errorf("invalid platform %q: want os/arch[/variant]", s)
	}
	p := ocispec.Platform{OS: parts[0], Architecture: parts[1]}
	if len(parts) == 3 {
		p.Variant = parts[2]
	}
	return p, nil
}
