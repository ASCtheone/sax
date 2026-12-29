package controller

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"

	"github.com/asc/sax/kube/internal/apiserver"
	"github.com/asc/sax/kube/internal/store"
)

// cluster is an API server in memory, with a client to it.
type cluster struct {
	t      *testing.T
	client kubernetes.Interface
	ctx    context.Context
	logs   *logs
}

type logs struct {
	mu    sync.Mutex
	lines []string
}

func (l *logs) logf(format string, a ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, a...))
}

func newCluster(t *testing.T) *cluster {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "k.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv := apiserver.New(st, apiserver.Build{Version: "v0.0.0-test"})
	if err := srv.Init(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	l := apiserver.NewPipeListener()
	served := make(chan error, 1)
	go func() { served <- apiserver.Serve(ctx, l, &http.Server{Handler: srv.Handler()}) }()
	client, err := kubernetes.NewForConfig(Config(l.DialContext))
	if err != nil {
		t.Fatal(err)
	}
	c := &cluster{t: t, client: client, ctx: ctx, logs: &logs{}}
	t.Cleanup(func() {
		cancel()
		<-served
		st.Close()
		if t.Failed() {
			for _, line := range c.logs.lines {
				t.Log(line)
			}
		}
	})
	return c
}

// run starts the controllers, with leases fast enough for tests.
func (c *cluster) run(id string) context.CancelFunc {
	ctx, cancel := context.WithCancel(c.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = Run(ctx, c.client, Options{Identity: id, Logf: c.logs.logf,
			LeaseDuration: 2 * time.Second, RenewDeadline: time.Second, RetryPeriod: 100 * time.Millisecond, Workers: 2})
	}()
	stop := func() {
		cancel()
		<-done
	}
	c.t.Cleanup(stop)
	return stop
}

// kubelet marks every pending pod running and ready, as a node would,
// until the test ends.
func (c *cluster) kubelet() {
	ctx, cancel := context.WithCancel(c.ctx)
	c.t.Cleanup(cancel)
	go func() {
		for ctx.Err() == nil {
			pods, err := c.client.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
			if err == nil {
				for i := range pods.Items {
					p := &pods.Items[i]
					if p.Status.Phase != corev1.PodPending {
						continue
					}
					p.Status.Phase = corev1.PodRunning
					p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.Now()}}
					_, _ = c.client.CoreV1().Pods(p.Namespace).UpdateStatus(ctx, p, metav1.UpdateOptions{})
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
}

// eventually waits for cond, failing with what it last said.
func (c *cluster) eventually(what string, cond func() (bool, string)) {
	c.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	last := ""
	for time.Now().Before(deadline) {
		ok, why := cond()
		if ok {
			return
		}
		last = why
		time.Sleep(20 * time.Millisecond)
	}
	c.t.Fatalf("%s: never happened; last %s", what, last)
}

func (c *cluster) pods(ns string, sel map[string]string) []corev1.Pod {
	c.t.Helper()
	l, err := c.client.CoreV1().Pods(ns).List(c.ctx, metav1.ListOptions{LabelSelector: labels.SelectorFromSet(sel).String()})
	if err != nil {
		c.t.Fatal(err)
	}
	return l.Items
}

func (c *cluster) replicaSets(ns string) []appsv1.ReplicaSet {
	c.t.Helper()
	l, err := c.client.AppsV1().ReplicaSets(ns).List(c.ctx, metav1.ListOptions{})
	if err != nil {
		c.t.Fatal(err)
	}
	return l.Items
}

func (c *cluster) deployment(ns, name string) *appsv1.Deployment {
	c.t.Helper()
	d, err := c.client.AppsV1().Deployments(ns).Get(c.ctx, name, metav1.GetOptions{})
	if err != nil {
		c.t.Fatal(err)
	}
	return d
}

func ptr[T any](v T) *T { return &v }

// change updates a deployment with edit, retrying on conflicts.
func (c *cluster) change(ns, name string, edit func(*appsv1.Deployment)) {
	c.t.Helper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		d := c.deployment(ns, name)
		edit(d)
		_, err := c.client.AppsV1().Deployments(ns).Update(c.ctx, d, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		c.t.Fatal(err)
	}
}

func template(app, image string) corev1.PodTemplateSpec {
	return corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": app}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: image}}},
	}
}

func newDeployment(name string, replicas int32, image string) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: appsv1.DeploymentSpec{Replicas: &replicas, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}},
			Template: template(name, image)},
	}
}
