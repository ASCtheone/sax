package cmmk

import (
	"encoding/base64"
	"fmt"
	"path"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/compose-spec/compose-go/v2/types"
)

// The claims of named volumes: on sax k's local-path class (a directory
// on the node of the claim's first pod), 1Gi unless x-sax-k.size says.
const (
	storageClass = "local-path"
	defaultSize  = "1Gi"
	dataKey      = "content" // the key of a config's or secret's ConfigMap/Secret
)

// podVolumes are the service's pod volumes and its container's mounts;
// writes reports a writable named volume. Bind mounts are refused: the
// files are on this machine, not on the cluster's nodes.
func (c *converter) podVolumes(s types.ServiceConfig) (vols []Volume, mounts []VolumeMount, writes bool) {
	add := func(v Volume, m VolumeMount) {
		v.Name = fmt.Sprintf("v%d", len(vols))
		m.Name = v.Name
		vols, mounts = append(vols, v), append(mounts, m)
	}
	for _, sv := range s.Volumes {
		v, ok := c.volume(s.Name, sv)
		if !ok {
			continue
		}
		add(v, VolumeMount{MountPath: sv.Target, ReadOnly: sv.ReadOnly})
		writes = writes || (v.PersistentVolumeClaim != nil && !sv.ReadOnly)
	}
	for _, t := range s.Tmpfs {
		target, _, _ := strings.Cut(t, ":")
		add(Volume{EmptyDir: &EmptyDir{Medium: "Memory"}}, VolumeMount{MountPath: target})
	}
	for _, ref := range s.Configs {
		v, m := c.fileMount(s.Name, types.FileReferenceConfig(ref), false)
		add(v, m)
	}
	for _, ref := range s.Secrets {
		v, m := c.fileMount(s.Name, types.FileReferenceConfig(ref), true)
		add(v, m)
	}
	return vols, mounts, writes
}

// volume is a service volume's pod volume.
func (c *converter) volume(service string, sv types.ServiceVolumeConfig) (Volume, bool) {
	switch {
	case sv.Type == types.VolumeTypeBind:
		c.fail("service %s: bind mount %s:%s cannot reach the cluster's nodes; use a named volume, or configs for files",
			service, sv.Source, sv.Target)
		return Volume{}, false
	case sv.Type == types.VolumeTypeTmpfs:
		return Volume{EmptyDir: &EmptyDir{Medium: "Memory"}}, true
	case sv.Type == types.VolumeTypeVolume && sv.Source == "":
		return Volume{EmptyDir: &EmptyDir{}}, true // anonymous: the pod's own
	case sv.Type == types.VolumeTypeVolume:
		c.volumes[sv.Source] = true
		return Volume{PersistentVolumeClaim: &ClaimSource{ClaimName: c.claimName(sv.Source), ReadOnly: sv.ReadOnly}}, true
	}
	c.fail("service %s: volume type %s at %s is not supported on a cluster", service, sv.Type, sv.Target)
	return Volume{}, false
}

// claimName is a compose volume's claim: its external name for an
// external volume, which must exist, else the volume's key.
func (c *converter) claimName(key string) string {
	if v, ok := c.p.Volumes[key]; ok && bool(v.External) && v.Name != "" {
		return dnsName(v.Name)
	}
	return dnsName(key)
}

// claims are the PersistentVolumeClaims of the named volumes mounted.
func (c *converter) claims() []Object {
	var out []Object
	for _, key := range sortedKeys(c.volumes) {
		v := c.p.Volumes[key]
		if v.External {
			continue
		}
		if v.Driver != "" && v.Driver != "local" {
			c.note("volume %s: driver %s is ignored; the claim uses the %s class", key, v.Driver, storageClass)
		}
		spec := ClaimSpec{AccessModes: []string{"ReadWriteOnce"}, StorageClassName: storageClass,
			Resources: ClaimResources{Requests: map[string]string{"storage": c.size(key, v)}}}
		out = append(out, Object{APIVersion: "v1", Kind: "PersistentVolumeClaim", Metadata: c.meta(dnsName(key), ""), Spec: spec})
	}
	return out
}

// size is x-sax-k.size, else driver_opts.size, else 1Gi.
func (c *converter) size(key string, v types.VolumeConfig) string {
	ext, _ := v.Extensions[extension].(map[string]any)
	if s, ok := ext["size"].(string); ok && s != "" {
		return s
	}
	if s := v.DriverOpts["size"]; s != "" {
		return s
	}
	return defaultSize
}

// fileMount mounts a config or secret as one file: at its target, else
// /<name> for a config and /run/secrets/<name> for a secret.
func (c *converter) fileMount(service string, ref types.FileReferenceConfig, secret bool) (Volume, VolumeMount) {
	target := ref.Target
	switch {
	case target == "" && secret:
		target = "/run/secrets/" + ref.Source
	case target == "":
		target = "/" + ref.Source
	case !path.IsAbs(target) && secret:
		target = "/run/secrets/" + target
	}
	if ref.UID != "" || ref.GID != "" {
		c.note("service %s: uid/gid of %s are ignored", service, ref.Source)
	}
	items := []KeyToPath{{Key: dataKey, Path: dataKey}}
	if ref.Mode != nil {
		mode := int32(*ref.Mode)
		items[0].Mode = &mode
	}
	m := VolumeMount{MountPath: target, SubPath: dataKey, ReadOnly: true}
	if secret {
		c.secrets[ref.Source] = true
		return Volume{Secret: &SecretSource{SecretName: c.fileObjectName(ref.Source, types.FileObjectConfig(c.p.Secrets[ref.Source])), Items: items}}, m
	}
	c.configs[ref.Source] = true
	return Volume{ConfigMap: &ConfigSource{Name: c.fileObjectName(ref.Source, types.FileObjectConfig(c.p.Configs[ref.Source])), Items: items}}, m
}

// fileObjectName is a config's or secret's object: the existing one of an
// external one, else one named after its key.
func (c *converter) fileObjectName(key string, f types.FileObjectConfig) string {
	if f.External && f.Name != "" {
		return dnsName(f.Name)
	}
	return dnsName(key)
}

// configMaps are the configs mounted, with their content.
func (c *converter) configMaps() []Object {
	var out []Object
	for _, key := range sortedKeys(c.configs) {
		f := types.FileObjectConfig(c.p.Configs[key])
		if f.External {
			continue
		}
		b, ok := c.content("config", key, f)
		if !ok {
			continue
		}
		o := Object{APIVersion: "v1", Kind: "ConfigMap", Metadata: c.meta(dnsName(key), "")}
		if utf8.Valid(b) {
			o.Data = map[string]string{dataKey: string(b)}
		} else {
			o.BinaryData = map[string]string{dataKey: base64.StdEncoding.EncodeToString(b)}
		}
		out = append(out, o)
	}
	return out
}

// secretObjects are the secrets mounted, with their content.
func (c *converter) secretObjects() []Object {
	var out []Object
	for _, key := range sortedKeys(c.secrets) {
		f := types.FileObjectConfig(c.p.Secrets[key])
		if f.External {
			continue
		}
		b, ok := c.content("secret", key, f)
		if !ok {
			continue
		}
		out = append(out, Object{APIVersion: "v1", Kind: "Secret", Metadata: c.meta(dnsName(key), ""), Type: "Opaque",
			Data: map[string]string{dataKey: base64.StdEncoding.EncodeToString(b)}})
	}
	return out
}

// content is a config's or secret's bytes: inline, from an environment
// variable, or from a file.
func (c *converter) content(what, key string, f types.FileObjectConfig) ([]byte, bool) {
	switch {
	case f.Content != "":
		return []byte(f.Content), true
	case f.Environment != "":
		v, ok := c.p.Environment[f.Environment]
		if !ok {
			c.fail("%s %s: environment variable %s is not set", what, key, f.Environment)
		}
		return []byte(v), ok
	case f.File != "" && c.o.ReadFile != nil:
		b, err := c.o.ReadFile(f.File)
		if err != nil {
			c.fail("%s %s: %v", what, key, err)
			return nil, false
		}
		return b, true
	}
	c.fail("%s %s: no content, environment or file to read", what, key)
	return nil, false
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
