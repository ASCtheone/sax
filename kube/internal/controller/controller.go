// Package controller is sax k's controllers, Kubernetes' controller
// manager for the kinds sax k has: Deployments make ReplicaSets and roll
// them, ReplicaSets make Pods, and the garbage collector deletes what
// lost its owners. They run against the API server through client-go
// (informers on its watch, work queues), one leader at a time.
package controller

import (
	"context"
	"fmt"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
)

// maxRetries is how often a key is retried, with backoff, before it is
// dropped until its object next changes.
const maxRetries = 15

// Logf logs a line.
type Logf func(format string, args ...any)

// loop is a controller's work queue and what it does with a key.
type loop struct {
	name string
	q    workqueue.TypedRateLimitingInterface[string]
	sync func(ctx context.Context, key string) error
	logf Logf
}

func newLoop(name string, logf Logf, sync func(context.Context, string) error) *loop {
	return &loop{
		name: name, sync: sync, logf: logf,
		q: workqueue.NewTypedRateLimitingQueueWithConfig(workqueue.DefaultTypedControllerRateLimiter[string](),
			workqueue.TypedRateLimitingQueueConfig[string]{Name: name}),
	}
}

// add queues obj's key.
func (l *loop) add(obj any) {
	if key, err := cache.DeletionHandlingMetaNamespaceKeyFunc(obj); err == nil {
		l.q.Add(key)
	}
}

// run works through the queue with n workers until ctx ends.
func (l *loop) run(ctx context.Context, n int) {
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			for l.next(ctx) {
			}
		})
	}
	<-ctx.Done()
	l.q.ShutDown()
	wg.Wait()
}

func (l *loop) next(ctx context.Context) bool {
	key, quit := l.q.Get()
	if quit {
		return false
	}
	defer l.q.Done(key)
	err := l.sync(ctx, key)
	switch {
	case err == nil:
		l.q.Forget(key)
	case ctx.Err() != nil:
	case l.q.NumRequeues(key) < maxRetries:
		if !apierrors.IsConflict(err) { // a conflict is a stale cache: no news
			l.logf("%s %s: %v (retrying)", l.name, key, err)
		}
		l.q.AddRateLimited(key)
	default:
		l.logf("%s %s: %v (giving up until it changes)", l.name, key, err)
		l.q.Forget(key)
	}
	return true
}

// object is what a tombstone holds, or obj itself.
func object(obj any) metav1.Object {
	if t, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		obj = t.Obj
	}
	m, _ := obj.(metav1.Object)
	return m
}

// ownerRef is a controller reference to owner, of kind gvk.
func ownerRef(owner metav1.Object, gvk schema.GroupVersionKind) metav1.OwnerReference {
	yes := true
	return metav1.OwnerReference{APIVersion: gvk.GroupVersion().String(), Kind: gvk.Kind, Name: owner.GetName(),
		UID: owner.GetUID(), Controller: &yes, BlockOwnerDeletion: &yes}
}

// expectations is what a controller has asked for and not yet seen in its
// informer, per owner key: until then, it doesn't act on the owner again
// (and so doesn't create twice). They lapse after expectationsTTL, in case
// an event is lost.
type expectations struct {
	mu  sync.Mutex
	now func() time.Time
	m   map[string]*expected
}

type expected struct {
	adds, dels int
	at         time.Time
}

const expectationsTTL = 5 * time.Minute

func newExpectations(now func() time.Time) *expectations {
	return &expectations{now: now, m: map[string]*expected{}}
}

// expect records adds creations and dels deletions asked for key.
func (e *expectations) expect(key string, adds, dels int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.m[key] = &expected{adds: adds, dels: dels, at: e.now()}
}

// observed lowers key's expected creations or deletions by one (also for
// one asked for that failed).
func (e *expectations) observed(key string, add bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if x := e.m[key]; x != nil {
		if add {
			x.adds--
		} else {
			x.dels--
		}
	}
}

// satisfied is whether key has nothing outstanding.
func (e *expectations) satisfied(key string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	x := e.m[key]
	if x == nil || (x.adds <= 0 && x.dels <= 0) || e.now().Sub(x.at) > expectationsTTL {
		delete(e.m, key)
		return true
	}
	return false
}

func (e *expectations) forget(key string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.m, key)
}

// errStale is a cache that is behind what this controller wrote.
var errStale = fmt.Errorf("the cache is behind; waiting")
