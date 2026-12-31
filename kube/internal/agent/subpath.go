package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// subPathOf is a mount's subPath: its own, or its subPathExpr with the
// container's variables expanded (every one must be set, as kubelet
// asks); "" if it has none. It never leaves the volume.
func subPathOf(m corev1.VolumeMount, vars map[string]string) (string, error) {
	sub := m.SubPath
	if m.SubPathExpr != "" {
		var missing []string
		sub = varRef.ReplaceAllStringFunc(m.SubPathExpr, func(ref string) string {
			if ref == "$$" {
				return "$"
			}
			name := ref[2 : len(ref)-1]
			v := vars[name]
			if v == "" {
				missing = append(missing, name)
			}
			return v
		})
		if len(missing) > 0 {
			sort.Strings(missing)
			return "", fmt.Errorf("volume mount %q: subPathExpr: missing value for %s", m.Name, strings.Join(missing, ", "))
		}
	}
	if sub == "" {
		return "", nil
	}
	if filepath.IsAbs(sub) {
		return "", fmt.Errorf("volume mount %q: subpath %s must not be an absolute path", m.Name, sub)
	}
	for _, part := range strings.Split(filepath.ToSlash(sub), "/") {
		if part == ".." {
			return "", fmt.Errorf("volume mount %q: subpath %q must not contain '..'", m.Name, sub)
		}
	}
	return sub, nil
}

// subPathDir is sub under the node directory root, made (with root's
// mode, as kubelet makes it) if missing; it is refused if a link takes it
// out of root.
func subPathDir(root, sub string) (string, error) {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("subpath %s: %w", sub, err)
	}
	full := filepath.Join(realRoot, sub)
	if _, err := os.Lstat(full); errors.Is(err, os.ErrNotExist) {
		fi, err := os.Stat(realRoot)
		if err != nil {
			return "", fmt.Errorf("subpath %s: %w", sub, err)
		}
		if err := os.MkdirAll(full, fi.Mode().Perm()); err != nil {
			return "", fmt.Errorf("subpath %s: %w", sub, err)
		}
	}
	real, err := filepath.EvalSymlinks(full)
	if err != nil {
		return "", fmt.Errorf("subpath %s: %w", sub, err)
	}
	if real != realRoot && !strings.HasPrefix(real, realRoot+string(filepath.Separator)) {
		return "", fmt.Errorf("subpath %s leaves its volume", sub)
	}
	return real, nil
}

// volumeRoots are the node directories of the engine volumes c mounts
// with a subPath (or subPathExpr), by volume name: such a mount binds a
// directory in one.
func (w *worker) volumeRoots(ctx context.Context, p *corev1.Pod, c *corev1.Container) (map[string]string, error) {
	vols := map[string]*corev1.Volume{}
	for i := range p.Spec.Volumes {
		vols[p.Spec.Volumes[i].Name] = &p.Spec.Volumes[i]
	}
	out := map[string]string{}
	for _, m := range c.VolumeMounts {
		v := vols[m.Name]
		if (m.SubPath == "" && m.SubPathExpr == "") || v == nil || out[v.Name] != "" || !engineVolume(v) {
			continue
		}
		dir, err := w.a.engine.VolumePath(ctx, volumeName(p, v.Name))
		if err != nil {
			return nil, fmt.Errorf("volume %q: %w", v.Name, err)
		}
		out[v.Name] = dir
	}
	return out, nil
}

// engineVolume is whether the agent keeps v as an engine volume.
func engineVolume(v *corev1.Volume) bool {
	switch {
	case v.EmptyDir != nil:
		return v.EmptyDir.Medium != corev1.StorageMediumMemory
	case v.ConfigMap != nil, v.Secret != nil, v.Projected != nil, v.DownwardAPI != nil, v.Image != nil:
		return true
	}
	return false
}
