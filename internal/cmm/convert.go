package cmm

import (
	"fmt"
	"net/netip"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/docker/go-units"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

// createOptions is the create request for replica n of s, as docker
// compose builds it. netIDs resolves service:<name> network modes to a
// container of that service.
func createOptions(p *types.Project, s types.ServiceConfig, n int, hash, imageID string, serviceContainer func(string) (string, error)) (client.ContainerCreateOptions, error) {
	cfg, err := containerConfig(p, s, n, hash, imageID)
	if err != nil {
		return client.ContainerCreateOptions{}, err
	}
	hc, err := hostConfig(p, s, serviceContainer)
	if err != nil {
		return client.ContainerCreateOptions{}, err
	}
	mode, nc, err := networking(p, s, serviceContainer)
	if err != nil {
		return client.ContainerCreateOptions{}, err
	}
	hc.NetworkMode = mode
	o := client.ContainerCreateOptions{Name: containerName(p.Name, s, n), Config: cfg, HostConfig: hc, NetworkingConfig: nc}
	if s.Platform != "" {
		pl, err := parsePlatform(s.Platform)
		if err != nil {
			return client.ContainerCreateOptions{}, fmt.Errorf("services.%s.platform: %w", s.Name, err)
		}
		o.Platform = &pl
	}
	return o, nil
}

// imageName is the service's image, or compose's <project>-<service> for
// a build without one.
func imageName(p *types.Project, s types.ServiceConfig) string {
	if s.Image != "" {
		return s.Image
	}
	return p.Name + "-" + s.Name
}

func containerConfig(p *types.Project, s types.ServiceConfig, n int, hash, imageID string) (*container.Config, error) {
	labels := map[string]string{
		labelProject: p.Name, labelService: s.Name, labelNumber: strconv.Itoa(n), labelOneoff: "False",
		labelConfigHash: hash, labelWorkingDir: p.WorkingDir, labelConfigFiles: strings.Join(p.ComposeFiles, ","),
		labelDependsOn: dependsOnLabel(s), labelImage: imageID, labelVersion: composeVersion,
	}
	for k, v := range s.Labels {
		labels[k] = v
	}
	cfg := &container.Config{
		Image: imageName(p, s), Cmd: s.Command, Entrypoint: s.Entrypoint, Env: environment(s.Environment),
		WorkingDir: s.WorkingDir, User: s.User, Hostname: s.Hostname, Domainname: s.DomainName,
		Labels: labels, Tty: s.Tty, OpenStdin: s.StdinOpen, StopSignal: s.StopSignal,
		ExposedPorts: network.PortSet{},
	}
	if s.StopGracePeriod != nil {
		sec := int(time.Duration(*s.StopGracePeriod).Seconds())
		cfg.StopTimeout = &sec
	}
	for _, e := range s.Expose {
		ports, err := expandPorts(e)
		if err != nil {
			return nil, fmt.Errorf("services.%s.expose: %w", s.Name, err)
		}
		for _, port := range ports {
			cfg.ExposedPorts[port] = struct{}{}
		}
	}
	for _, pc := range s.Ports {
		port, err := parsePort(fmt.Sprintf("%d/%s", pc.Target, protoOf(pc.Protocol)))
		if err != nil {
			return nil, fmt.Errorf("services.%s.ports: %w", s.Name, err)
		}
		cfg.ExposedPorts[port] = struct{}{}
	}
	cfg.Healthcheck = healthcheck(s.HealthCheck)
	return cfg, nil
}

func protoOf(p string) string {
	if p == "" {
		return "tcp"
	}
	return p
}

// expandPorts reads "3000", "3000/udp" or a range "3000-3005[/proto]".
func expandPorts(s string) ([]network.Port, error) {
	if !strings.Contains(s, "/") {
		s += "/tcp"
	}
	pr, err := network.ParsePortRange(s)
	if err != nil {
		return nil, err
	}
	var out []network.Port
	for p := range pr.All() {
		out = append(out, p)
	}
	return out, nil
}

func parsePort(s string) (network.Port, error) {
	if !strings.Contains(s, "/") {
		s += "/tcp"
	}
	return network.ParsePort(s)
}

// environment: a variable without a value (and none in the shell) is
// left out, as compose does.
func environment(env types.MappingWithEquals) []string {
	var out []string
	for k, v := range env {
		if v != nil {
			out = append(out, k+"="+*v)
		}
	}
	sort.Strings(out)
	return out
}

func healthcheck(h *types.HealthCheckConfig) *container.HealthConfig {
	if h == nil {
		return nil
	}
	if h.Disable {
		return &container.HealthConfig{Test: []string{"NONE"}}
	}
	out := &container.HealthConfig{Test: h.Test}
	dur := func(d *types.Duration) time.Duration {
		if d == nil {
			return 0
		}
		return time.Duration(*d)
	}
	out.Interval, out.Timeout, out.StartPeriod, out.StartInterval = dur(h.Interval), dur(h.Timeout), dur(h.StartPeriod), dur(h.StartInterval)
	if h.Retries != nil {
		out.Retries = int(*h.Retries)
	}
	return out
}

func hostConfig(p *types.Project, s types.ServiceConfig, serviceContainer func(string) (string, error)) (*container.HostConfig, error) {
	refs, err := resolveServiceRefs(s, serviceContainer)
	if err != nil {
		return nil, err
	}
	restart, err := restartPolicy(s)
	if err != nil {
		return nil, err
	}
	ports, err := portBindings(s)
	if err != nil {
		return nil, err
	}
	mounts, binds, err := serviceMounts(p, s)
	if err != nil {
		return nil, err
	}
	hc := &container.HostConfig{
		Mounts: mounts, Binds: binds, PortBindings: ports, RestartPolicy: restart,
		Privileged: s.Privileged, CapAdd: s.CapAdd, CapDrop: s.CapDrop, ReadonlyRootfs: s.ReadOnly,
		ExtraHosts: extraHosts(s.ExtraHosts), DNS: dnsAddrs(s.DNS), DNSSearch: s.DNSSearch, DNSOptions: s.DNSOpts,
		Init: s.Init, ShmSize: int64(s.ShmSize), Sysctls: map[string]string(s.Sysctls), SecurityOpt: s.SecurityOpt,
		PidMode: container.PidMode(refs.pid), IpcMode: container.IpcMode(refs.ipc), UTSMode: container.UTSMode(refs.uts),
		CgroupnsMode: container.CgroupnsMode(s.Cgroup), GroupAdd: s.GroupAdd, VolumesFrom: refs.volumesFrom,
		Tmpfs: tmpfsMap(s.Tmpfs), Runtime: s.Runtime, UsernsMode: container.UsernsMode(s.UserNSMode),
		OomScoreAdj: int(s.OomScoreAdj),
	}
	hc.Memory, hc.MemoryReservation, hc.MemorySwap = int64(s.MemLimit), int64(s.MemReservation), int64(s.MemSwapLimit)
	hc.NanoCPUs = int64(s.CPUS * 1e9)
	hc.CPUShares, hc.CPUQuota, hc.CPUPeriod, hc.CpusetCpus = s.CPUShares, s.CPUQuota, s.CPUPeriod, s.CPUSet
	hc.OomKillDisable = &s.OomKillDisable
	if s.PidsLimit != 0 {
		hc.PidsLimit = &s.PidsLimit
	}
	if s.Deploy != nil && s.Deploy.Resources.Limits != nil { // deploy.resources wins, as in compose
		l := s.Deploy.Resources.Limits
		if l.MemoryBytes > 0 {
			hc.Memory = int64(l.MemoryBytes)
		}
		if l.NanoCPUs > 0 {
			hc.NanoCPUs = int64(float64(l.NanoCPUs) * 1e9)
		}
		if l.Pids > 0 {
			hc.PidsLimit = &l.Pids
		}
	}
	for name, u := range s.Ulimits {
		soft, hard := int64(u.Soft), int64(u.Hard)
		if u.Single != 0 {
			soft, hard = int64(u.Single), int64(u.Single)
		}
		hc.Ulimits = append(hc.Ulimits, &units.Ulimit{Name: name, Soft: soft, Hard: hard})
	}
	for _, d := range s.Devices {
		hc.Devices = append(hc.Devices, container.DeviceMapping{PathOnHost: d.Source, PathInContainer: d.Target, CgroupPermissions: d.Permissions})
	}
	if s.Logging != nil {
		hc.LogConfig = container.LogConfig{Type: s.Logging.Driver, Config: s.Logging.Options}
	}
	return hc, nil
}

func restartPolicy(s types.ServiceConfig) (container.RestartPolicy, error) {
	r := s.Restart
	if r == "" && s.Deploy != nil && s.Deploy.RestartPolicy != nil { // deploy.restart_policy, as compose maps it
		switch s.Deploy.RestartPolicy.Condition {
		case "any", "":
			r = "always"
		case "on-failure":
			r = "on-failure"
			if s.Deploy.RestartPolicy.MaxAttempts != nil {
				r += ":" + strconv.FormatUint(*s.Deploy.RestartPolicy.MaxAttempts, 10)
			}
		case "none":
			r = "no"
		}
	}
	name, max, _ := strings.Cut(r, ":")
	switch name {
	case "", "no":
		return container.RestartPolicy{Name: container.RestartPolicyDisabled}, nil
	case "always", "unless-stopped":
		return container.RestartPolicy{Name: container.RestartPolicyMode(name)}, nil
	case "on-failure":
		rp := container.RestartPolicy{Name: container.RestartPolicyOnFailure}
		if max != "" {
			n, err := strconv.Atoi(max)
			if err != nil {
				return rp, fmt.Errorf("services.%s.restart: invalid %q", s.Name, r)
			}
			rp.MaximumRetryCount = n
		}
		return rp, nil
	}
	return container.RestartPolicy{}, fmt.Errorf("services.%s.restart: invalid %q", s.Name, r)
}

func portBindings(s types.ServiceConfig) (network.PortMap, error) {
	out := network.PortMap{}
	for _, pc := range s.Ports {
		port, err := parsePort(fmt.Sprintf("%d/%s", pc.Target, protoOf(pc.Protocol)))
		if err != nil {
			return nil, fmt.Errorf("services.%s.ports: %w", s.Name, err)
		}
		b := network.PortBinding{HostPort: pc.Published}
		if pc.HostIP != "" {
			ip, err := netip.ParseAddr(pc.HostIP)
			if err != nil {
				return nil, fmt.Errorf("services.%s.ports: host ip %q: %w", s.Name, pc.HostIP, err)
			}
			b.HostIP = ip
		}
		out[port] = append(out[port], b)
	}
	return out, nil
}

// extraHosts: compose-go's map to "name:ip" entries, sorted.
func extraHosts(h types.HostsList) []string {
	var out []string
	for name, ips := range h {
		for _, ip := range ips {
			out = append(out, name+":"+ip)
		}
	}
	sort.Strings(out)
	return out
}

func dnsAddrs(in []string) []netip.Addr {
	var out []netip.Addr
	for _, s := range in {
		if ip, err := netip.ParseAddr(s); err == nil {
			out = append(out, ip)
		}
	}
	return out
}

func tmpfsMap(in []string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := map[string]string{}
	for _, t := range in {
		dst, opts, _ := strings.Cut(t, ":")
		out[dst] = opts
	}
	return out
}

// serviceMounts: volumes, binds and tmpfs, plus file secrets and configs
// mounted read-only as compose does (/run/secrets/<name>, /<name>).
//
// Binds that may create their host path (short syntax, create_host_path)
// go as HostConfig.Binds, which makes the directory, as compose sends
// them; the others as mounts, which need the path to exist.
func serviceMounts(p *types.Project, s types.ServiceConfig) ([]mount.Mount, []string, error) {
	var out []mount.Mount
	var binds []string
	for _, v := range s.Volumes {
		if v.Type == types.VolumeTypeBind && v.Bind != nil && v.Bind.CreateHostPath {
			binds = append(binds, bindSpec(v))
			continue
		}
		m := mount.Mount{Type: mount.Type(v.Type), Source: v.Source, Target: v.Target, ReadOnly: v.ReadOnly}
		switch v.Type {
		case types.VolumeTypeVolume:
			if v.Source != "" {
				vol, ok := p.Volumes[v.Source]
				if !ok {
					return nil, nil, fmt.Errorf("services.%s.volumes: undefined volume %q", s.Name, v.Source)
				}
				m.Source = vol.Name
			}
			if v.Volume != nil {
				m.VolumeOptions = &mount.VolumeOptions{NoCopy: v.Volume.NoCopy, Subpath: v.Volume.Subpath}
			}
		case types.VolumeTypeBind:
			if v.Bind != nil {
				m.BindOptions = &mount.BindOptions{Propagation: mount.Propagation(v.Bind.Propagation)}
			}
		case types.VolumeTypeTmpfs:
			if v.Tmpfs != nil {
				m.TmpfsOptions = &mount.TmpfsOptions{SizeBytes: int64(v.Tmpfs.Size), Mode: fileMode(v.Tmpfs.Mode)}
			}
		default:
			return nil, nil, fmt.Errorf("services.%s.volumes: type %q not supported", s.Name, v.Type)
		}
		out = append(out, m)
	}
	for _, sec := range s.Secrets {
		src, ok := p.Secrets[sec.Source]
		if !ok || src.File == "" {
			continue
		}
		target := sec.Target
		if target == "" {
			target = sec.Source
		}
		if !path.IsAbs(target) {
			target = "/run/secrets/" + target
		}
		out = append(out, mount.Mount{Type: mount.TypeBind, Source: src.File, Target: target, ReadOnly: true})
	}
	for _, c := range s.Configs {
		src, ok := p.Configs[c.Source]
		if !ok || src.File == "" {
			continue
		}
		target := c.Target
		if target == "" {
			target = "/" + c.Source
		}
		out = append(out, mount.Mount{Type: mount.TypeBind, Source: src.File, Target: target, ReadOnly: true})
	}
	return out, binds, nil
}

// bindSpec is a -v style bind: src:dst[:ro,z,propagation].
func bindSpec(v types.ServiceVolumeConfig) string {
	var opts []string
	if v.ReadOnly {
		opts = append(opts, "ro")
	}
	if v.Bind != nil {
		if v.Bind.SELinux != "" {
			opts = append(opts, v.Bind.SELinux)
		}
		if v.Bind.Propagation != "" {
			opts = append(opts, v.Bind.Propagation)
		}
	}
	spec := v.Source + ":" + v.Target
	if len(opts) > 0 {
		spec += ":" + strings.Join(opts, ",")
	}
	return spec
}

// serviceRefs are host config values with service: references resolved.
type serviceRefs struct {
	pid, ipc, uts string
	volumesFrom   []string
}

// resolveServiceRefs turns pid/ipc/uts "service:x" into "container:<id>"
// and volumes_from "x[:mode]" into "<id>[:mode]", as compose does;
// "container:name" entries lose their prefix.
func resolveServiceRefs(s types.ServiceConfig, serviceContainer func(string) (string, error)) (serviceRefs, error) {
	mode := func(field, v string) (string, error) {
		svc, ok := strings.CutPrefix(v, "service:")
		if !ok {
			return v, nil
		}
		if serviceContainer == nil {
			return "", fmt.Errorf("services.%s.%s: %s cannot be resolved here", s.Name, field, v)
		}
		id, err := serviceContainer(svc)
		if err != nil {
			return "", fmt.Errorf("services.%s.%s: %w", s.Name, field, err)
		}
		return "container:" + id, nil
	}
	var r serviceRefs
	var err error
	if r.pid, err = mode("pid", s.Pid); err != nil {
		return r, err
	}
	if r.ipc, err = mode("ipc", s.Ipc); err != nil {
		return r, err
	}
	if r.uts, err = mode("uts", s.Uts); err != nil {
		return r, err
	}
	for _, vf := range s.VolumesFrom {
		if name, ok := strings.CutPrefix(vf, "container:"); ok {
			r.volumesFrom = append(r.volumesFrom, name)
			continue
		}
		svc, m, _ := strings.Cut(vf, ":")
		if serviceContainer == nil {
			return r, fmt.Errorf("services.%s.volumes_from: %s cannot be resolved here", s.Name, vf)
		}
		id, err := serviceContainer(svc)
		if err != nil {
			return r, fmt.Errorf("services.%s.volumes_from: %w", s.Name, err)
		}
		if m != "" {
			id += ":" + m
		}
		r.volumesFrom = append(r.volumesFrom, id)
	}
	return r, nil
}

// fileMode is a compose tmpfs mode (octal bits) as an os.FileMode.
func fileMode(m uint32) os.FileMode { return os.FileMode(m) }
