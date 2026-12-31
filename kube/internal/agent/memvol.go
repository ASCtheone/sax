package agent

import (
	"fmt"
	"os"
	"path/filepath"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
)

// memoryDir is where a pod's memory-backed emptyDir is mounted on the
// node.
func (a *Agent) memoryDir(uid types.UID, vol string) string {
	return filepath.Join(a.podDir(uid), "memory", vol)
}

// memoryVolumes mounts the pod's memory-backed emptyDirs on the node, as
// kubelet does: one tmpfs each, which the pod's containers share and
// which outlives a container's restart. They are by volume name; a
// volume the node can't mount (no data directory, not Linux, not root)
// is left out: each container gets a tmpfs of its own there.
func (a *Agent) memoryVolumes(p *corev1.Pod) map[string]string {
	out := map[string]string{}
	if a.opts.DataDir == "" {
		return out
	}
	for _, v := range p.Spec.Volumes {
		if v.EmptyDir == nil || v.EmptyDir.Medium != corev1.StorageMediumMemory {
			continue
		}
		dir := a.memoryDir(p.UID, v.Name)
		size := int64(0)
		if l := v.EmptyDir.SizeLimit; l != nil {
			size = l.Value()
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			a.logf("pod %s/%s: volume %s: %v", p.Namespace, p.Name, v.Name, err)
			continue
		}
		if err := mountTmpfs(dir, size); err != nil {
			a.logf("pod %s/%s: volume %s: %v; a tmpfs per container", p.Namespace, p.Name, v.Name, err)
			continue
		}
		out[v.Name] = dir
	}
	return out
}

// unmountMemory unmounts the pod's memory-backed emptyDirs, before its
// directory goes.
func (a *Agent) unmountMemory(uid types.UID) error {
	dirs, err := os.ReadDir(filepath.Join(a.podDir(uid), "memory"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("pod %s's memory volumes: %w", uid, err)
	}
	for _, d := range dirs {
		if err := unmountTmpfs(filepath.Join(a.podDir(uid), "memory", d.Name())); err != nil {
			return err
		}
	}
	return nil
}
