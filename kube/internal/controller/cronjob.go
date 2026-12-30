package controller

import (
	"context"
	"fmt"
	"sort"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	batchlisters "k8s.io/client-go/listers/batch/v1"
	"k8s.io/client-go/tools/cache"

	"github.com/asc/sax/kube/internal/apiserver"
)

var cronJobKind = batchv1.SchemeGroupVersion.WithKind("CronJob")

// maxMissed is how many missed runs a CronJob looks back over: more, and
// it starts the latest only, as Kubernetes does (with a warning).
const maxMissed = 100

// cronJobs starts each CronJob's Jobs on its schedule, as
// kube-controller-manager's CronJob controller does.
type cronJobs struct {
	client kubernetes.Interface
	cron   batchlisters.CronJobLister
	jobs   batchlisters.JobLister
	now    func() time.Time
	logf   Logf
	*loop
}

func newCronJobs(client kubernetes.Interface, f informers.SharedInformerFactory, now func() time.Time, logf Logf) (*cronJobs, error) {
	c := &cronJobs{client: client, cron: f.Batch().V1().CronJobs().Lister(), jobs: f.Batch().V1().Jobs().Lister(), now: now, logf: logf}
	c.loop = newLoop("cronjob", logf, c.sync)
	if _, err := f.Batch().V1().CronJobs().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    c.add,
		UpdateFunc: func(_, obj any) { c.add(obj) },
	}); err != nil {
		return nil, err
	}
	jobChanged := func(obj any) {
		if m := object(obj); m != nil {
			if ref := metav1.GetControllerOfNoCopy(m); ref != nil && ref.Kind == cronJobKind.Kind && ref.APIVersion == cronJobKind.GroupVersion().String() {
				c.q.Add(m.GetNamespace() + "/" + ref.Name)
			}
		}
	}
	_, err := f.Batch().V1().Jobs().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: jobChanged, UpdateFunc: func(_, obj any) { jobChanged(obj) }, DeleteFunc: jobChanged,
	})
	return c, err
}

func (c *cronJobs) sync(ctx context.Context, k string) error {
	ns, name, err := cache.SplitMetaNamespaceKey(k)
	if err != nil {
		return nil
	}
	cj, err := c.cron.CronJobs(ns).Get(name)
	if apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	all, err := c.jobs.Jobs(ns).List(labels.Everything())
	if err != nil {
		return err
	}
	var running, finished []*batchv1.Job
	for _, j := range all {
		if ref := metav1.GetControllerOfNoCopy(j); ref == nil || ref.UID != cj.UID {
			continue
		}
		if _, done := apiserver.JobFinished(j); done {
			finished = append(finished, j)
		} else {
			running = append(running, j)
		}
	}
	st := cj.Status.DeepCopy()
	for _, j := range finished {
		if t, _ := apiserver.JobFinished(j); t == batchv1.JobComplete && j.Status.CompletionTime != nil &&
			(st.LastSuccessfulTime == nil || j.Status.CompletionTime.After(st.LastSuccessfulTime.Time)) {
			st.LastSuccessfulTime = j.Status.CompletionTime
		}
	}
	cleanErr := c.cleanHistory(ctx, cj, finished)
	var runErr error
	if cj.DeletionTimestamp == nil && (cj.Spec.Suspend == nil || !*cj.Spec.Suspend) && cj.Spec.JobTemplate.Spec.Template.Spec.Containers != nil {
		running, runErr = c.run(ctx, cj, st, running)
	}
	st.Active = nil
	for _, j := range running {
		st.Active = append(st.Active, corev1.ObjectReference{Kind: jobKind.Kind, APIVersion: jobKind.GroupVersion().String(),
			Namespace: j.Namespace, Name: j.Name, UID: j.UID, ResourceVersion: j.ResourceVersion})
	}
	sort.Slice(st.Active, func(a, b int) bool { return st.Active[a].Name < st.Active[b].Name })
	if !apiequality.Semantic.DeepEqual(st, &cj.Status) {
		upd := cj.DeepCopy()
		upd.Status = *st
		if _, err := c.client.BatchV1().CronJobs(ns).UpdateStatus(ctx, upd, metav1.UpdateOptions{}); err != nil {
			return err
		}
	}
	if runErr != nil {
		return runErr
	}
	return cleanErr
}

// run starts the latest run due since the last, if its deadline and
// concurrency policy allow, and queues the CronJob for the next one.
func (c *cronJobs) run(ctx context.Context, cj *batchv1.CronJob, st *batchv1.CronJobStatus, running []*batchv1.Job) ([]*batchv1.Job, error) {
	sched, err := apiserver.ParseSchedule(cj.Spec.Schedule, cj.Spec.TimeZone)
	if err != nil {
		return running, nil // the server checked it: a zone this host lacks
	}
	now := c.now()
	since := cj.CreationTimestamp.Time
	if st.LastScheduleTime != nil {
		since = st.LastScheduleTime.Time
	}
	var due time.Time
	missed := 0
	for t := sched.Next(since); !t.After(now); t = sched.Next(t) {
		due = t
		if missed++; missed > maxMissed {
			c.logf("cronjob %s: more than %d missed runs: starting the latest", key(cj), maxMissed)
			for n := sched.Next(t); !n.After(now); n = sched.Next(n) {
				due = n
			}
			break
		}
	}
	c.q.AddAfter(key(cj), sched.Next(now).Sub(now)+100*time.Millisecond)
	if due.IsZero() {
		return running, nil
	}
	if d := cj.Spec.StartingDeadlineSeconds; d != nil && now.Sub(due) > time.Duration(*d)*time.Second {
		c.logf("cronjob %s: missed the run at %s (past its starting deadline)", key(cj), due.Format(time.RFC3339))
		st.LastScheduleTime = &metav1.Time{Time: due}
		return running, nil
	}
	want := jobFor(cj, due)
	if _, err := c.jobs.Jobs(cj.Namespace).Get(want.Name); err == nil {
		// started already: the cache had the Job before the status
		st.LastScheduleTime = &metav1.Time{Time: due}
		return running, nil
	}
	switch {
	case len(running) > 0 && cj.Spec.ConcurrencyPolicy == batchv1.ForbidConcurrent:
		return running, nil // held: it runs once the others end, if still due
	case len(running) > 0 && cj.Spec.ConcurrencyPolicy == batchv1.ReplaceConcurrent:
		bg := metav1.DeletePropagationBackground
		for _, j := range running {
			if err := c.client.BatchV1().Jobs(j.Namespace).Delete(ctx, j.Name, metav1.DeleteOptions{PropagationPolicy: &bg}); err != nil && !apierrors.IsNotFound(err) {
				return running, err
			}
		}
		running = nil
	}
	j, err := c.client.BatchV1().Jobs(cj.Namespace).Create(ctx, want, metav1.CreateOptions{})
	switch {
	case apierrors.IsAlreadyExists(err):
		// started before, by a sync that didn't record it
	case err != nil:
		return running, fmt.Errorf("create the job for %s: %w", due.Format(time.RFC3339), err)
	default:
		c.logf("cronjob %s: started job %s", key(cj), j.Name)
		running = append(running, j)
	}
	st.LastScheduleTime = &metav1.Time{Time: due}
	return running, nil
}

// jobFor is the Job of the run at t: named for its minute, as
// Kubernetes' are, so a run is started once.
func jobFor(cj *batchv1.CronJob, t time.Time) *batchv1.Job {
	tmpl := cj.Spec.JobTemplate.DeepCopy()
	j := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("%s-%d", cj.Name, t.Unix()/60), Namespace: cj.Namespace,
			Labels: tmpl.Labels, Annotations: tmpl.Annotations, OwnerReferences: []metav1.OwnerReference{ownerRef(cj, cronJobKind)}},
		Spec: tmpl.Spec,
	}
	if j.Annotations == nil {
		j.Annotations = map[string]string{}
	}
	j.Annotations[batchv1.CronJobScheduledTimestampAnnotation] = t.UTC().Format(time.RFC3339)
	return j
}

// cleanHistory deletes the oldest finished Jobs past the history limits.
func (c *cronJobs) cleanHistory(ctx context.Context, cj *batchv1.CronJob, finished []*batchv1.Job) error {
	var ok, failed []*batchv1.Job
	for _, j := range finished {
		if t, _ := apiserver.JobFinished(j); t == batchv1.JobComplete {
			ok = append(ok, j)
		} else {
			failed = append(failed, j)
		}
	}
	var errs []error
	for _, set := range []struct {
		jobs  []*batchv1.Job
		limit *int32
	}{{ok, cj.Spec.SuccessfulJobsHistoryLimit}, {failed, cj.Spec.FailedJobsHistoryLimit}} {
		if set.limit == nil || len(set.jobs) <= int(*set.limit) {
			continue
		}
		sort.Slice(set.jobs, func(a, b int) bool { return jobStart(set.jobs[a]).Before(jobStart(set.jobs[b])) })
		bg := metav1.DeletePropagationBackground
		for _, j := range set.jobs[:len(set.jobs)-int(*set.limit)] {
			if err := c.client.BatchV1().Jobs(j.Namespace).Delete(ctx, j.Name, metav1.DeleteOptions{PropagationPolicy: &bg}); err != nil && !apierrors.IsNotFound(err) {
				errs = append(errs, err)
			}
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("history: %v", errs)
	}
	return nil
}

func jobStart(j *batchv1.Job) time.Time {
	if j.Status.StartTime != nil {
		return j.Status.StartTime.Time
	}
	return j.CreationTimestamp.Time
}
