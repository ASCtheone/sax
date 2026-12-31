package agent

import (
	"context"
	"os"
	"path"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The provisioner of the built-in local-path class, and the annotation
// that names a volume's (apiserver.LocalPathProvisioner; not imported,
// the agent doesn't depend on the API server).
const (
	localPathProvisioner    = "k.sax.dev/local-path"
	provisionedByAnnotation = "pv.kubernetes.io/provisioned-by"
)

// reclaim deletes, every period, the released local-path volumes on this
// node whose policy is Delete: their directory, then the volume.
func (a *Agent) reclaim(ctx context.Context, period time.Duration) {
	t := time.NewTicker(period)
	defer t.Stop()
	for {
		a.reclaimOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *Agent) reclaimOnce(ctx context.Context) {
	l, err := a.client.CoreV1().PersistentVolumes().List(ctx, metav1.ListOptions{})
	if err != nil {
		if ctx.Err() == nil {
			a.logf("list persistent volumes: %v", err)
		}
		return
	}
	for i := range l.Items {
		pv := &l.Items[i]
		if !a.mayReclaim(pv) {
			continue
		}
		if err := os.RemoveAll(pv.Spec.HostPath.Path); err != nil {
			a.logf("volume %s: remove %s: %v", pv.Name, pv.Spec.HostPath.Path, err)
			continue
		}
		uid := pv.UID
		err := a.client.CoreV1().PersistentVolumes().Delete(ctx, pv.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
		if err != nil && !apierrors.IsNotFound(err) {
			a.logf("volume %s: delete: %v", pv.Name, err)
			continue
		}
		a.logf("volume %s: released, deleted", pv.Name)
	}
}

// mayReclaim is whether pv is a released local-path volume of this node,
// to delete, that no pod here still mounts.
func (a *Agent) mayReclaim(pv *corev1.PersistentVolume) bool {
	switch {
	case pv.Status.Phase != corev1.VolumeReleased, pv.Spec.PersistentVolumeReclaimPolicy != corev1.PersistentVolumeReclaimDelete,
		pv.Annotations[provisionedByAnnotation] != localPathProvisioner, pv.Spec.HostPath == nil, pv.Spec.ClaimRef == nil:
		return false
	case !onlyOn(pv, a.opts.NodeName):
		return false
	}
	// its directory is the one the provisioner names after it
	p := pv.Spec.HostPath.Path
	if !path.IsAbs(p) || path.Clean(p) != p || !strings.HasPrefix(path.Base(p), pv.Name+"_") {
		return false
	}
	return a.pods != nil && a.volumeUser(pv) == ""
}

// onlyOn is whether pv's node affinity is node's hostname alone.
func onlyOn(pv *corev1.PersistentVolume, node string) bool {
	if pv.Spec.NodeAffinity == nil || pv.Spec.NodeAffinity.Required == nil || len(pv.Spec.NodeAffinity.Required.NodeSelectorTerms) != 1 {
		return false
	}
	exprs := pv.Spec.NodeAffinity.Required.NodeSelectorTerms[0].MatchExpressions
	return len(exprs) == 1 && exprs[0].Key == corev1.LabelHostname && exprs[0].Operator == corev1.NodeSelectorOpIn &&
		len(exprs[0].Values) == 1 && exprs[0].Values[0] == node
}

// makeLocalPathDir makes a local-path volume's directory, open to every
// user (0777) as Kubernetes' local-path provisioner makes it, so that a
// pod running as a user of its own (redis, postgres) can write there. One
// that is there already is left as it is.
func makeLocalPathDir(dir string) error {
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return err
	}
	return os.Chmod(dir, 0o777) // past the umask
}
