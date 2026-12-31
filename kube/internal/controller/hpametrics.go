package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
)

// podMetricsSource is where the autoscaler reads pods' usage: the metrics
// API, or a fake in tests.
type podMetricsSource interface {
	// podUsage is the usage of res by the pods in ns that sel selects,
	// each pod's containers' together, by pod name.
	podUsage(ctx context.Context, ns string, sel labels.Selector, res corev1.ResourceName) (map[string]podUsage, error)
}

// metricsAPI reads the metrics API (metrics.k8s.io) through the client's
// connection, as Kubernetes' autoscaler does.
type metricsAPI struct{ rc rest.Interface }

func newMetricsAPI(client kubernetes.Interface) (podMetricsSource, error) {
	rc := client.Discovery().RESTClient()
	if rc == nil {
		return nil, errors.New("the client has no REST connection for the metrics API")
	}
	return metricsAPI{rc}, nil
}

func (m metricsAPI) podUsage(ctx context.Context, ns string, sel labels.Selector, res corev1.ResourceName) (map[string]podUsage, error) {
	raw, err := m.rc.Get().AbsPath("/apis/metrics.k8s.io/v1beta1/namespaces", ns, "pods").
		Param("labelSelector", sel.String()).DoRaw(ctx)
	if err != nil {
		return nil, fmt.Errorf("unable to fetch metrics from resource metrics API: %w", err)
	}
	var list metricsv1beta1.PodMetricsList
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("decode the pod metrics: %w", err)
	}
	if len(list.Items) == 0 {
		return nil, errors.New("no metrics returned from resource metrics API")
	}
	return usageOf(list.Items, res), nil
}

// usageOf is each pod's containers' usage of res together, in
// thousandths; a pod a container of which lacks res is left out.
func usageOf(items []metricsv1beta1.PodMetrics, res corev1.ResourceName) map[string]podUsage {
	out := map[string]podUsage{}
	for _, pm := range items {
		var sum int64
		complete := len(pm.Containers) > 0
		for _, c := range pm.Containers {
			q, ok := c.Usage[res]
			if !ok {
				complete = false
				break
			}
			sum += q.MilliValue()
		}
		if complete {
			out[pm.Name] = podUsage{value: sum, at: pm.Timestamp.Time, window: pm.Window.Duration}
		}
	}
	return out
}
