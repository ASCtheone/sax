package agent

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// Labels on the agent's containers and volumes.
const (
	PodUIDLabel       = "k.sax.dev/pod-uid"
	podNameLabel      = "k.sax.dev/pod-name"
	podNamespaceLabel = "k.sax.dev/pod-namespace"
	containerLabel    = "k.sax.dev/container"
	restartLabel      = "k.sax.dev/restart"
	initLabel         = "k.sax.dev/init"
	// sandboxName is the sandbox's container name, as Kubernetes calls it
	sandboxName = "POD"
)

// PauseImage is the sandbox's image by default: it holds the pod's
// network.
const PauseImage = "registry.k8s.io/pause:3.10"

// Objects are what a pod's spec refers to: its ConfigMaps and Secrets.
type Objects interface {
	ConfigMap(ctx context.Context, ns, name string) (*corev1.ConfigMap, error)
	Secret(ctx context.Context, ns, name string) (*corev1.Secret, error)
	// RuntimeHandler is a RuntimeClass's handler.
	RuntimeHandler(ctx context.Context, class string) (string, error)
	// Services are the services a pod in ns sees: its namespace's and
	// the default one's.
	Services(ctx context.Context, ns string) ([]corev1.Service, error)
	// ClaimVolume is the volume bound to a PersistentVolumeClaim.
	ClaimVolume(ctx context.Context, ns, claim string) (*corev1.PersistentVolume, error)
}

// containerName is the engine's name for a pod's container: Kubernetes'
// k8s_CONTAINER_POD_NAMESPACE_UID_ATTEMPT.
func containerName(p *corev1.Pod, container string, attempt int) string {
	return fmt.Sprintf("k8s_%s_%s_%s_%s_%d", container, p.Name, p.Namespace, p.UID, attempt)
}

func labelsFor(p *corev1.Pod, container string, attempt int, init bool) map[string]string {
	l := map[string]string{ManagedLabel: "true", PodUIDLabel: string(p.UID), podNameLabel: p.Name,
		podNamespaceLabel: p.Namespace, containerLabel: container, restartLabel: strconv.Itoa(attempt)}
	if init {
		l[initLabel] = "true"
	}
	return l
}

// volumeName is the engine volume for one of a pod's volumes.
func volumeName(p *corev1.Pod, vol string) string {
	return "k8s-" + string(p.UID) + "-" + vol
}

// hostNetworkMode is the engine's network mode for the node's network.
const hostNetworkMode = "host"

// sandboxSpec is the pod's sandbox: the pause container whose network the
// containers join, with the pod's hostname and host ports.
func sandboxSpec(p *corev1.Pod, image string, attempt int) ContainerSpec {
	return ContainerSpec{Image: image, Labels: labelsFor(p, sandboxName, attempt, false), Hostname: hostname(p),
		Ports: hostPorts(p.Spec.Containers), Sysctls: sysctls(p)}
}

// sysctls are the pod's kernel parameters, set in its sandbox and in each
// of its containers (whose IPC namespaces are their own); nil if none.
func sysctls(p *corev1.Pod) map[string]string {
	sc := p.Spec.SecurityContext
	if sc == nil || len(sc.Sysctls) == 0 {
		return nil
	}
	out := make(map[string]string, len(sc.Sysctls))
	for _, s := range sc.Sysctls {
		if p.Spec.HostNetwork && (strings.HasPrefix(s.Name, "net.") || strings.HasPrefix(s.Name, "net/")) {
			continue // the node's own network: never from a pod
		}
		out[s.Name] = s.Value
	}
	return out
}

// withHostIP is p with its node's IP in its status, for the downward
// API, before the agent has written it there.
func withHostIP(p *corev1.Pod, ip string) *corev1.Pod {
	if p.Status.HostIP != "" || ip == "" {
		return p
	}
	cp := *p
	cp.Status.HostIP, cp.Status.HostIPs = ip, []corev1.HostIP{{IP: ip}}
	return &cp
}

// hostNetSandbox is a sandbox on the node's network: the node's name
// and addresses, nothing to publish.
func hostNetSandbox(sb ContainerSpec) ContainerSpec {
	// the node's network: its name, addresses and ports are the node's
	sb.NetworkMode, sb.Hostname, sb.Domainname, sb.Ports = hostNetworkMode, "", "", nil
	return sb
}

// hostPorts are the containers' ports published on the node.
func hostPorts(cs []corev1.Container) []HostPort {
	var out []HostPort
	for _, c := range cs {
		for _, port := range c.Ports {
			if port.HostPort > 0 {
				out = append(out, HostPort{ContainerPort: port.ContainerPort, HostPort: port.HostPort,
					Protocol: string(port.Protocol), HostIP: port.HostIP})
			}
		}
	}
	return out
}

func hostname(p *corev1.Pod) string {
	if p.Spec.Hostname != "" {
		return p.Spec.Hostname
	}
	return truncateHostname(p.Name)
}

// maxHostname is the kernel's longest hostname.
const maxHostname = 63

// truncateHostname is name cut to a hostname's length, as kubelet's: no
// trailing '-' or '.' left.
func truncateHostname(name string) string {
	if len(name) <= maxHostname {
		return name
	}
	return strings.TrimRight(name[:maxHostname], "-.")
}

// containerSpec is one of the pod's containers, in the sandbox's network.
func containerSpec(ctx context.Context, objs Objects, p *corev1.Pod, c *corev1.Container, sandboxID, podIP string, attempt int, init bool, alloc corev1.ResourceList, roots map[string]string) (ContainerSpec, error) {
	env, err := environment(ctx, objs, p, c, podIP, alloc)
	if err != nil {
		return ContainerSpec{}, err
	}
	vars := map[string]string{}
	for _, e := range env {
		k, v, _ := strings.Cut(e, "=")
		vars[k] = v
	}
	s := ContainerSpec{
		Image: c.Image, Env: env, WorkingDir: c.WorkingDir, Labels: labelsFor(p, c.Name, attempt, init),
		NetworkMode: "container:" + sandboxID, IpcMode: "container:" + sandboxID, Tty: c.TTY, Stdin: c.Stdin, StdinOnce: c.StdinOnce,
		Sysctls: sysctls(p),
	}
	if len(c.Command) > 0 {
		s.Entrypoint = expandAll(c.Command, vars)
	}
	if len(c.Args) > 0 {
		s.Cmd = expandAll(c.Args, vars)
	}
	if q, ok := c.Resources.Limits[corev1.ResourceCPU]; ok {
		s.NanoCPUs = q.MilliValue() * 1_000_000
	}
	if q, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
		s.Memory = q.Value()
	}
	if sc := c.SecurityContext; sc != nil {
		s.Privileged = sc.Privileged != nil && *sc.Privileged
		s.ReadOnly = sc.ReadOnlyRootFilesystem != nil && *sc.ReadOnlyRootFilesystem
		if sc.AllowPrivilegeEscalation != nil && !*sc.AllowPrivilegeEscalation {
			s.SecurityOpt = append(s.SecurityOpt, "no-new-privileges")
		}
	}
	s.User = user(runAs(p, c))
	s.GroupAdd = groupAdd(p)
	nodeDirs, err := claimPaths(ctx, objs, p, c)
	if err != nil {
		return s, err
	}
	for k, v := range roots {
		nodeDirs[k] = v
	}
	s.Binds, s.Tmpfs, err = mounts(p, c, nodeDirs, vars)
	return s, err
}

// groupAdd are the supplementary groups of the pod's processes, as
// kubelet gives them: its fsGroup, then its supplementalGroups.
func groupAdd(p *corev1.Pod) []string {
	sc := p.Spec.SecurityContext
	if sc == nil {
		return nil
	}
	var out []string
	if sc.FSGroup != nil {
		out = append(out, strconv.FormatInt(*sc.FSGroup, 10))
	}
	for _, g := range sc.SupplementalGroups {
		out = append(out, strconv.FormatInt(g, 10))
	}
	return out
}

// runAs is the user and group c runs as: its own, else the pod's.
func runAs(p *corev1.Pod, c *corev1.Container) (uid, gid *int64) {
	if sc := p.Spec.SecurityContext; sc != nil {
		uid, gid = sc.RunAsUser, sc.RunAsGroup
	}
	if sc := c.SecurityContext; sc != nil {
		if sc.RunAsUser != nil {
			uid = sc.RunAsUser
		}
		if sc.RunAsGroup != nil {
			gid = sc.RunAsGroup
		}
	}
	return uid, gid
}

func user(uid, gid *int64) string {
	switch {
	case uid == nil:
		return ""
	case gid == nil:
		return strconv.FormatInt(*uid, 10)
	}
	return fmt.Sprintf("%d:%d", *uid, *gid)
}

// claimPaths are the node paths of the volumes bound to the claims c
// mounts, by volume name.
func claimPaths(ctx context.Context, objs Objects, p *corev1.Pod, c *corev1.Container) (map[string]string, error) {
	used := map[string]bool{}
	for _, m := range c.VolumeMounts {
		used[m.Name] = true
	}
	out := map[string]string{}
	for _, v := range p.Spec.Volumes {
		if v.PersistentVolumeClaim == nil || !used[v.Name] {
			continue
		}
		pv, err := objs.ClaimVolume(ctx, p.Namespace, v.PersistentVolumeClaim.ClaimName)
		if err != nil {
			return nil, fmt.Errorf("volume %q: %w", v.Name, err)
		}
		switch {
		case pv.Spec.HostPath != nil:
			if pv.Annotations[provisionedByAnnotation] == localPathProvisioner {
				if err := makeLocalPathDir(pv.Spec.HostPath.Path); err != nil {
					return nil, fmt.Errorf("volume %q: %w", v.Name, err)
				}
			}
			out[v.Name] = pv.Spec.HostPath.Path
		case pv.Spec.Local != nil:
			out[v.Name] = pv.Spec.Local.Path
		default:
			return nil, fmt.Errorf("volume %q: persistent volume %s isn't a hostPath or local one", v.Name, pv.Name)
		}
	}
	return out, nil
}

// mounts are c's volume mounts: engine volumes for emptyDir, ConfigMap
// and Secret volumes, host paths for hostPath and for claims, tmpfs for
// memory-backed emptyDirs. nodeDirs are the node directories of claims'
// volumes and of the engine volumes mounted with a subPath, by volume
// name; such a mount binds the directory in it (vars expand
// subPathExpr).
func mounts(p *corev1.Pod, c *corev1.Container, nodeDirs, vars map[string]string) ([]string, map[string]string, error) {
	vols := map[string]*corev1.Volume{}
	for i := range p.Spec.Volumes {
		vols[p.Spec.Volumes[i].Name] = &p.Spec.Volumes[i]
	}
	var binds []string
	tmpfs := map[string]string{}
	for _, m := range c.VolumeMounts {
		v := vols[m.Name]
		if v == nil {
			return nil, nil, fmt.Errorf("volume mount %q: no such volume", m.Name)
		}
		sub, err := subPathOf(m, vars)
		if err != nil {
			return nil, nil, err
		}
		src := volumeName(p, v.Name)
		switch {
		case v.EmptyDir != nil && v.EmptyDir.Medium == corev1.StorageMediumMemory && nodeDirs[v.Name] != "":
			src = nodeDirs[v.Name] // the pod's tmpfs on the node
		case v.EmptyDir != nil && v.EmptyDir.Medium == corev1.StorageMediumMemory:
			if sub != "" {
				return nil, nil, fmt.Errorf("volume mount %q: a subPath of a memory-backed emptyDir isn't supported", m.Name)
			}
			opts := "rw"
			if m.ReadOnly {
				opts = "ro"
			}
			tmpfs[m.MountPath] = opts
			continue
		case v.HostPath != nil:
			src = v.HostPath.Path
		case v.PersistentVolumeClaim != nil:
			src = nodeDirs[v.Name]
			if src == "" {
				return nil, nil, fmt.Errorf("volume %q: its claim has no volume", v.Name)
			}
		case v.EmptyDir != nil, v.ConfigMap != nil, v.Secret != nil, v.Projected != nil, v.DownwardAPI != nil:
		default:
			return nil, nil, fmt.Errorf("volume %q: only emptyDir, hostPath, configMap, secret, projected, downwardAPI and persistentVolumeClaim volumes are supported yet", v.Name)
		}
		if sub != "" {
			root := src
			if engineVolume(v) {
				root = nodeDirs[v.Name]
			}
			if root == "" {
				return nil, nil, fmt.Errorf("volume mount %q: no node directory for its subPath", m.Name)
			}
			if src, err = subPathDir(root, sub); err != nil {
				return nil, nil, fmt.Errorf("volume mount %q: %w", m.Name, err)
			}
		}
		bind := src + ":" + m.MountPath
		if m.ReadOnly || v.ConfigMap != nil || v.Secret != nil || v.Projected != nil || v.DownwardAPI != nil || v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ReadOnly {
			bind += ":ro"
		}
		binds = append(binds, bind)
	}
	return binds, tmpfs, nil
}

// environment is c's environment: envFrom first, then env, with $(VAR)
// references to earlier variables expanded, as Kubernetes does.
// alloc is the node's allocatable resources, the limits of a container
// without its own.
func environment(ctx context.Context, objs Objects, p *corev1.Pod, c *corev1.Container, podIP string, alloc corev1.ResourceList) ([]string, error) {
	vars := map[string]string{}
	var order []string
	set := func(k, v string) {
		if _, ok := vars[k]; !ok {
			order = append(order, k)
		}
		vars[k] = v
	}
	svcs, err := objs.Services(ctx, p.Namespace)
	if err != nil {
		return nil, fmt.Errorf("services: %w", err)
	}
	for _, e := range serviceEnv(p, svcs) {
		k, v, _ := strings.Cut(e, "=")
		set(k, v)
	}
	for _, from := range c.EnvFrom {
		data, err := envFromSource(ctx, objs, p.Namespace, from)
		if err != nil {
			return nil, err
		}
		keys := make([]string, 0, len(data))
		for k := range data {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			set(from.Prefix+k, data[k])
		}
	}
	for _, e := range c.Env {
		v := expand(e.Value, vars)
		if e.ValueFrom != nil {
			var err error
			if v, err = envValue(ctx, objs, p, c, e.ValueFrom, podIP, alloc); err != nil {
				return nil, fmt.Errorf("env %s: %w", e.Name, err)
			}
		}
		set(e.Name, v)
	}
	out := make([]string, len(order))
	for i, k := range order {
		out[i] = k + "=" + vars[k]
	}
	return out, nil
}

func envFromSource(ctx context.Context, objs Objects, ns string, from corev1.EnvFromSource) (map[string]string, error) {
	switch {
	case from.ConfigMapRef != nil:
		cm, err := objs.ConfigMap(ctx, ns, from.ConfigMapRef.Name)
		if apierrors.IsNotFound(err) && from.ConfigMapRef.Optional != nil && *from.ConfigMapRef.Optional {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("configmap %s: %w", from.ConfigMapRef.Name, err)
		}
		return cm.Data, nil
	case from.SecretRef != nil:
		s, err := objs.Secret(ctx, ns, from.SecretRef.Name)
		if apierrors.IsNotFound(err) && from.SecretRef.Optional != nil && *from.SecretRef.Optional {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("secret %s: %w", from.SecretRef.Name, err)
		}
		out := map[string]string{}
		for k, v := range s.Data {
			out[k] = string(v)
		}
		return out, nil
	}
	return nil, nil
}

// envValue is a valueFrom: a field of the pod, or a ConfigMap's or
// Secret's key.
func envValue(ctx context.Context, objs Objects, p *corev1.Pod, c *corev1.Container, from *corev1.EnvVarSource, podIP string, alloc corev1.ResourceList) (string, error) {
	switch {
	case from.FieldRef != nil:
		return podField(p, from.FieldRef.FieldPath, podIP)
	case from.ConfigMapKeyRef != nil:
		r := from.ConfigMapKeyRef
		cm, err := objs.ConfigMap(ctx, p.Namespace, r.Name)
		if err == nil {
			if v, ok := cm.Data[r.Key]; ok {
				return v, nil
			}
			err = fmt.Errorf("configmap %s has no key %s", r.Name, r.Key)
		}
		if r.Optional != nil && *r.Optional {
			return "", nil
		}
		return "", err
	case from.SecretKeyRef != nil:
		r := from.SecretKeyRef
		s, err := objs.Secret(ctx, p.Namespace, r.Name)
		if err == nil {
			if v, ok := s.Data[r.Key]; ok {
				return string(v), nil
			}
			err = fmt.Errorf("secret %s has no key %s", r.Name, r.Key)
		}
		if r.Optional != nil && *r.Optional {
			return "", nil
		}
		return "", err
	case from.ResourceFieldRef != nil:
		return resourceField(p, c, from.ResourceFieldRef, alloc)
	}
	return "", nil
}

var labelPath = regexp.MustCompile(`^metadata\.(labels|annotations)\['(.+)'\]$`)

// podField is a downward API field of the pod.
func podField(p *corev1.Pod, field, podIP string) (string, error) {
	switch field {
	case "metadata.name":
		return p.Name, nil
	case "metadata.namespace":
		return p.Namespace, nil
	case "metadata.uid":
		return string(p.UID), nil
	case "spec.nodeName":
		return p.Spec.NodeName, nil
	case "spec.serviceAccountName":
		return p.Spec.ServiceAccountName, nil
	case "status.podIP", "status.podIPs":
		return podIP, nil
	case "status.hostIP", "status.hostIPs":
		return p.Status.HostIP, nil
	}
	if m := labelPath.FindStringSubmatch(field); m != nil {
		if m[1] == "labels" {
			return p.Labels[m[2]], nil
		}
		return p.Annotations[m[2]], nil
	}
	return "", fmt.Errorf("field %s isn't supported", field)
}

var varRef = regexp.MustCompile(`\$\$|\$\(([A-Za-z_][A-Za-z0-9_.-]*)\)`)

// expand replaces $(VAR) with VAR's value if it is set, and $$ with $,
// as Kubernetes does.
func expand(s string, vars map[string]string) string {
	return varRef.ReplaceAllStringFunc(s, func(m string) string {
		if m == "$$" {
			return "$"
		}
		if v, ok := vars[m[2:len(m)-1]]; ok {
			return v
		}
		return m
	})
}

func expandAll(in []string, vars map[string]string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = expand(s, vars)
	}
	return out
}

// volumeFiles is a ConfigMap or Secret volume's files: its keys (or the
// items asked for, at their paths), with their modes. An item whose key
// is missing is left out of an optional volume, as Kubernetes does (Argo
// CD's server maps an optional key of its params ConfigMap so).
func volumeFiles(data map[string][]byte, items []corev1.KeyToPath, defaultMode *int32, optional bool) (map[string]file, error) {
	mode := int64(0o644)
	if defaultMode != nil {
		mode = int64(*defaultMode)
	}
	out := map[string]file{}
	if len(items) == 0 {
		for k, v := range data {
			out[k] = file{data: v, mode: mode}
		}
		return out, nil
	}
	for _, it := range items {
		v, ok := data[it.Key]
		if !ok && optional {
			continue
		}
		if !ok {
			return nil, fmt.Errorf("no key %s", it.Key)
		}
		m := mode
		if it.Mode != nil {
			m = int64(*it.Mode)
		}
		p := path.Clean(it.Path)
		if path.IsAbs(p) || p == ".." || strings.HasPrefix(p, "../") {
			return nil, fmt.Errorf("item path %q leaves the volume", it.Path)
		}
		out[p] = file{data: v, mode: m}
	}
	return out, nil
}

type file struct {
	data []byte
	mode int64
}
