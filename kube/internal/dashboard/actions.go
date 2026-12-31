package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// The only changes the dashboard makes: scale, rollout restart, delete.

// maxReplicas keeps a slip of the + button (or a typo) sane.
const maxReplicas = 1000

// restartedAt is the annotation kubectl rollout restart sets.
const restartedAt = "kubectl.kubernetes.io/restartedAt"

type scaleReq struct {
	Ref      Ref   `json:"ref"`
	Replicas int32 `json:"replicas"`
}

type okResp struct {
	OK bool `json:"ok"`
}

func (s *Server) scale(w http.ResponseWriter, r *http.Request) {
	var req scaleReq
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if err := req.Ref.check(); err != nil {
		writeErr(w, err)
		return
	}
	if req.Replicas < 0 || req.Replicas > maxReplicas {
		writeErr(w, badf("replicas must be 0 to %d", maxReplicas))
		return
	}
	patch, _ := json.Marshal(map[string]any{"spec": map[string]any{"replicas": req.Replicas}})
	if err := s.patch(r.Context(), req.Ref, patch, gvrDeployments.Resource, gvrStatefulSets.Resource); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, okResp{OK: true})
}

type refReq struct {
	Ref Ref `json:"ref"`
}

func (s *Server) restart(w http.ResponseWriter, r *http.Request) {
	var req refReq
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if err := req.Ref.check(); err != nil {
		writeErr(w, err)
		return
	}
	patch, _ := json.Marshal(map[string]any{"spec": map[string]any{"template": map[string]any{
		"metadata": map[string]any{"annotations": map[string]string{restartedAt: s.now().UTC().Format(time.RFC3339)}}}}})
	if err := s.patch(r.Context(), req.Ref, patch, gvrDeployments.Resource, gvrStatefulSets.Resource, gvrDaemonSets.Resource); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, okResp{OK: true})
}

// patch merge-patches an apps/v1 workload of one of the kinds allowed.
func (s *Server) patch(ctx context.Context, ref Ref, patch []byte, allowed ...string) error {
	ok := ref.Group == "apps" && ref.Version == "v1"
	if ok {
		ok = false
		for _, a := range allowed {
			ok = ok || ref.Resource == a
		}
	}
	if !ok {
		return badf("not for %s.%s", ref.Resource, ref.Group)
	}
	apps, opts := s.c.Kube.AppsV1(), metav1.PatchOptions{}
	var err error
	switch ref.Resource {
	case gvrDeployments.Resource:
		_, err = apps.Deployments(ref.Namespace).Patch(ctx, ref.Name, types.MergePatchType, patch, opts)
	case gvrStatefulSets.Resource:
		_, err = apps.StatefulSets(ref.Namespace).Patch(ctx, ref.Name, types.MergePatchType, patch, opts)
	case gvrDaemonSets.Resource:
		_, err = apps.DaemonSets(ref.Namespace).Patch(ctx, ref.Name, types.MergePatchType, patch, opts)
	default:
		err = fmt.Errorf("unexpected resource %q", ref.Resource)
	}
	return err
}

// deleteObject deletes any object (a pod, most often), in the background
// as kubectl does.
func (s *Server) deleteObject(w http.ResponseWriter, r *http.Request) {
	var req refReq
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if err := req.Ref.check(); err != nil {
		writeErr(w, err)
		return
	}
	bg := metav1.DeletePropagationBackground
	err := s.c.Dynamic.Resource(req.Ref.gvr()).Namespace(req.Ref.Namespace).
		Delete(r.Context(), req.Ref.Name, metav1.DeleteOptions{PropagationPolicy: &bg})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, okResp{OK: true})
}
