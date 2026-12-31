package controller

import (
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
)

func newJob(name string, edit func(*batchv1.JobSpec)) *batchv1.Job {
	j := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever,
			Containers: []corev1.Container{{Name: "c", Image: "busybox"}}}}}}
	if edit != nil {
		edit(&j.Spec)
	}
	return j
}

func (c *cluster) createJob(j *batchv1.Job) *batchv1.Job {
	c.t.Helper()
	out, err := c.client.BatchV1().Jobs("default").Create(c.ctx, j, metav1.CreateOptions{})
	if err != nil {
		c.t.Fatal(err)
	}
	return out
}

func (c *cluster) job(name string) *batchv1.Job {
	j, err := c.client.BatchV1().Jobs("default").Get(c.ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil
	}
	return j
}

// jobPods are a Job's pods that aren't going, by name.
func (c *cluster) jobPods(name string) []corev1.Pod {
	var out []corev1.Pod
	for _, p := range c.pods("default", map[string]string{batchv1.JobNameLabel: name}) {
		if p.DeletionTimestamp == nil {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

// finish sets the pod's phase, as its node's agent would.
func (c *cluster) finish(p corev1.Pod, phase corev1.PodPhase) {
	c.t.Helper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cur, err := c.client.CoreV1().Pods(p.Namespace).Get(c.ctx, p.Name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		cur.Status.Phase = phase
		_, err = c.client.CoreV1().Pods(p.Namespace).UpdateStatus(c.ctx, cur, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		c.t.Fatal(err)
	}
}

func (c *cluster) jobDone(name string, want batchv1.JobConditionType) {
	c.t.Helper()
	c.eventually(name+" "+string(want), func() (bool, string) {
		j := c.job(name)
		if j == nil {
			return false, "gone"
		}
		for _, cond := range j.Status.Conditions {
			if cond.Type == want && cond.Status == corev1.ConditionTrue {
				return true, ""
			}
		}
		return false, fmt.Sprintf("%+v", j.Status)
	})
}

func (c *cluster) podCount(name string, n int) []corev1.Pod {
	c.t.Helper()
	var pods []corev1.Pod
	c.eventually(fmt.Sprintf("%s has %d pods", name, n), func() (bool, string) {
		pods = c.jobPods(name)
		return len(pods) == n, fmt.Sprint(len(pods))
	})
	return pods
}

func TestJobCompletions(t *testing.T) {
	c := newCluster(t)
	c.run("one")
	c.createJob(newJob("three", func(s *batchv1.JobSpec) { s.Completions, s.Parallelism = ptr(int32(3)), ptr(int32(2)) }))
	pods := c.podCount("three", 2)
	for _, p := range pods {
		c.finish(p, corev1.PodSucceeded)
	}
	pods = c.podCount("three", 3)
	for _, p := range pods {
		if p.Status.Phase != corev1.PodSucceeded {
			c.finish(p, corev1.PodSucceeded)
		}
	}
	c.jobDone("three", batchv1.JobComplete)
	j := c.job("three")
	if j.Status.Succeeded != 3 || j.Status.Active != 0 || j.Status.CompletionTime == nil || j.Status.StartTime == nil {
		t.Fatalf("status %+v", j.Status)
	}
	if len(c.jobPods("three")) != 3 {
		t.Error("finished pods are kept")
	}
}

func TestJobBackoffLimit(t *testing.T) {
	old := backoffBase
	backoffBase = 50 * time.Millisecond
	t.Cleanup(func() { backoffBase = old })
	c := newCluster(t)
	c.run("one")
	c.createJob(newJob("flaky", func(s *batchv1.JobSpec) { s.BackoffLimit = ptr(int32(1)) }))
	c.finish(c.podCount("flaky", 1)[0], corev1.PodFailed)
	pods := c.podCount("flaky", 2) // replaced, after the backoff
	for _, p := range pods {
		if p.Status.Phase != corev1.PodFailed {
			c.finish(p, corev1.PodFailed)
		}
	}
	c.jobDone("flaky", batchv1.JobFailed)
	if j := c.job("flaky"); j.Status.Failed != 2 || j.Status.Conditions[len(j.Status.Conditions)-1].Reason != batchv1.JobReasonBackoffLimitExceeded {
		t.Fatalf("status %+v", j.Status)
	}
}

func TestIndexedJob(t *testing.T) {
	c := newCluster(t)
	c.run("one")
	c.createJob(newJob("idx", func(s *batchv1.JobSpec) {
		s.Completions, s.Parallelism = ptr(int32(3)), ptr(int32(3))
		s.CompletionMode = ptr(batchv1.IndexedCompletion)
	}))
	pods := c.podCount("idx", 3)
	seen := map[string]bool{}
	for _, p := range pods {
		i := p.Annotations[batchv1.JobCompletionIndexAnnotation]
		seen[i] = true
		env := p.Spec.Containers[0].Env
		if p.Spec.Hostname != "idx-"+i || len(env) != 1 || env[0].Name != indexEnv || env[0].Value != i || !strings.HasPrefix(p.Name, "idx-"+i+"-") {
			t.Errorf("pod %s: hostname %q env %v", p.Name, p.Spec.Hostname, env)
		}
	}
	if len(seen) != 3 {
		t.Fatalf("indexes %v", seen)
	}
	for _, p := range pods {
		if p.Annotations[batchv1.JobCompletionIndexAnnotation] == "1" {
			c.finish(p, corev1.PodSucceeded)
		}
	}
	c.eventually("index 1 completed", func() (bool, string) {
		j := c.job("idx")
		return j.Status.CompletedIndexes == "1", j.Status.CompletedIndexes
	})
	for _, p := range c.jobPods("idx") {
		if p.Status.Phase != corev1.PodSucceeded {
			c.finish(p, corev1.PodSucceeded)
		}
	}
	c.jobDone("idx", batchv1.JobComplete)
	if j := c.job("idx"); j.Status.CompletedIndexes != "0-2" {
		t.Errorf("completed %q", j.Status.CompletedIndexes)
	}
}

func TestSuspendedJob(t *testing.T) {
	c := newCluster(t)
	c.run("one")
	c.createJob(newJob("held", func(s *batchv1.JobSpec) { s.Suspend = ptr(true) }))
	c.jobDone("held", batchv1.JobSuspended)
	if n := len(c.jobPods("held")); n != 0 {
		t.Fatalf("%d pods while suspended", n)
	}
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		j := c.job("held")
		j.Spec.Suspend = ptr(false)
		_, err := c.client.BatchV1().Jobs("default").Update(c.ctx, j, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	c.podCount("held", 1)
	c.eventually("resumed", func() (bool, string) {
		j := c.job("held")
		for _, cond := range j.Status.Conditions {
			if cond.Type == batchv1.JobSuspended {
				return cond.Status == corev1.ConditionFalse && cond.Reason == "JobResumed", cond.Reason
			}
		}
		return false, "no condition"
	})
}

func TestJobDeadlineAndTTL(t *testing.T) {
	c := newCluster(t)
	c.run("one")
	c.createJob(newJob("slow", func(s *batchv1.JobSpec) { s.ActiveDeadlineSeconds = ptr(int64(1)) }))
	c.podCount("slow", 1)
	c.jobDone("slow", batchv1.JobFailed)
	c.podCount("slow", 0) // its pod is stopped
	if j := c.job("slow"); j.Status.Conditions[len(j.Status.Conditions)-1].Reason != batchv1.JobReasonDeadlineExceeded {
		t.Errorf("reason %+v", j.Status.Conditions)
	}
	c.createJob(newJob("brief", func(s *batchv1.JobSpec) { s.TTLSecondsAfterFinished = ptr(int32(0)) }))
	c.finish(c.podCount("brief", 1)[0], corev1.PodSucceeded)
	c.eventually("brief deleted after it finished", func() (bool, string) {
		_, err := c.client.BatchV1().Jobs("default").Get(c.ctx, "brief", metav1.GetOptions{})
		return apierrors.IsNotFound(err), fmt.Sprint(err)
	})
	c.eventually("its pods collected", func() (bool, string) { n := len(c.jobPods("brief")); return n == 0, fmt.Sprint(n) })
}

func TestWorkQueueJob(t *testing.T) {
	c := newCluster(t)
	c.run("one")
	c.createJob(newJob("queue", func(s *batchv1.JobSpec) { s.Parallelism = ptr(int32(2)) }))
	pods := c.podCount("queue", 2)
	c.finish(pods[0], corev1.PodSucceeded)
	time.Sleep(300 * time.Millisecond)
	if n := len(c.jobPods("queue")); n != 2 {
		t.Fatalf("a success started more: %d pods", n)
	}
	if j := c.job("queue"); len(j.Status.Conditions) > 0 {
		t.Fatalf("done with a pod running: %+v", j.Status.Conditions)
	}
	c.finish(pods[1], corev1.PodSucceeded)
	c.jobDone("queue", batchv1.JobComplete)
}

func TestFormatIndexes(t *testing.T) {
	for want, set := range map[string][]int{"": nil, "3": {3}, "0-2": {2, 0, 1}, "1,3-5,7": {7, 1, 3, 4, 5}} {
		m := map[int]bool{}
		for _, i := range set {
			m[i] = true
		}
		if got := formatIndexes(m); got != want {
			t.Errorf("%v: %q, want %q", set, got, want)
		}
	}
}

// clock is a time the test moves.
type clock struct{ offset atomic.Int64 }

func (k *clock) now() time.Time          { return time.Now().Add(time.Duration(k.offset.Load())) }
func (k *clock) advance(d time.Duration) { k.offset.Add(int64(d)) }

// tick moves the clock and wakes the CronJobs, whose next look is set by
// the real clock.
func (c *cluster) tick(k *clock, d time.Duration, names ...string) {
	c.t.Helper()
	k.advance(d)
	for _, n := range names {
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			cj, err := c.client.BatchV1().CronJobs("default").Get(c.ctx, n, metav1.GetOptions{})
			if err != nil {
				return err
			}
			if cj.Annotations == nil {
				cj.Annotations = map[string]string{}
			}
			cj.Annotations["test/tick"] = fmt.Sprint(k.offset.Load())
			_, err = c.client.BatchV1().CronJobs("default").Update(c.ctx, cj, metav1.UpdateOptions{})
			return err
		})
		if err != nil {
			c.t.Fatal(err)
		}
	}
}

func newCronJob(name, schedule string, edit func(*batchv1.CronJobSpec)) *batchv1.CronJob {
	cj := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec: batchv1.CronJobSpec{Schedule: schedule, JobTemplate: batchv1.JobTemplateSpec{Spec: newJob("x", nil).Spec}}}
	if edit != nil {
		edit(&cj.Spec)
	}
	return cj
}

func (c *cluster) cronJobs(name string) []batchv1.Job {
	list, err := c.client.BatchV1().Jobs("default").List(c.ctx, metav1.ListOptions{})
	if err != nil {
		c.t.Fatal(err)
	}
	var out []batchv1.Job
	for _, j := range list.Items {
		if ref := metav1.GetControllerOf(&j); ref != nil && ref.Name == name && j.DeletionTimestamp == nil {
			out = append(out, j)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

func (c *cluster) completeJob(name string) {
	c.t.Helper()
	for _, p := range c.jobPods(name) {
		c.finish(p, corev1.PodSucceeded)
	}
	c.jobDone(name, batchv1.JobComplete)
}

func TestCronJob(t *testing.T) {
	c := newCluster(t)
	var k clock
	c.runWith("one", func(o *Options) { o.Now = k.now })
	cj, err := c.client.BatchV1().CronJobs("default").Create(c.ctx, newCronJob("tick", "* * * * *", func(s *batchv1.CronJobSpec) {
		s.ConcurrencyPolicy = batchv1.ForbidConcurrent
		s.SuccessfulJobsHistoryLimit = ptr(int32(1))
	}), metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if n := len(c.cronJobs("tick")); n != 0 {
		t.Fatalf("%d jobs before the first minute", n)
	}
	c.tick(&k, 70*time.Second, "tick")
	c.eventually("the first run", func() (bool, string) { n := len(c.cronJobs("tick")); return n == 1, fmt.Sprint(n) })
	first := c.cronJobs("tick")[0]
	if first.Annotations[batchv1.CronJobScheduledTimestampAnnotation] == "" || !strings.HasPrefix(first.Name, "tick-") {
		t.Fatalf("job %s %v", first.Name, first.Annotations)
	}
	c.eventually("active in its status", func() (bool, string) {
		cur, _ := c.client.BatchV1().CronJobs("default").Get(c.ctx, "tick", metav1.GetOptions{})
		return len(cur.Status.Active) == 1 && cur.Status.LastScheduleTime != nil, fmt.Sprintf("%+v", cur.Status)
	})
	// Forbid: the next minute waits for the first to end
	c.tick(&k, 60*time.Second, "tick")
	time.Sleep(300 * time.Millisecond)
	if n := len(c.cronJobs("tick")); n != 1 {
		t.Fatalf("forbid: %d jobs", n)
	}
	c.podCount(first.Name, 1)
	c.completeJob(first.Name)
	var second string
	c.eventually("the held run starts once the first ends", func() (bool, string) {
		for _, j := range c.cronJobs("tick") {
			if j.Name != first.Name {
				second = j.Name
				return true, ""
			}
		}
		c.tick(&k, 0, "tick")
		return false, fmt.Sprint(len(c.cronJobs("tick")))
	})
	c.podCount(second, 1)
	c.completeJob(second)
	c.eventually("one successful job kept", func() (bool, string) {
		jobs := c.cronJobs("tick")
		return len(jobs) == 1 && jobs[0].Name == second, fmt.Sprint(len(jobs))
	})
	c.eventually("last success", func() (bool, string) {
		cur, _ := c.client.BatchV1().CronJobs("default").Get(c.ctx, "tick", metav1.GetOptions{})
		return cur.Status.LastSuccessfulTime != nil, fmt.Sprintf("%+v", cur.Status)
	})
	if cj.Name != "tick" {
		t.Fatal(cj.Name)
	}
}

func TestCronJobReplaceAndDeadline(t *testing.T) {
	c := newCluster(t)
	var k clock
	c.runWith("one", func(o *Options) { o.Now = k.now })
	if _, err := c.client.BatchV1().CronJobs("default").Create(c.ctx, newCronJob("swap", "* * * * *", func(s *batchv1.CronJobSpec) {
		s.ConcurrencyPolicy = batchv1.ReplaceConcurrent
	}), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.tick(&k, 70*time.Second, "swap")
	c.eventually("a run", func() (bool, string) { n := len(c.cronJobs("swap")); return n == 1, fmt.Sprint(n) })
	first := c.cronJobs("swap")[0].Name
	c.tick(&k, 60*time.Second, "swap")
	c.eventually("replaced", func() (bool, string) {
		jobs := c.cronJobs("swap")
		return len(jobs) == 1 && jobs[0].Name != first, fmt.Sprint(jobs)
	})
	// a run long past its starting deadline is skipped
	if _, err := c.client.BatchV1().CronJobs("default").Create(c.ctx, newCronJob("late", "* * * * *", func(s *batchv1.CronJobSpec) {
		s.StartingDeadlineSeconds = ptr(int64(5))
	}), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	// a run is late by the controller's clock when it started it: the
	// job's (real) creation plus the offset then, before or after the tick
	before, jumped := time.Duration(k.offset.Load()), time.Now()
	c.tick(&k, 65*time.Second, "late")
	time.Sleep(300 * time.Millisecond)
	for _, j := range c.cronJobs("late") {
		ts, _ := time.Parse(time.RFC3339, j.Annotations[batchv1.CronJobScheduledTimestampAnnotation])
		offset := before
		if !j.CreationTimestamp.Time.Before(jumped.Truncate(time.Second)) {
			offset += 65 * time.Second
		}
		// creation times are to the second: a second's slack each way
		if late := j.CreationTimestamp.Time.Add(offset).Sub(ts); late > 5*time.Second+2*time.Second {
			t.Errorf("started a run %s past its deadline", late)
		}
	}
	// suspended: nothing new
	if _, err := c.client.BatchV1().CronJobs("default").Create(c.ctx, newCronJob("held", "* * * * *", func(s *batchv1.CronJobSpec) {
		s.Suspend = ptr(true)
	}), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.tick(&k, 120*time.Second, "held")
	time.Sleep(300 * time.Millisecond)
	if n := len(c.cronJobs("held")); n != 0 {
		t.Errorf("suspended: %d jobs", n)
	}
}
