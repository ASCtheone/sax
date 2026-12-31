package agent

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// volumes sets up a pod's engine volumes, and keeps its ConfigMap and
// Secret volumes' files current.
type volumes struct {
	engine Engine
	objs   Objects
	// filled is each volume's files' hash, so unchanged ones aren't
	// written again
	filled map[string]string
	made   map[string]bool
	// tokens are the pod's service account tokens (projected.go)
	tokens *podTokens
	// certs are its podCertificate sources' credentials (podcerts.go)
	certs *podCerts
	// alloc is the node's allocatable resources, for downward API
	// resource fields; nil: none known
	alloc func() corev1.ResourceList
	// pull fetches an image volume's image, by its pull policy
	pull func(ctx context.Context, image string, policy corev1.PullPolicy) error
}

func newVolumes(e Engine, objs Objects, alloc func() corev1.ResourceList) *volumes {
	return &volumes{engine: e, objs: objs, filled: map[string]string{}, made: map[string]bool{}, alloc: alloc}
}

// ensure makes the pod's volumes and fills the ConfigMap and Secret ones.
func (v *volumes) ensure(ctx context.Context, p *corev1.Pod) error {
	for i := range p.Spec.Volumes {
		vol := &p.Spec.Volumes[i]
		name := volumeName(p, vol.Name)
		var files map[string]file
		var err error
		switch {
		case vol.EmptyDir != nil && vol.EmptyDir.Medium == corev1.StorageMediumMemory, vol.HostPath != nil, vol.PersistentVolumeClaim != nil:
			continue // tmpfs, or a path on the node
		case vol.Image != nil:
			if err := v.fillImage(ctx, p, vol, name); err != nil {
				return fmt.Errorf("volume %s: %w", vol.Name, err)
			}
			continue
		case vol.EmptyDir != nil:
		case vol.ConfigMap != nil:
			files, err = v.configMapFiles(ctx, p.Namespace, vol.ConfigMap)
		case vol.Secret != nil:
			files, err = v.secretFiles(ctx, p.Namespace, vol.Secret)
		case vol.Projected != nil:
			files, err = v.projectedFiles(ctx, p, vol.Name, vol.Projected)
		case vol.DownwardAPI != nil:
			files, err = downwardFiles(p, vol.DownwardAPI.Items, vol.DownwardAPI.DefaultMode, v.allocatable())
		default:
			continue // containerSpec says it isn't supported
		}
		if err != nil {
			return fmt.Errorf("volume %s: %w", vol.Name, err)
		}
		if !v.made[name] {
			labels := map[string]string{ManagedLabel: "true", PodUIDLabel: string(p.UID)}
			if err := v.engine.CreateVolume(ctx, name, labels); err != nil {
				return fmt.Errorf("volume %s: %w", vol.Name, err)
			}
			if vol.EmptyDir != nil {
				if err := v.engine.OpenVolume(ctx, name); err != nil {
					return fmt.Errorf("volume %s: %w", vol.Name, err)
				}
			}
			v.made[name] = true
		}
		if files == nil {
			continue
		}
		data, sum, err := tarOf(files)
		if err != nil {
			return fmt.Errorf("volume %s: %w", vol.Name, err)
		}
		if v.filled[name] == sum {
			continue
		}
		if err := v.fill(ctx, p, name, files, data); err != nil {
			return fmt.Errorf("volume %s: %w", vol.Name, err)
		}
		v.filled[name] = sum
	}
	return nil
}

// fill writes a volume's files: atomically in its directory on the node,
// where the engine says where that is (running containers see updates,
// as kubelet's), else through the engine's import (a volume no running
// container mounts).
func (v *volumes) fill(ctx context.Context, p *corev1.Pod, name string, files map[string]file, data []byte) error {
	dir, err := v.engine.VolumePath(ctx, name)
	if err != nil {
		return v.engine.FillVolume(ctx, name, data)
	}
	return writeAtomic(dir, files, fsGroup(p))
}

// fsGroup is the pod's fsGroup, or -1.
func fsGroup(p *corev1.Pod) int {
	if sc := p.Spec.SecurityContext; sc != nil && sc.FSGroup != nil {
		return int(*sc.FSGroup)
	}
	return -1
}

func (v *volumes) configMapFiles(ctx context.Context, ns string, src *corev1.ConfigMapVolumeSource) (map[string]file, error) {
	cm, err := v.objs.ConfigMap(ctx, ns, src.Name)
	if apierrors.IsNotFound(err) && src.Optional != nil && *src.Optional {
		return map[string]file{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("configmap %s: %w", src.Name, err)
	}
	data := map[string][]byte{}
	for k, s := range cm.Data {
		data[k] = []byte(s)
	}
	for k, b := range cm.BinaryData {
		data[k] = b
	}
	return volumeFiles(data, src.Items, src.DefaultMode, src.Optional != nil && *src.Optional)
}

func (v *volumes) secretFiles(ctx context.Context, ns string, src *corev1.SecretVolumeSource) (map[string]file, error) {
	s, err := v.objs.Secret(ctx, ns, src.SecretName)
	if apierrors.IsNotFound(err) && src.Optional != nil && *src.Optional {
		return map[string]file{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("secret %s: %w", src.SecretName, err)
	}
	return volumeFiles(s.Data, src.Items, src.DefaultMode, src.Optional != nil && *src.Optional)
}

// remove deletes the pod's engine volumes.
func (v *volumes) remove(ctx context.Context, p *corev1.Pod) error {
	for i := range p.Spec.Volumes {
		if err := v.engine.RemoveVolume(ctx, volumeName(p, p.Spec.Volumes[i].Name)); err != nil {
			return err
		}
	}
	return nil
}

// tarOf is files as a tar, with their directories, and its hash.
func tarOf(files map[string]file) ([]byte, string, error) {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	dirs := map[string]bool{}
	epoch := time.Unix(0, 0)
	for _, n := range names {
		for d := path.Dir(n); d != "." && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	var dl []string
	for d := range dirs {
		dl = append(dl, d)
	}
	sort.Slice(dl, func(i, j int) bool {
		return strings.Count(dl[i], "/") < strings.Count(dl[j], "/") || (strings.Count(dl[i], "/") == strings.Count(dl[j], "/") && dl[i] < dl[j])
	})
	for _, d := range dl {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d + "/", Mode: 0o755, ModTime: epoch}); err != nil {
			return nil, "", err
		}
	}
	for _, n := range names {
		f := files[n]
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: n, Mode: f.mode, Size: int64(len(f.data)), ModTime: epoch}); err != nil {
			return nil, "", err
		}
		if _, err := tw.Write(f.data); err != nil {
			return nil, "", err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), fmt.Sprintf("%x", sum), nil
}

// allocatable is the node's allocatable resources, if known.
func (v *volumes) allocatable() corev1.ResourceList {
	if v.alloc == nil {
		return nil
	}
	return v.alloc()
}
