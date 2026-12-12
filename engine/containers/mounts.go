package containers

import (
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"

	"github.com/asc/sax/engine/errs"
)

// Mount is one of a container's mounts, as resolved at create.
type Mount struct {
	Type        mount.Type `json:"type"`             // bind, volume or tmpfs
	Source      string     `json:"source,omitempty"` // bind: host path; volume: volume name
	Destination string     `json:"destination"`
	RW          bool       `json:"rw"`
	Mode        string     `json:"mode,omitempty"`        // -v's mode text, for inspect
	Propagation string     `json:"propagation,omitempty"` // binds
	NoCopy      bool       `json:"nocopy,omitempty"`      // volumes: no copy-up
	Tmpfs       []string   `json:"tmpfs,omitempty"`       // tmpfs mount options
	// the create made this volume: rm -v and --rm remove it
	Anonymous bool `json:"anonymous,omitempty"`
}

// mountRequest is everything a create asks to mount.
type mountRequest struct {
	explicit []Mount  // -v, --mount and --tmpfs: duplicates are an error
	from     []string // --volumes-from: "container[:ro|:rw]"
	volumes  []string // VOLUME of the config and the image: anonymous volumes
}

// parseMounts validates a create's mounts. It does not touch the host.
func parseMounts(cfg container.Config, hc container.HostConfig, imageVolumes map[string]struct{}) (mountRequest, error) {
	var req mountRequest
	for _, b := range hc.Binds {
		m, err := parseBind(b)
		if err != nil {
			return req, err
		}
		req.explicit = append(req.explicit, m)
	}
	for _, mt := range hc.Mounts {
		m, err := parseMount(mt)
		if err != nil {
			return req, err
		}
		req.explicit = append(req.explicit, m)
	}
	for dst, opts := range hc.Tmpfs {
		m, err := parseTmpfs(dst, opts)
		if err != nil {
			return req, err
		}
		req.explicit = append(req.explicit, m)
	}
	seen := map[string]bool{}
	for _, m := range req.explicit {
		if seen[m.Destination] {
			return req, errs.Invalid("Duplicate mount point: " + m.Destination)
		}
		seen[m.Destination] = true
	}
	req.from = hc.VolumesFrom
	for dst := range cfg.Volumes {
		req.volumes = append(req.volumes, dst)
	}
	for dst := range imageVolumes {
		req.volumes = append(req.volumes, dst)
	}
	clean := map[string]bool{}
	for _, dst := range req.volumes {
		if err := checkDestination(dst); err != nil {
			return req, errs.Invalid(fmt.Sprintf("invalid volume %s: %v", dst, err))
		}
		clean[path.Clean(dst)] = true
	}
	req.volumes = req.volumes[:0]
	for dst := range clean {
		req.volumes = append(req.volumes, dst)
	}
	sort.Strings(req.volumes)
	return req, nil
}

// parseBind parses a -v value: SRC:DST[:MODE], SRC a host path or a
// volume name.
func parseBind(spec string) (Mount, error) {
	parts := splitBind(spec)
	if len(parts) < 2 || len(parts) > 3 || parts[0] == "" {
		return Mount{}, errs.Invalid(fmt.Sprintf("invalid volume specification: '%s'", spec))
	}
	src, err := hostPath(parts[0])
	if err != nil {
		return Mount{}, errs.Invalid(fmt.Sprintf("invalid volume specification: '%s': %v", spec, err))
	}
	m := Mount{Type: mount.TypeVolume, Source: src, Destination: parts[1], RW: true}
	if path.IsAbs(m.Source) {
		m.Type, m.Source, m.Propagation = mount.TypeBind, path.Clean(m.Source), string(mount.PropagationRPrivate)
	}
	if err := checkDestination(m.Destination); err != nil {
		return Mount{}, errs.Invalid(fmt.Sprintf("invalid volume specification: '%s': %v", spec, err))
	}
	m.Destination = path.Clean(m.Destination)
	if m.Type == mount.TypeVolume {
		m.Mode = "z" // what Docker shows for -v NAME:DST
	}
	if len(parts) == 3 {
		m.Mode = parts[2]
		if err := applyMode(&m, parts[2]); err != nil {
			return Mount{}, errs.Invalid(fmt.Sprintf("invalid volume specification: '%s': %v", spec, err))
		}
	}
	return m, nil
}

// applyMode applies -v's comma-separated mode: ro, rw, nocopy, a
// propagation, and options sax ignores as Docker on Linux does (z, Z and
// the consistency hints of Docker Desktop).
func applyMode(m *Mount, mode string) error {
	rw := 0
	for _, o := range strings.Split(mode, ",") {
		switch o {
		case "ro":
			m.RW = false
			rw++
		case "rw":
			m.RW = true
			rw++
		case "z", "Z", "consistent", "cached", "delegated":
		case "nocopy":
			if m.Type != mount.TypeVolume {
				return fmt.Errorf("invalid mode: %s", mode)
			}
			m.NoCopy = true
		case "shared", "rshared", "slave", "rslave", "private", "rprivate":
			if m.Type != mount.TypeBind {
				return fmt.Errorf("invalid mode: %s", mode)
			}
			m.Propagation = o
		default:
			return fmt.Errorf("invalid mode: %s", mode)
		}
	}
	if rw > 1 {
		return fmt.Errorf("invalid mode: %s", mode)
	}
	return nil
}

// parseMount converts a --mount.
func parseMount(mt mount.Mount) (Mount, error) {
	bad := func(format string, a ...any) error {
		return errs.Invalid(fmt.Sprintf("invalid mount config for type %q: ", mt.Type) + fmt.Sprintf(format, a...))
	}
	if err := checkDestination(mt.Target); err != nil {
		return Mount{}, bad("%v", err)
	}
	m := Mount{Type: mt.Type, Source: mt.Source, Destination: path.Clean(mt.Target), RW: !mt.ReadOnly}
	switch mt.Type {
	case mount.TypeBind:
		src, err := hostPath(mt.Source)
		if err != nil {
			return Mount{}, bad("%v", err)
		}
		mt.Source = src
		if mt.VolumeOptions != nil || mt.TmpfsOptions != nil {
			return Mount{}, bad("only BindOptions apply to a bind mount")
		}
		if !path.IsAbs(mt.Source) {
			return Mount{}, bad("invalid mount path: '%s' mount path must be absolute", mt.Source)
		}
		m.Source, m.Propagation = path.Clean(mt.Source), string(mount.PropagationRPrivate)
		if o := mt.BindOptions; o != nil {
			if o.Propagation != "" {
				m.Propagation = string(o.Propagation)
			}
			if o.NonRecursive || o.ReadOnlyNonRecursive || o.ReadOnlyForceRecursive {
				return Mount{}, bad("non-recursive bind options are not supported by sax yet")
			}
		}
	case mount.TypeVolume:
		if mt.BindOptions != nil || mt.TmpfsOptions != nil {
			return Mount{}, bad("only VolumeOptions apply to a volume mount")
		}
		if o := mt.VolumeOptions; o != nil {
			if o.Subpath != "" {
				return Mount{}, bad("volume subpaths are not supported by sax yet")
			}
			if o.DriverConfig != nil && o.DriverConfig.Name != "" && o.DriverConfig.Name != "local" {
				return Mount{}, bad("volume driver %s is not supported", o.DriverConfig.Name)
			}
			m.NoCopy = o.NoCopy
		}
		m.Anonymous = mt.Source == ""
	case mount.TypeTmpfs:
		if mt.Source != "" {
			return Mount{}, bad("source must not be specified")
		}
		if mt.BindOptions != nil || mt.VolumeOptions != nil {
			return Mount{}, bad("only TmpfsOptions apply to a tmpfs mount")
		}
		var extra []string
		if o := mt.TmpfsOptions; o != nil {
			if o.SizeBytes < 0 {
				return Mount{}, bad("invalid tmpfs size %d", o.SizeBytes)
			}
			if o.SizeBytes > 0 {
				extra = append(extra, "size="+strconv.FormatInt(o.SizeBytes, 10))
			}
			if o.Mode != 0 {
				extra = append(extra, "mode="+strconv.FormatUint(uint64(o.Mode)&0o7777, 8)) // the CLI sends 1777 as plain bits
			}
		}
		m.Tmpfs = tmpfsOptions(extra, m.RW)
	default:
		return Mount{}, errs.Invalid(fmt.Sprintf("mount type %q is not supported by sax yet", mt.Type))
	}
	return m, nil
}

// parseTmpfs converts a --tmpfs DST[:OPTIONS].
func parseTmpfs(dst, opts string) (Mount, error) {
	if err := checkDestination(dst); err != nil {
		return Mount{}, errs.Invalid(fmt.Sprintf("invalid tmpfs mount %s: %v", dst, err))
	}
	m := Mount{Type: mount.TypeTmpfs, Destination: path.Clean(dst), RW: true}
	var extra []string
	if opts != "" {
		for _, o := range strings.Split(opts, ",") {
			switch {
			case o == "ro":
				m.RW = false
			case o == "rw":
			case o == "":
				return Mount{}, errs.Invalid(fmt.Sprintf("invalid tmpfs options for %s: %q", dst, opts))
			default:
				extra = append(extra, o)
			}
		}
	}
	m.Tmpfs = tmpfsOptions(extra, m.RW)
	return m, nil
}

// tmpfsOptions are Docker's defaults (noexec, nosuid, nodev) with the
// given options taking precedence.
func tmpfsOptions(extra []string, rw bool) []string {
	set := map[string]bool{}
	for _, o := range extra {
		set[strings.SplitN(o, "=", 2)[0]] = true
	}
	var out []string
	for _, d := range [][2]string{{"noexec", "exec"}, {"nosuid", "suid"}, {"nodev", "dev"}} {
		if !set[d[0]] && !set[d[1]] {
			out = append(out, d[0])
		}
	}
	out = append(out, extra...)
	if rw {
		return append(out, "rw")
	}
	return append(out, "ro")
}

func checkDestination(dst string) error {
	switch {
	case dst == "":
		return fmt.Errorf("field Target must not be empty")
	case !path.IsAbs(dst):
		return fmt.Errorf("invalid mount path: '%s' mount path must be absolute", dst)
	case path.Clean(dst) == "/":
		return fmt.Errorf("invalid specification: destination can't be '/'")
	}
	return nil
}

// mountPoints is inspect's and ps's Mounts.
func (m *Manager) mountPoints(r Record) []container.MountPoint {
	out := make([]container.MountPoint, 0, len(r.Mounts))
	for _, mt := range r.Mounts {
		p := container.MountPoint{Type: mt.Type, Destination: mt.Destination, RW: mt.RW, Mode: mt.Mode}
		switch mt.Type {
		case mount.TypeBind:
			p.Source, p.Propagation = mt.Source, mount.Propagation(mt.Propagation)
		case mount.TypeVolume:
			p.Name, p.Source, p.Driver = mt.Source, m.vols.Path(mt.Source), "local"
		}
		out = append(out, p)
	}
	return out
}

// mountSpecs is r's mounts for the runtime, parents before children.
func (m *Manager) mountSpecs(r Record) []MountSpec {
	out := make([]MountSpec, 0, len(r.Mounts))
	for _, mt := range r.Mounts {
		access := "ro"
		if mt.RW {
			access = "rw"
		}
		switch mt.Type {
		case mount.TypeBind:
			out = append(out, MountSpec{Type: "bind", Source: mt.Source, Destination: mt.Destination,
				Options: []string{"rbind", mt.Propagation, access}})
		case mount.TypeVolume:
			out = append(out, MountSpec{Type: "bind", Source: m.vols.Path(mt.Source), Destination: mt.Destination,
				Options: []string{"rbind", "rprivate", access}, CopyUp: !mt.NoCopy})
		case mount.TypeTmpfs:
			out = append(out, MountSpec{Type: "tmpfs", Source: "tmpfs", Destination: mt.Destination, Options: mt.Tmpfs})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return depth(out[i].Destination) < depth(out[j].Destination) })
	return out
}

func depth(p string) int { return strings.Count(path.Clean(p), "/") }
