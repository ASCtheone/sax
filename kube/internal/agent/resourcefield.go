package agent

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// resourceField is a downward API resource field of c (of the pod's
// container named by the selector, if it names one), as kubelet gives
// it: its limit, or the node's allocatable where it has none, or its
// request; divided by the divisor and rounded up.
func resourceField(p *corev1.Pod, c *corev1.Container, sel *corev1.ResourceFieldSelector, alloc corev1.ResourceList) (string, error) {
	if sel.ContainerName != "" {
		if c = findContainer(p, sel.ContainerName); c == nil {
			return "", fmt.Errorf("no container %s", sel.ContainerName)
		}
	}
	if c == nil {
		return "", fmt.Errorf("resource field %s: no container", sel.Resource)
	}
	kind, name, ok := strings.Cut(sel.Resource, ".")
	if !ok || (kind != "limits" && kind != "requests") {
		return "", fmt.Errorf("unsupported resource field %s", sel.Resource)
	}
	res := corev1.ResourceName(name)
	q, have := c.Resources.Limits[res]
	if kind == "requests" {
		q, have = c.Resources.Requests[res]
	}
	if !have && kind == "limits" {
		q, have = alloc[res]
	}
	if !have {
		q = resource.Quantity{}
	}
	divisor := sel.Divisor
	if divisor.IsZero() {
		divisor = resource.MustParse("1")
	}
	if res == corev1.ResourceCPU {
		return strconv.FormatInt(int64(math.Ceil(float64(q.MilliValue())/float64(divisor.MilliValue()))), 10), nil
	}
	return strconv.FormatInt(int64(math.Ceil(float64(q.Value())/float64(divisor.Value()))), 10), nil
}

// allocatable is the node's allocatable resources, once its status has
// been made; nil before.
func (a *Agent) allocatable() corev1.ResourceList {
	if r := a.alloc.Load(); r != nil {
		return *r
	}
	return nil
}

// findContainer is p's container or init container name; nil if none.
func findContainer(p *corev1.Pod, name string) *corev1.Container {
	if c := specContainer(p, name, false); c != nil {
		return c
	}
	return specContainer(p, name, true)
}
