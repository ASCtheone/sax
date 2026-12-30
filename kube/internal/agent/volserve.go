package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"syscall"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The volume archive endpoints, which the API server's
// /sax/v1/volumes/{pv}/... proxies to the volume's node.
const (
	volumeExportPath = "/volumes/{pv}/export"
	volumeImportPath = "/volumes/{pv}/import"
)

// volumeDir is the directory of a persistent volume on this node: a
// hostPath or local volume whose node affinity is this node alone.
func (a *Agent) volumeDir(ctx context.Context, name string) (*corev1.PersistentVolume, string, int, error) {
	pv, err := a.client.CoreV1().PersistentVolumes().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, "", http.StatusNotFound, fmt.Errorf("no persistent volume %s", name)
	}
	if err != nil {
		return nil, "", http.StatusBadGateway, err
	}
	var dir string
	switch {
	case pv.Spec.HostPath != nil:
		dir = pv.Spec.HostPath.Path
	case pv.Spec.Local != nil:
		dir = pv.Spec.Local.Path
	default:
		return nil, "", http.StatusBadRequest, fmt.Errorf("volume %s is not a directory on a node (hostPath or local)", name)
	}
	if !onlyOn(pv, a.opts.NodeName) {
		return nil, "", http.StatusBadRequest, fmt.Errorf("volume %s is not on node %s alone", name, a.opts.NodeName)
	}
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return nil, "", http.StatusBadRequest, fmt.Errorf("volume %s: %q is not a clean absolute path", name, dir)
	}
	st, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, "", http.StatusConflict, fmt.Errorf("volume %s: %s is not there yet: a pod that uses it makes it", name, dir)
	case err != nil:
		return nil, "", http.StatusInternalServerError, err
	case !st.IsDir():
		return nil, "", http.StatusConflict, fmt.Errorf("volume %s: %s is not a directory", name, dir)
	}
	return pv, dir, 0, nil
}

// serveVolumeExport streams a volume's archive (?compress=gzip).
func (a *Agent) serveVolumeExport(w http.ResponseWriter, r *http.Request) {
	_, dir, code, err := a.volumeDir(r.Context(), r.PathValue("pv"))
	if err != nil {
		http.Error(w, err.Error(), code)
		return
	}
	gz := r.URL.Query().Get("compress") == "gzip"
	w.Header().Set("Content-Type", "application/x-tar")
	if gz {
		w.Header().Set("Content-Type", "application/gzip")
	}
	// the status is sent by then: a failure cuts the archive short, which
	// the client's check refuses
	if n, err := writeArchive(dir, w, gz); err != nil {
		a.logf("volume %s: backup broke off after %d entries: %v", r.PathValue("pv"), n, err)
		if c, _, herr := http.NewResponseController(w).Hijack(); herr == nil {
			c.Close() // no clean end for the client to take as whole
		}
	}
}

// serveVolumeImport fills a volume from an archive: one with files only
// with ?replace=1, and none that a pod on this node uses.
func (a *Agent) serveVolumeImport(w http.ResponseWriter, r *http.Request) {
	pv, dir, code, err := a.volumeDir(r.Context(), r.PathValue("pv"))
	if err != nil {
		http.Error(w, err.Error(), code)
		return
	}
	if a.pods == nil {
		http.Error(w, "the agent hasn't listed its pods yet", http.StatusServiceUnavailable)
		return
	}
	if pod := a.volumeUser(pv); pod != "" {
		http.Error(w, fmt.Sprintf("volume %s is in use by pod %s: stop it first (scale its workload to 0)", pv.Name, pod), http.StatusConflict)
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if len(entries) > 0 && r.URL.Query().Get("replace") != "1" {
		http.Error(w, fmt.Sprintf("volume %s has files: restore with --replace to replace them", pv.Name), http.StatusConflict)
		return
	}
	rep, err := restoreInto(r.Body, dir)
	if err != nil {
		a.logf("volume %s: restore: %v", pv.Name, err)
		http.Error(w, "restore: "+err.Error(), http.StatusBadRequest)
		return
	}
	a.logf("volume %s: restored %d entries", pv.Name, rep.Entries)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rep)
}

// volumeUser is a pod on this node, not finished, that mounts pv's claim
// ("" if none).
func (a *Agent) volumeUser(pv *corev1.PersistentVolume) string {
	if pv.Spec.ClaimRef == nil {
		return ""
	}
	pods, _ := a.pods.List(labelsEverything())
	for _, pod := range pods {
		if pod.Namespace != pv.Spec.ClaimRef.Namespace || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		for _, v := range pod.Spec.Volumes {
			if c := v.PersistentVolumeClaim; c != nil && c.ClaimName == pv.Spec.ClaimRef.Name {
				return pod.Namespace + "/" + pod.Name
			}
		}
	}
	return ""
}

// restoreInto extracts the archive next to dir first, then, once it is
// whole, swaps dir's contents for it: a broken archive leaves dir as it
// was. dir itself stays (a pod mounts the directory, not its path).
func restoreInto(body io.Reader, dir string) (restoreReport, error) {
	stage, err := os.MkdirTemp(filepath.Dir(dir), "."+filepath.Base(dir)+".restore-")
	if err != nil {
		return restoreReport{}, err
	}
	defer os.RemoveAll(stage)
	rep, err := extractArchive(body, stage)
	if err != nil {
		return rep, err
	}
	old, err := os.ReadDir(dir)
	if err != nil {
		return rep, err
	}
	for _, e := range old {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return rep, err
		}
	}
	news, err := os.ReadDir(stage)
	if err != nil {
		return rep, err
	}
	for _, e := range news {
		if err := os.Rename(filepath.Join(stage, e.Name()), filepath.Join(dir, e.Name())); err != nil {
			return rep, err
		}
	}
	// the root's own mode, owner and time
	if st, err := os.Stat(stage); err == nil {
		_ = os.Chmod(dir, st.Mode().Perm()|st.Mode()&(fs.ModeSetgid|fs.ModeSticky))
		if sys, ok := st.Sys().(*syscall.Stat_t); ok {
			_ = os.Lchown(dir, int(sys.Uid), int(sys.Gid))
		}
		_ = os.Chtimes(dir, st.ModTime(), st.ModTime())
	}
	return rep, nil
}
