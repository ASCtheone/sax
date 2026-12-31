package controller

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/tools/record"
)

// The controllers' names in their events (source.component and
// reportingController), as Kubernetes' are.
const (
	componentScheduler     = "default-scheduler"
	componentReplicaSet    = "replicaset-controller"
	componentDeployment    = "deployment-controller"
	componentStatefulSet   = "statefulset-controller"
	componentDaemonSet     = "daemonset-controller"
	componentJob           = "job-controller"
	componentNodeLifecycle = "node-controller"
)

// Upstream's event reasons the controllers use.
const (
	reasonSuccessfulCreate  = "SuccessfulCreate"
	reasonSuccessfulDelete  = "SuccessfulDelete"
	reasonFailedCreate      = "FailedCreate"
	reasonFailedDelete      = "FailedDelete"
	reasonScalingReplicaSet = "ScalingReplicaSet"
	reasonScheduled         = "Scheduled"
	reasonFailedScheduling  = "FailedScheduling"
	reasonCompleted         = "Completed"
	reasonRegisteredNode    = "RegisteredNode"
	reasonNodeNotReady      = "NodeNotReady"
)

// Recorders gives each controller its event recorder, by component name.
type Recorders func(component string) record.EventRecorder

// discard is a recorder that drops every event: a controller's until
// runControllers gives it one.
var discard record.EventRecorder = &record.FakeRecorder{}

// startRecorders is o.Recorders, or a broadcaster that writes core/v1
// Events through client (aggregated and rate-limited by client-go's
// correlator, never blocking a controller), stopped by the returned func.
func startRecorders(ctx context.Context, client kubernetes.Interface, o Options) (Recorders, func()) {
	if o.Recorders != nil {
		return o.Recorders, func() {}
	}
	b := record.NewBroadcaster(record.WithContext(ctx))
	b.StartRecordingToSink(&typedcorev1.EventSinkImpl{Interface: client.CoreV1().Events("")})
	return func(component string) record.EventRecorder {
		return b.NewRecorder(scheme.Scheme, corev1.EventSource{Component: component})
	}, b.Shutdown
}
