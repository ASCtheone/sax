package apiserver

import (
	"context"
	"fmt"
	"strings"

	certificatesv1 "k8s.io/api/certificates/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
)

// nodeRestrictionDomain is the label prefix only the cluster's admins
// set on nodes, as Kubernetes': a node can't move itself into a
// workload's isolation by labelling itself.
const nodeRestrictionDomain = "node-restriction.kubernetes.io"

// nodeRestriction is Kubernetes' NodeRestriction admission: a node writes
// only its own Node, the status of its own pods and its own lease, may
// delete only its own pods, never changes its restricted labels or its
// hostname label, and creates no pods (sax k has no mirror pods).
type nodeRestriction struct{}

func (nodeRestriction) Mutate(context.Context, AdmissionRequest) (runtime.Object, error) {
	return nil, nil
}

func (nodeRestriction) Validate(_ context.Context, req AdmissionRequest) error {
	node, ok := nodeOf(req.User)
	if !ok || req.Operation == OpConnect {
		return nil
	}
	switch gr := req.Resource.GroupResource(); {
	case gr.Group == "" && gr.Resource == "nodes":
		return nodeWrite(node, req)
	case gr.Group == "" && gr.Resource == "pods":
		return podWrite(node, req)
	case gr.Group == certificatesv1.GroupName && gr.Resource == "podcertificaterequests":
		if r, ok := req.Object.(*certificatesv1.PodCertificateRequest); ok && req.Operation == OpCreate && string(r.Spec.NodeName) != node {
			return fmt.Errorf("node %q may only ask for certificates of its own pods", node)
		}
	case gr.Group == coordinationv1.GroupName && gr.Resource == "leases":
		if req.Namespace != corev1.NamespaceNodeLease || req.Name != node {
			return fmt.Errorf("node %q may only write its own lease", node)
		}
	}
	return nil
}

func nodeWrite(node string, req AdmissionRequest) error {
	if req.Name != node {
		return fmt.Errorf("node %q may not modify node %q", node, req.Name)
	}
	if req.Subresource != "" || req.Object == nil {
		return nil
	}
	labels := labelsOf(req.Object)
	if req.Operation == OpCreate {
		for k := range labels {
			if restrictedLabel(k) {
				return fmt.Errorf("node %q may not set label %s", node, k)
			}
		}
		return nil
	}
	old := labelsOf(req.OldObject)
	for _, k := range keysOf(labels, old) {
		if restrictedLabel(k) && labels[k] != old[k] {
			return fmt.Errorf("node %q may not change label %s", node, k)
		}
	}
	if v, had := old[corev1.LabelHostname]; had && labels[corev1.LabelHostname] != v {
		return fmt.Errorf("node %q may not change label %s", node, corev1.LabelHostname)
	}
	return nil
}

func podWrite(node string, req AdmissionRequest) error {
	switch req.Operation {
	case OpCreate:
		return fmt.Errorf("node %q may not create pods (sax k has no mirror pods)", node)
	case OpUpdate:
		if req.Subresource != "status" {
			return fmt.Errorf("node %q may only update pods' status", node)
		}
	}
	if p, ok := req.OldObject.(*corev1.Pod); !ok || p.Spec.NodeName != node {
		return fmt.Errorf("node %q may only write its own pods (pod %s/%s)", node, req.Namespace, req.Name)
	}
	return nil
}

// restrictedLabel is whether k's prefix is node-restriction.kubernetes.io
// or a subdomain of it.
func restrictedLabel(k string) bool {
	domain, _, ok := strings.Cut(k, "/")
	return ok && (domain == nodeRestrictionDomain || strings.HasSuffix(domain, "."+nodeRestrictionDomain))
}

func labelsOf(obj runtime.Object) map[string]string {
	if obj == nil {
		return nil
	}
	m, err := meta.Accessor(obj)
	if err != nil {
		return nil
	}
	return m.GetLabels()
}

// keysOf is the keys of a and b.
func keysOf(a, b map[string]string) []string {
	out := make([]string, 0, len(a)+len(b))
	for k := range a {
		out = append(out, k)
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, k)
		}
	}
	return out
}
