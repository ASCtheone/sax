package controller

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/record"
)

// recorded is an event a controller recorded.
type recorded struct {
	component, eventType, reason, message, object string
}

// eventLog collects the controllers' events, by component.
type eventLog struct {
	mu     sync.Mutex
	events []recorded
}

func (l *eventLog) recorders(component string) record.EventRecorder {
	return &logRecorder{log: l, component: component}
}

func (l *eventLog) find(component, reason, message string) (bool, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range l.events {
		if e.component == component && e.reason == reason && strings.Contains(e.message, message) {
			return true, ""
		}
	}
	return false, fmt.Sprintf("%d events: %+v", len(l.events), l.events)
}

type logRecorder struct {
	log       *eventLog
	component string
}

func (r *logRecorder) Event(obj runtime.Object, eventType, reason, message string) {
	name := ""
	if m, err := meta.Accessor(obj); err == nil {
		name = m.GetName()
	}
	r.log.mu.Lock()
	defer r.log.mu.Unlock()
	r.log.events = append(r.log.events, recorded{r.component, eventType, reason, message, name})
}

func (r *logRecorder) Eventf(obj runtime.Object, eventType, reason, format string, args ...any) {
	r.Event(obj, eventType, reason, fmt.Sprintf(format, args...))
}

func (r *logRecorder) AnnotatedEventf(obj runtime.Object, _ map[string]string, eventType, reason, format string, args ...any) {
	r.Eventf(obj, eventType, reason, format, args...)
}

// runRecording starts the controllers, recording their events in a log.
func (c *cluster) runRecording() *eventLog {
	log := &eventLog{}
	c.runWith("one", func(o *Options) { o.Recorders = log.recorders })
	return log
}

func (c *cluster) wantEvent(log *eventLog, component, reason, message string) {
	c.t.Helper()
	c.eventually(component+" "+reason+" "+message, func() (bool, string) { return log.find(component, reason, message) })
}

func TestDeploymentEvents(t *testing.T) {
	c := newCluster(t)
	log := c.runRecording()
	c.kubelet()
	if _, err := c.client.AppsV1().Deployments("default").Create(c.ctx, newDeployment("web", 2, "nginx:1"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("a replica set", func() (bool, string) { return len(c.replicaSets("default")) == 1, "" })
	rs := c.replicaSets("default")[0].Name
	c.wantEvent(log, componentDeployment, reasonScalingReplicaSet, "Scaled up replica set "+rs+" from 0 to 2")
	c.wantEvent(log, componentReplicaSet, reasonSuccessfulCreate, "Created pod: "+rs+"-")
	c.wantEvent(log, componentScheduler, reasonScheduled, "Successfully assigned default/"+rs+"-")
	c.wantEvent(log, componentScheduler, reasonScheduled, " to n1")
	c.wantEvent(log, componentNodeLifecycle, reasonRegisteredNode, "Registered Node n1 in Controller")
	c.change("default", "web", func(d *appsv1.Deployment) { d.Spec.Replicas = ptr(int32(1)) })
	c.wantEvent(log, componentDeployment, reasonScalingReplicaSet, "Scaled down replica set "+rs+" from 2 to 1")
	c.wantEvent(log, componentReplicaSet, reasonSuccessfulDelete, "Deleted pod: "+rs+"-")
}

func TestFailedSchedulingEvent(t *testing.T) {
	c := newCluster(t)
	log := c.runRecording()
	c.node("n1", nil, "1")
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "big"}, Spec: corev1.PodSpec{
		NodeSelector: map[string]string{"disk": "ssd"}, Containers: []corev1.Container{{Name: "c", Image: "nginx"}}}}
	if _, err := c.client.CoreV1().Pods("default").Create(c.ctx, p, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.wantEvent(log, componentScheduler, reasonFailedScheduling, "0/1 nodes are available")
}

func TestWorkloadEvents(t *testing.T) {
	c := newCluster(t)
	log := c.runRecording()
	c.kubelet()
	sel := &metav1.LabelSelector{MatchLabels: map[string]string{"app": "db"}}
	sts := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db"},
		Spec: appsv1.StatefulSetSpec{Replicas: ptr(int32(1)), Selector: sel, Template: template("db", "postgres")}}
	if _, err := c.client.AppsV1().StatefulSets("default").Create(c.ctx, sts, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	ds := &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "agent"},
		Spec: appsv1.DaemonSetSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "agent"}}, Template: template("agent", "busybox")}}
	if _, err := c.client.AppsV1().DaemonSets("default").Create(c.ctx, ds, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "once"}, Spec: batchv1.JobSpec{Template: template("once", "busybox")}}
	job.Spec.Template.Spec.RestartPolicy = corev1.RestartPolicyNever
	if _, err := c.client.BatchV1().Jobs("default").Create(c.ctx, job, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.wantEvent(log, componentStatefulSet, reasonSuccessfulCreate, "create Pod db-0 in StatefulSet db successful")
	c.wantEvent(log, componentDaemonSet, reasonSuccessfulCreate, "Created pod: agent-")
	c.wantEvent(log, componentJob, reasonSuccessfulCreate, "Created pod: once-")
	c.eventually("the job's pod runs", func() (bool, string) {
		pods := c.pods("default", map[string]string{"app": "once"})
		return len(pods) == 1 && pods[0].Status.Phase == corev1.PodRunning, ""
	})
	p := c.pods("default", map[string]string{"app": "once"})[0]
	p.Status.Phase = corev1.PodSucceeded
	if _, err := c.client.CoreV1().Pods("default").UpdateStatus(c.ctx, &p, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.wantEvent(log, componentJob, reasonCompleted, "Job completed")
	if err := c.client.AppsV1().StatefulSets("default").Delete(c.ctx, "db", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestStartRecordersWritesEvents(t *testing.T) {
	client := fake.NewClientset()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec, stop := startRecorders(ctx, client, Options{})
	defer stop()
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "default", UID: "u1"}}
	rec(componentScheduler).Eventf(pod, corev1.EventTypeNormal, reasonScheduled, "Successfully assigned default/p to %s", "n1")
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		l, err := client.CoreV1().Events("default").List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(l.Items) == 1 {
			e := l.Items[0]
			if e.Source.Component != componentScheduler || e.ReportingController != componentScheduler || e.Reason != reasonScheduled ||
				e.InvolvedObject.Kind != "Pod" || e.InvolvedObject.Name != "p" || e.InvolvedObject.UID != "u1" {
				t.Fatalf("event %+v", e)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("no event written")
}

func TestDiscardRecorderDrops(t *testing.T) {
	discard.Event(&corev1.Pod{}, corev1.EventTypeNormal, "Any", "dropped") // must not block or panic
}
