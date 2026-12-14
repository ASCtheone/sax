package mcp

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/moby/moby/client"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// parsePlatform reads os/arch[/variant].
func parsePlatform(s string) (ocispec.Platform, error) {
	parts := strings.Split(s, "/")
	if len(parts) < 2 || len(parts) > 3 || parts[0] == "" || parts[1] == "" {
		return ocispec.Platform{}, fmt.Errorf("want os/arch[/variant]")
	}
	p := ocispec.Platform{OS: parts[0], Architecture: parts[1]}
	if len(parts) == 3 {
		p.Variant = parts[2]
	}
	return p, nil
}

// imageInfo is an image as sax_cm_image_list reports it.
type imageInfo struct {
	ID      string   `json:"id"`
	Tags    []string `json:"tags,omitempty"`
	Digests []string `json:"digests,omitempty"`
	Size    int64    `json:"size"`
	Created int64    `json:"created"`
}

func cmImageList(ctx context.Context, a toolArgs) (any, error) {
	return withEngine(a, func(e cmEngine) (any, error) {
		res, err := e.ImageList(ctx, client.ImageListOptions{All: a.boolean("all")})
		if err != nil {
			return nil, fmt.Errorf("list images: %w", err)
		}
		out := make([]imageInfo, 0, len(res.Items))
		for _, i := range res.Items {
			out = append(out, imageInfo{ID: i.ID, Tags: i.RepoTags, Digests: i.RepoDigests, Size: i.Size, Created: i.Created})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Created > out[j].Created })
		return out, nil
	})
}

// pulled is sax_cm_image_pull's answer.
type pulled struct {
	Image string `json:"image"`
	ID    string `json:"id"`
}

func cmImagePull(ctx context.Context, a toolArgs) (any, error) {
	return withEngine(a, func(e cmEngine) (any, error) {
		ref := a.str("image")
		var o client.ImagePullOptions
		if p := a.str("platform"); p != "" {
			plat, err := parsePlatform(p)
			if err != nil {
				return nil, fmt.Errorf("platform %q: %w", p, err)
			}
			o.Platforms = []ocispec.Platform{plat}
		}
		if err := pullImage(ctx, e, ref, o); err != nil {
			return nil, err
		}
		insp, err := e.ImageInspect(ctx, ref)
		if err != nil {
			return nil, fmt.Errorf("inspect image %s: %w", ref, err)
		}
		return pulled{Image: ref, ID: insp.ID}, nil
	})
}

// imageRemoved is sax_cm_image_rm's answer.
type imageRemoved struct {
	Untagged []string `json:"untagged"`
	Deleted  []string `json:"deleted"`
}

func cmImageRm(ctx context.Context, a toolArgs) (any, error) {
	return withEngine(a, func(e cmEngine) (any, error) {
		ref := a.str("image")
		res, err := e.ImageRemove(ctx, ref, client.ImageRemoveOptions{Force: a.boolean("force")})
		if err != nil {
			return nil, fmt.Errorf("remove image %s: %w", ref, err)
		}
		out := imageRemoved{Untagged: []string{}, Deleted: []string{}}
		for _, d := range res.Items {
			if d.Untagged != "" {
				out.Untagged = append(out.Untagged, d.Untagged)
			}
			if d.Deleted != "" {
				out.Deleted = append(out.Deleted, d.Deleted)
			}
		}
		return out, nil
	})
}

// networkInfo is a network as sax_cm_network_list reports it.
type networkInfo struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	Driver   string            `json:"driver"`
	Scope    string            `json:"scope,omitempty"`
	Internal bool              `json:"internal"`
	Subnets  []string          `json:"subnets,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
}

func cmNetworkList(ctx context.Context, a toolArgs) (any, error) {
	return withEngine(a, func(e cmEngine) (any, error) {
		res, err := e.NetworkList(ctx, client.NetworkListOptions{})
		if err != nil {
			return nil, fmt.Errorf("list networks: %w", err)
		}
		out := make([]networkInfo, 0, len(res.Items))
		for _, n := range res.Items {
			ni := networkInfo{ID: n.ID, Name: n.Name, Driver: n.Driver, Scope: n.Scope, Internal: n.Internal, Labels: n.Labels}
			for _, c := range n.IPAM.Config {
				if c.Subnet.IsValid() {
					ni.Subnets = append(ni.Subnets, c.Subnet.String())
				}
			}
			out = append(out, ni)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
		return out, nil
	})
}

// createdObject is the create tools' answer.
type createdObject struct {
	ID       string   `json:"id,omitempty"`
	Name     string   `json:"name"`
	Warnings []string `json:"warnings,omitempty"`
}

func cmNetworkCreate(ctx context.Context, a toolArgs) (any, error) {
	return withEngine(a, func(e cmEngine) (any, error) {
		name := a.str("name")
		o := client.NetworkCreateOptions{Driver: a.str("driver"), Internal: a.boolean("internal"),
			Labels: labelMap(a.strs("label")), Options: labelMap(a.strs("opt"))}
		res, err := e.NetworkCreate(ctx, name, o)
		if err != nil {
			return nil, fmt.Errorf("create network %s: %w", name, err)
		}
		return createdObject{ID: res.ID, Name: name, Warnings: res.Warning}, nil
	})
}

func cmNetworkRm(ctx context.Context, a toolArgs) (any, error) {
	return withEngine(a, func(e cmEngine) (any, error) {
		name := a.str("network")
		if _, err := e.NetworkRemove(ctx, name, client.NetworkRemoveOptions{}); err != nil {
			return nil, fmt.Errorf("remove network %s: %w", name, err)
		}
		return removed{Removed: []string{name}}, nil
	})
}

// volumeInfo is a volume as sax_cm_volume_list reports it.
type volumeInfo struct {
	Name       string            `json:"name"`
	Driver     string            `json:"driver"`
	Mountpoint string            `json:"mountpoint,omitempty"`
	CreatedAt  string            `json:"created_at,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
}

func cmVolumeList(ctx context.Context, a toolArgs) (any, error) {
	return withEngine(a, func(e cmEngine) (any, error) {
		res, err := e.VolumeList(ctx, client.VolumeListOptions{})
		if err != nil {
			return nil, fmt.Errorf("list volumes: %w", err)
		}
		out := make([]volumeInfo, 0, len(res.Items))
		for _, v := range res.Items {
			out = append(out, volumeInfo{Name: v.Name, Driver: v.Driver, Mountpoint: v.Mountpoint, CreatedAt: v.CreatedAt, Labels: v.Labels})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
		return out, nil
	})
}

func cmVolumeCreate(ctx context.Context, a toolArgs) (any, error) {
	return withEngine(a, func(e cmEngine) (any, error) {
		res, err := e.VolumeCreate(ctx, client.VolumeCreateOptions{Name: a.str("name"), Driver: a.str("driver"),
			Labels: labelMap(a.strs("label"))})
		if err != nil {
			return nil, fmt.Errorf("create volume: %w", err)
		}
		return createdObject{Name: res.Volume.Name}, nil
	})
}

func cmVolumeRm(ctx context.Context, a toolArgs) (any, error) {
	return withEngine(a, func(e cmEngine) (any, error) {
		name := a.str("volume")
		if _, err := e.VolumeRemove(ctx, name, client.VolumeRemoveOptions{Force: a.boolean("force")}); err != nil {
			return nil, fmt.Errorf("remove volume %s: %w", name, err)
		}
		return removed{Removed: []string{name}}, nil
	})
}

var resourceTools = []cmTool{
	{name: "sax_cm_image_list", desc: "List images on a sax machine as JSON: id, tags, digests, size, created.",
		props: props("all", boolProp("Include intermediate images")), run: cmImageList},
	{name: "sax_cm_image_pull", desc: "Pull an image (waits for the pull to finish); returns its id.",
		props:    props("image", stringProp("Image reference, e.g. alpine:3.20"), "platform", stringProp("os/arch[/variant], e.g. linux/amd64")),
		required: []string{"image"}, timeout: longCMTimeout, run: cmImagePull},
	{name: "sax_cm_image_rm", desc: "Remove (delete) an image by reference or id. An image a container uses needs force.",
		props:    props("image", stringProp("Image reference or id"), "force", boolProp("Remove even if in use")),
		required: []string{"image"}, run: cmImageRm},
	{name: "sax_cm_network_list", desc: "List networks as JSON: id, name, driver, internal, subnets, labels.",
		props: props(), run: cmNetworkList},
	{name: "sax_cm_network_create", desc: "Create a network (default driver bridge).",
		props: props("name", stringProp("Network name"), "driver", stringProp("Driver (default bridge)"),
			"internal", boolProp("No outside access"), "label", arrayProp("key=value labels"), "opt", arrayProp("Driver options key=value")),
		required: []string{"name"}, run: cmNetworkCreate},
	{name: "sax_cm_network_rm", desc: "Remove (delete) a network by name or id.",
		props: props("network", stringProp("Network name or id")), required: []string{"network"}, run: cmNetworkRm},
	{name: "sax_cm_volume_list", desc: "List volumes as JSON: name, driver, mountpoint, labels.",
		props: props(), run: cmVolumeList},
	{name: "sax_cm_volume_create", desc: "Create a named volume (no name: the engine picks one).",
		props: props("name", stringProp("Volume name"), "driver", stringProp("Driver (default local)"), "label", arrayProp("key=value labels")),
		run:   cmVolumeCreate},
	{name: "sax_cm_volume_rm", desc: "Remove (delete) a volume and its data. A volume in use is refused unless force.",
		props:    props("volume", stringProp("Volume name"), "force", boolProp("Force the removal")),
		required: []string{"volume"}, run: cmVolumeRm},
}
