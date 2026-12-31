package controller

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	batchlisters "k8s.io/client-go/listers/batch/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/record"

	"github.com/asc/sax/kube/internal/apiserver"
)

var jobKind = batchv1.SchemeGroupVersion.WithKind("Job")

// A failed pod's replacement waits backoffBase, doubled for each failure
// after the first, up to backoffMax: Kubernetes' pod failure backoff.
// (Variables: tests shorten them.)
var (
	backoffBase = 10 * time.Second
	backoffMax  = 6 * time.Minute
)

// indexEnv is an Indexed Job's pod's index, in its containers.
const indexEnv = "JOB_COMPLETION_INDEX"

// jobs runs each Job's pods to completion, as kube-controller-manager's
// Job controller does, counting the pods that exist (its tracking before
// pod finalizers): a finished Job's status no longer changes.
type jobs struct {
	client kubernetes.Interface
	jobs   batchlisters.JobLister
	pods   corelisters.PodLister
	exp    *expectations
	now    func() time.Time
	logf   Logf
	events record.EventRecorder
	*loop
}

func newJobs(client kubernetes.Interface, f informers.SharedInformerFactory, now func() time.Time, logf Logf) (*jobs, error) {
	c := &jobs{client: client, jobs: f.Batch().V1().Jobs().Lister(), pods: f.Core().V1().Pods().Lister(),
		exp: newExpectations(now), now: now, logf: logf, events: discard}
	c.loop = newLoop("job", logf, c.sync)
	if _, err := f.Batch().V1().Jobs().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    c.add,
		UpdateFunc: func(_, obj any) { c.add(obj) },
		DeleteFunc: func(obj any) { c.exp.forget(key(object(obj))) },
	}); err != nil {
		return nil, err
	}
	_, err := f.Core().V1().Pods().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { c.podChanged(obj, true, false) },
		UpdateFunc: func(_, obj any) { c.podChanged(obj, false, false) },
		DeleteFunc: func(obj any) { c.podChanged(obj, false, true) },
	})
	return c, err
}

func (c *jobs) podChanged(obj any, added, deleted bool) {
	p := object(obj)
	if p == nil {
		return
	}
	ref := metav1.GetControllerOfNoCopy(p)
	if ref == nil || ref.Kind != jobKind.Kind || ref.APIVersion != jobKind.GroupVersion().String() {
		return
	}
	k := p.GetNamespace() + "/" + ref.Name
	if added || deleted {
		c.exp.observed(k, added)
	}
	c.q.Add(k)
}

// jobPods are a Job's pods, by what they are doing.
type jobPods struct {
	active, succeeded, failed, terminating []*corev1.Pod
	restarts                               int32 // of active pods' containers, with OnFailure
}

func sortPods(pods []*corev1.Pod) jobPods {
	var jp jobPods
	for _, p := range pods {
		switch {
		case p.Status.Phase == corev1.PodSucceeded:
			jp.succeeded = append(jp.succeeded, p)
		case p.Status.Phase == corev1.PodFailed:
			jp.failed = append(jp.failed, p)
		case p.DeletionTimestamp != nil:
			jp.terminating = append(jp.terminating, p)
		default:
			jp.active = append(jp.active, p)
			if p.Spec.RestartPolicy == corev1.RestartPolicyOnFailure {
				for _, cs := range p.Status.ContainerStatuses {
					jp.restarts += cs.RestartCount
				}
			}
		}
	}
	return jp
}

func (c *jobs) sync(ctx context.Context, k string) error {
	ns, name, err := cache.SplitMetaNamespaceKey(k)
	if err != nil {
		return nil
	}
	j, err := c.jobs.Jobs(ns).Get(name)
	if apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	sel, err := metav1.LabelSelectorAsSelector(j.Spec.Selector)
	if err != nil || sel.Empty() {
		return nil
	}
	all, err := c.pods.Pods(ns).List(labels.Everything())
	if err != nil {
		return err
	}
	mine, claimErr := claim(ctx, j, jobKind, sel, all, func(ctx context.Context, name string, pt types.PatchType, data []byte, o metav1.PatchOptions, sub ...string) (metav1.Object, error) {
		return c.client.CoreV1().Pods(ns).Patch(ctx, name, pt, data, o, sub...)
	}, func(ctx context.Context) (metav1.Object, error) {
		return c.client.BatchV1().Jobs(ns).Get(ctx, name, metav1.GetOptions{})
	})
	jp := sortPods(mine)
	if _, done := apiserver.JobFinished(j); done {
		if err := c.deletePods(ctx, k, j, jp.active); err != nil {
			return err
		}
		return c.expire(ctx, j)
	}
	st := j.Status.DeepCopy()
	now := metav1.NewTime(c.now())
	suspended := j.Spec.Suspend != nil && *j.Spec.Suspend
	setJobCondition(st, batchv1.JobSuspended, suspended, "JobSuspended", "Job suspended", now)
	if !suspended && st.StartTime == nil {
		st.StartTime = &now
	}
	failures := int32(len(jp.failed)) + jp.restarts
	finish, reason, msg := c.finished(j, st, jp, failures)
	var podErr error
	switch {
	case finish != "":
		podErr = c.deletePods(ctx, k, j, jp.active)
		jp.active = nil
	case suspended:
		podErr = c.deletePods(ctx, k, j, jp.active)
		jp.active = nil
	case c.exp.satisfied(k) && j.DeletionTimestamp == nil:
		var wait time.Duration
		wait, podErr = c.manage(ctx, k, j, jp, len(jp.failed))
		if wait > 0 {
			c.q.AddAfter(k, wait)
		}
	}
	st.Active, st.Succeeded, st.Failed = int32(len(jp.active)), int32(len(jp.succeeded)), int32(len(jp.failed))
	terminating := int32(len(jp.terminating))
	st.Terminating = &terminating
	ready := int32(0)
	for _, p := range jp.active {
		if _, ok := readySince(p); ok {
			ready++
		}
	}
	st.Ready = &ready
	if isIndexed(j) {
		st.CompletedIndexes = formatIndexes(succeededIndexes(jp.succeeded, *j.Spec.Completions))
	}
	switch finish {
	case batchv1.JobComplete:
		setJobCondition(st, batchv1.JobSuccessCriteriaMet, true, reason, msg, now)
		setJobCondition(st, batchv1.JobComplete, true, reason, msg, now)
		st.CompletionTime = &now
		c.logf("job %s: complete", k)
		c.events.Event(j, corev1.EventTypeNormal, reasonCompleted, "Job completed")
	case batchv1.JobFailed:
		setJobCondition(st, batchv1.JobFailureTarget, true, reason, msg, now)
		setJobCondition(st, batchv1.JobFailed, true, reason, msg, now)
		c.logf("job %s: failed: %s", k, msg)
		c.events.Event(j, corev1.EventTypeWarning, reason, msg)
	}
	if ads := j.Spec.ActiveDeadlineSeconds; finish == "" && ads != nil && st.StartTime != nil {
		c.q.AddAfter(k, st.StartTime.Add(time.Duration(*ads)*time.Second).Sub(c.now())+time.Second)
	}
	if !apiequality.Semantic.DeepEqual(st, &j.Status) {
		upd := j.DeepCopy()
		upd.Status = *st
		if _, err := c.client.BatchV1().Jobs(ns).UpdateStatus(ctx, upd, metav1.UpdateOptions{}); err != nil {
			return err
		}
	}
	if podErr != nil {
		return podErr
	}
	return claimErr
}

// finished is whether the Job is now done: Complete or Failed, and why.
func (c *jobs) finished(j *batchv1.Job, st *batchv1.JobStatus, jp jobPods, failures int32) (batchv1.JobConditionType, string, string) {
	if j.Spec.BackoffLimit != nil && failures > *j.Spec.BackoffLimit {
		return batchv1.JobFailed, batchv1.JobReasonBackoffLimitExceeded, "Job has reached the specified backoff limit"
	}
	if ads := j.Spec.ActiveDeadlineSeconds; ads != nil && st.StartTime != nil && !c.now().Before(st.StartTime.Add(time.Duration(*ads)*time.Second)) {
		return batchv1.JobFailed, batchv1.JobReasonDeadlineExceeded, "Job was active longer than specified deadline"
	}
	done := false
	switch {
	case isIndexed(j):
		done = int32(len(succeededIndexes(jp.succeeded, *j.Spec.Completions))) >= *j.Spec.Completions
	case j.Spec.Completions != nil:
		done = int32(len(jp.succeeded)) >= *j.Spec.Completions
	default: // a work queue: one success, and the rest have stopped
		done = len(jp.succeeded) > 0 && len(jp.active) == 0
	}
	if done {
		return batchv1.JobComplete, batchv1.JobReasonCompletionsReached, "Reached expected number of succeeded pods"
	}
	return "", "", ""
}

// manage creates the pods the Job is missing, after the failure backoff,
// and deletes those over its parallelism; wait is when to look again.
func (c *jobs) manage(ctx context.Context, k string, j *batchv1.Job, jp jobPods, failed int) (time.Duration, error) {
	parallelism := int(*j.Spec.Parallelism)
	var toCreate []int // indexes, or -1 for a non-indexed pod
	switch {
	case isIndexed(j):
		taken := succeededIndexes(jp.succeeded, *j.Spec.Completions)
		for _, p := range jp.active {
			if i, ok := podIndex(p); ok {
				taken[i] = true
			}
		}
		for i := 0; i < int(*j.Spec.Completions) && len(jp.active)+len(toCreate) < parallelism; i++ {
			if !taken[i] {
				toCreate = append(toCreate, i)
			}
		}
	case j.Spec.Completions != nil:
		for n := min(parallelism, int(*j.Spec.Completions)-len(jp.succeeded)) - len(jp.active); n > 0; n-- {
			toCreate = append(toCreate, -1)
		}
	case len(jp.succeeded) == 0:
		for n := parallelism - len(jp.active); n > 0; n-- {
			toCreate = append(toCreate, -1)
		}
	}
	if extra := len(jp.active) - parallelism; extra > 0 {
		slices.SortStableFunc(jp.active, podRank)
		return 0, c.deletePods(ctx, k, j, jp.active[:extra])
	}
	if len(toCreate) == 0 {
		return 0, nil
	}
	if wait := c.backoff(jp.failed, failed); wait > 0 {
		return wait, nil
	}
	toCreate = toCreate[:min(len(toCreate), burst)]
	c.exp.expect(k, len(toCreate), 0)
	for n, i := range toCreate {
		p, err := c.client.CoreV1().Pods(j.Namespace).Create(ctx, jobPod(j, i), metav1.CreateOptions{})
		if err != nil {
			for range len(toCreate) - n {
				c.exp.observed(k, true)
			}
			c.events.Eventf(j, corev1.EventTypeWarning, reasonFailedCreate, "Error creating: %v", err)
			return 0, fmt.Errorf("create a pod: %w", err)
		}
		c.events.Eventf(j, corev1.EventTypeNormal, reasonSuccessfulCreate, "Created pod: %s", p.Name)
	}
	return 0, nil
}

// backoff is how long a replacement for failed pods still waits.
func (c *jobs) backoff(failedPods []*corev1.Pod, failed int) time.Duration {
	if failed == 0 {
		return 0
	}
	var last time.Time
	for _, p := range failedPods {
		if t := finishedAt(p); t.After(last) {
			last = t
		}
	}
	delay := backoffBase
	for i := 1; i < failed && delay < backoffMax; i++ {
		delay *= 2
	}
	return last.Add(min(delay, backoffMax)).Sub(c.now())
}

// finishedAt is when a pod's last container ended, else its creation.
func finishedAt(p *corev1.Pod) time.Time {
	t := p.CreationTimestamp.Time
	for _, cs := range p.Status.ContainerStatuses {
		if term := cs.State.Terminated; term != nil && term.FinishedAt.After(t) {
			t = term.FinishedAt.Time
		}
	}
	return t
}

func (c *jobs) deletePods(ctx context.Context, k string, j *batchv1.Job, pods []*corev1.Pod) error {
	if len(pods) == 0 {
		return nil
	}
	c.exp.expect(k, 0, len(pods))
	var errs []error
	for _, p := range pods {
		uid := p.UID
		if err := c.client.CoreV1().Pods(j.Namespace).Delete(ctx, p.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil {
			c.exp.observed(k, false)
			if !apierrors.IsNotFound(err) {
				errs = append(errs, err)
			}
			continue
		}
		c.events.Eventf(j, corev1.EventTypeNormal, reasonSuccessfulDelete, "Deleted pod: %s", p.Name)
	}
	if len(errs) > 0 {
		return fmt.Errorf("delete pods: %v", errs)
	}
	return nil
}

// expire deletes a finished Job once its ttlSecondsAfterFinished is up,
// as Kubernetes' TTL-after-finished controller does.
func (c *jobs) expire(ctx context.Context, j *batchv1.Job) error {
	if j.Spec.TTLSecondsAfterFinished == nil || j.DeletionTimestamp != nil {
		return nil
	}
	var at time.Time
	for _, cond := range j.Status.Conditions {
		if (cond.Type == batchv1.JobComplete || cond.Type == batchv1.JobFailed) && cond.Status == corev1.ConditionTrue {
			at = cond.LastTransitionTime.Add(time.Duration(*j.Spec.TTLSecondsAfterFinished) * time.Second)
		}
	}
	if wait := at.Sub(c.now()); wait > 0 {
		c.q.AddAfter(key(j), wait)
		return nil
	}
	bg, uid := metav1.DeletePropagationBackground, j.UID
	err := c.client.BatchV1().Jobs(j.Namespace).Delete(ctx, j.Name, metav1.DeleteOptions{PropagationPolicy: &bg, Preconditions: &metav1.Preconditions{UID: &uid}})
	if err == nil {
		c.logf("job %s: deleted, %ds after it finished", key(j), *j.Spec.TTLSecondsAfterFinished)
	}
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func isIndexed(j *batchv1.Job) bool {
	return j.Spec.CompletionMode != nil && *j.Spec.CompletionMode == batchv1.IndexedCompletion && j.Spec.Completions != nil
}

// jobPod is a new pod from the Job's template; index is its completion
// index, or -1.
func jobPod(j *batchv1.Job, index int) *corev1.Pod {
	t := j.Spec.Template.DeepCopy()
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{GenerateName: j.Name + "-", Namespace: j.Namespace, Labels: t.Labels,
			Annotations: t.Annotations, OwnerReferences: []metav1.OwnerReference{ownerRef(j, jobKind)}},
		Spec: t.Spec,
	}
	if index < 0 {
		return p
	}
	i := strconv.Itoa(index)
	p.GenerateName = j.Name + "-" + i + "-"
	if p.Annotations == nil {
		p.Annotations = map[string]string{}
	}
	if p.Labels == nil {
		p.Labels = map[string]string{}
	}
	p.Annotations[batchv1.JobCompletionIndexAnnotation] = i
	p.Labels[batchv1.JobCompletionIndexAnnotation] = i
	if p.Spec.Hostname == "" {
		p.Spec.Hostname = j.Name + "-" + i
	}
	for _, cs := range [][]corev1.Container{p.Spec.InitContainers, p.Spec.Containers} {
		for n := range cs {
			cs[n].Env = append(cs[n].Env, corev1.EnvVar{Name: indexEnv, Value: i})
		}
	}
	return p
}

func podIndex(p *corev1.Pod) (int, bool) {
	i, err := strconv.Atoi(p.Annotations[batchv1.JobCompletionIndexAnnotation])
	return i, err == nil && i >= 0
}

func succeededIndexes(pods []*corev1.Pod, completions int32) map[int]bool {
	out := map[int]bool{}
	for _, p := range pods {
		if i, ok := podIndex(p); ok && i < int(completions) {
			out[i] = true
		}
	}
	return out
}

// formatIndexes is Kubernetes' completedIndexes: "1,3-5,7".
func formatIndexes(set map[int]bool) string {
	idx := make([]int, 0, len(set))
	for i := range set {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	var parts []string
	for n := 0; n < len(idx); {
		m := n
		for m+1 < len(idx) && idx[m+1] == idx[m]+1 {
			m++
		}
		if m == n {
			parts = append(parts, strconv.Itoa(idx[n]))
		} else {
			parts = append(parts, fmt.Sprintf("%d-%d", idx[n], idx[m]))
		}
		n = m + 1
	}
	return strings.Join(parts, ",")
}

// setJobCondition sets a condition of type t to on, keeping its transition
// time when it doesn't change; off drops a condition that isn't there.
func setJobCondition(st *batchv1.JobStatus, t batchv1.JobConditionType, on bool, reason, msg string, now metav1.Time) {
	status := corev1.ConditionFalse
	if on {
		status = corev1.ConditionTrue
	}
	for i := range st.Conditions {
		c := &st.Conditions[i]
		if c.Type != t {
			continue
		}
		if c.Status != status {
			c.Status, c.LastTransitionTime = status, now
			if on {
				c.Reason, c.Message = reason, msg
			} else {
				c.Reason, c.Message = "JobResumed", "Job resumed"
			}
			c.LastProbeTime = now
		}
		return
	}
	if on {
		st.Conditions = append(st.Conditions, batchv1.JobCondition{Type: t, Status: status, Reason: reason, Message: msg,
			LastProbeTime: now, LastTransitionTime: now})
	}
}
