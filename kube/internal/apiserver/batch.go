package apiserver

import (
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/duration"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// Kubernetes' Job defaults and limits.
const (
	defaultBackoffLimit = 6
	maxCronJobName      = 52 // its Jobs' names add 11 characters
	// the labels a Job's pods get, and its selector uses
	jobUIDLabel        = batchv1.ControllerUidLabel
	jobNameLabel       = batchv1.JobNameLabel
	legacyJobUIDLabel  = "controller-uid"
	legacyJobNameLabel = "job-name"
)

var jobRestartPolicies = []corev1.RestartPolicy{corev1.RestartPolicyOnFailure, corev1.RestartPolicyNever}

func jobs() *resource {
	return &resource{
		gvk:    batchv1.SchemeGroupVersion.WithKind("Job"),
		plural: "jobs", singular: "job", namespaced: true, categories: []string{"all"},
		newObj:    func() runtime.Object { return &batchv1.Job{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true, hasSpec: true,
		prepare: func(obj, old runtime.Object) {
			j := obj.(*batchv1.Job)
			if o, ok := old.(*batchv1.Job); ok {
				keepGenerated(j, o)
			}
			defaultJobSpec(&j.Spec)
			if j.Spec.ManualSelector == nil || !*j.Spec.ManualSelector {
				generateJobSelector(j)
			}
		},
		validate: func(obj, old runtime.Object) field.ErrorList {
			j := obj.(*batchv1.Job)
			errs := validateJobSpec(&j.Spec, field.NewPath("spec"))
			if o, ok := old.(*batchv1.Job); ok {
				errs = append(errs, validateJobUpdate(&j.Spec, &o.Spec, field.NewPath("spec"))...)
			}
			return errs
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Status", Type: "string", Description: "The job's state."},
			{Name: "Completions", Type: "string", Description: "Succeeded pods, of those wanted."},
			{Name: "Duration", Type: "string", Description: "How long the job ran."},
		},
		cells: func(obj runtime.Object) []any {
			j := obj.(*batchv1.Job)
			return []any{jobStatus(j), jobCompletions(j), jobDuration(j, time.Now())}
		},
	}
}

// keepGenerated keeps the selector and labels the server gave a Job when
// an update leaves them out, as kubectl apply's do.
func keepGenerated(j, old *batchv1.Job) {
	if j.Spec.Selector == nil {
		j.Spec.Selector = old.Spec.Selector
	}
	if j.Spec.ManualSelector == nil {
		j.Spec.ManualSelector = old.Spec.ManualSelector
	}
	for _, k := range []string{jobUIDLabel, jobNameLabel, legacyJobUIDLabel, legacyJobNameLabel} {
		if v, ok := old.Spec.Template.Labels[k]; ok {
			if _, has := j.Spec.Template.Labels[k]; !has {
				if j.Spec.Template.Labels == nil {
					j.Spec.Template.Labels = map[string]string{}
				}
				j.Spec.Template.Labels[k] = v
			}
		}
	}
}

func defaultJobSpec(s *batchv1.JobSpec) {
	if s.Completions == nil && s.Parallelism == nil {
		one := int32(1)
		s.Completions = &one
	}
	if s.Parallelism == nil {
		one := int32(1)
		s.Parallelism = &one
	}
	if s.BackoffLimit == nil && s.BackoffLimitPerIndex == nil {
		n := int32(defaultBackoffLimit)
		s.BackoffLimit = &n
	}
	if s.CompletionMode == nil {
		m := batchv1.NonIndexedCompletion
		s.CompletionMode = &m
	}
	if s.Suspend == nil {
		off := false
		s.Suspend = &off
	}
	if s.PodReplacementPolicy == nil {
		p := batchv1.TerminatingOrFailed
		if s.PodFailurePolicy != nil {
			p = batchv1.Failed
		}
		s.PodReplacementPolicy = &p
	}
	if s.ManualSelector != nil && !*s.ManualSelector {
		s.ManualSelector = nil
	}
	defaultPodSpec(&s.Template.Spec)
}

// generateJobSelector selects the Job's pods by its UID, as Kubernetes
// does unless spec.manualSelector.
func generateJobSelector(j *batchv1.Job) {
	if j.Spec.Selector != nil && len(j.Spec.Selector.MatchLabels) > 0 && j.Spec.Selector.MatchLabels[jobUIDLabel] != "" {
		return // already the server's
	}
	uid := string(j.UID)
	if j.Spec.Template.Labels == nil {
		j.Spec.Template.Labels = map[string]string{}
	}
	for k, v := range map[string]string{jobUIDLabel: uid, jobNameLabel: j.Name, legacyJobUIDLabel: uid, legacyJobNameLabel: j.Name} {
		j.Spec.Template.Labels[k] = v
	}
	if j.Spec.Selector == nil {
		j.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{jobUIDLabel: uid}}
	}
}

func validateJobSpec(s *batchv1.JobSpec, spec *field.Path) field.ErrorList {
	var errs field.ErrorList
	for name, v := range map[string]*int32{"parallelism": s.Parallelism, "completions": s.Completions, "backoffLimit": s.BackoffLimit} {
		if v != nil && *v < 0 {
			errs = append(errs, field.Invalid(spec.Child(name), *v, "must be greater than or equal to 0"))
		}
	}
	if s.ActiveDeadlineSeconds != nil && *s.ActiveDeadlineSeconds <= 0 {
		errs = append(errs, field.Invalid(spec.Child("activeDeadlineSeconds"), *s.ActiveDeadlineSeconds, "must be greater than 0"))
	}
	if s.TTLSecondsAfterFinished != nil && *s.TTLSecondsAfterFinished < 0 {
		errs = append(errs, field.Invalid(spec.Child("ttlSecondsAfterFinished"), *s.TTLSecondsAfterFinished, "must be greater than or equal to 0"))
	}
	switch m := *s.CompletionMode; m {
	case batchv1.NonIndexedCompletion:
	case batchv1.IndexedCompletion:
		if s.Completions == nil {
			errs = append(errs, field.Required(spec.Child("completions"), "when completion mode is Indexed"))
		}
	default:
		errs = append(errs, field.NotSupported(spec.Child("completionMode"), m, []batchv1.CompletionMode{batchv1.NonIndexedCompletion, batchv1.IndexedCompletion}))
	}
	if s.BackoffLimitPerIndex != nil || s.PodFailurePolicy != nil || s.SuccessPolicy != nil {
		errs = append(errs, field.Forbidden(spec, "backoffLimitPerIndex, podFailurePolicy and successPolicy are not supported yet"))
	}
	return append(errs, validateTemplate(s.Selector, &s.Template, spec, jobRestartPolicies...)...)
}

// validateJobUpdate: a Job's pods are as it started them.
func validateJobUpdate(s, old *batchv1.JobSpec, spec *field.Path) field.ErrorList {
	var errs field.ErrorList
	if !apiequality.Semantic.DeepEqual(s.Selector, old.Selector) {
		errs = append(errs, field.Invalid(spec.Child("selector"), s.Selector, "field is immutable"))
	}
	if !apiequality.Semantic.DeepEqual(s.Template, old.Template) {
		errs = append(errs, field.Invalid(spec.Child("template"), s.Template, "field is immutable"))
	}
	if !apiequality.Semantic.DeepEqual(s.Completions, old.Completions) {
		errs = append(errs, field.Invalid(spec.Child("completions"), s.Completions, "field is immutable"))
	}
	if *s.CompletionMode != *old.CompletionMode {
		errs = append(errs, field.Invalid(spec.Child("completionMode"), s.CompletionMode, "field is immutable"))
	}
	return errs
}

// JobFinished is the Job's Complete or Failed condition, if it has one.
func JobFinished(j *batchv1.Job) (batchv1.JobConditionType, bool) {
	for _, c := range j.Status.Conditions {
		if (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) && c.Status == corev1.ConditionTrue {
			return c.Type, true
		}
	}
	return "", false
}

func jobStatus(j *batchv1.Job) string {
	if t, ok := JobFinished(j); ok {
		return string(t)
	}
	switch {
	case j.DeletionTimestamp != nil:
		return "Terminating"
	case j.Spec.Suspend != nil && *j.Spec.Suspend:
		return "Suspended"
	}
	return "Running"
}

func jobCompletions(j *batchv1.Job) string {
	switch {
	case j.Spec.Completions != nil:
		return fmt.Sprintf("%d/%d", j.Status.Succeeded, *j.Spec.Completions)
	case j.Spec.Parallelism != nil && *j.Spec.Parallelism > 1:
		return fmt.Sprintf("%d/1 of %d", j.Status.Succeeded, *j.Spec.Parallelism)
	}
	return fmt.Sprintf("%d/1", j.Status.Succeeded)
}

func jobDuration(j *batchv1.Job, now time.Time) string {
	if j.Status.StartTime == nil {
		return ""
	}
	end := now
	if j.Status.CompletionTime != nil {
		end = j.Status.CompletionTime.Time
	}
	return duration.HumanDuration(end.Sub(j.Status.StartTime.Time))
}

func cronJobs() *resource {
	return &resource{
		gvk:    batchv1.SchemeGroupVersion.WithKind("CronJob"),
		plural: "cronjobs", singular: "cronjob", namespaced: true, shortNames: []string{"cj"}, categories: []string{"all"},
		newObj:    func() runtime.Object { return &batchv1.CronJob{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true, hasSpec: true,
		prepare: func(obj, _ runtime.Object) {
			c := obj.(*batchv1.CronJob)
			s := &c.Spec
			if s.ConcurrencyPolicy == "" {
				s.ConcurrencyPolicy = batchv1.AllowConcurrent
			}
			if s.Suspend == nil {
				off := false
				s.Suspend = &off
			}
			if s.SuccessfulJobsHistoryLimit == nil {
				n := int32(3)
				s.SuccessfulJobsHistoryLimit = &n
			}
			if s.FailedJobsHistoryLimit == nil {
				n := int32(1)
				s.FailedJobsHistoryLimit = &n
			}
			defaultPodSpec(&s.JobTemplate.Spec.Template.Spec)
		},
		validate: func(obj, _ runtime.Object) field.ErrorList {
			return validateCronJob(obj.(*batchv1.CronJob))
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Schedule", Type: "string", Description: "When it runs (cron)."},
			{Name: "Timezone", Type: "string", Description: "The schedule's time zone."},
			{Name: "Suspend", Type: "boolean", Description: "Whether new runs are held."},
			{Name: "Active", Type: "integer", Description: "Its running jobs."},
			{Name: "Last Schedule", Type: "string", Description: "When it last started a job."},
		},
		cells: func(obj runtime.Object) []any {
			c := obj.(*batchv1.CronJob)
			tz, last := "<none>", "<none>"
			if c.Spec.TimeZone != nil {
				tz = *c.Spec.TimeZone
			}
			if c.Status.LastScheduleTime != nil {
				last = duration.HumanDuration(time.Since(c.Status.LastScheduleTime.Time))
			}
			return []any{c.Spec.Schedule, tz, c.Spec.Suspend != nil && *c.Spec.Suspend, len(c.Status.Active), last}
		},
	}
}

// ParseSchedule parses a CronJob's schedule in its time zone, as
// Kubernetes does: five fields or a @descriptor.
func ParseSchedule(schedule string, tz *string) (cron.Schedule, error) {
	if strings.Contains(schedule, "TZ") {
		return nil, fmt.Errorf("cannot use TZ or CRON_TZ in schedule, use timeZone field instead")
	}
	sched, err := cron.ParseStandard(schedule)
	if err != nil {
		return nil, err
	}
	loc := time.UTC // the controllers' zone, as kube-controller-manager's usually is
	if tz != nil {
		if loc, err = loadZone(*tz); err != nil {
			return nil, err
		}
	}
	if s, ok := sched.(*cron.SpecSchedule); ok {
		s.Location = loc
	}
	return sched, nil
}

func loadZone(tz string) (*time.Location, error) {
	if tz == "" || tz == "Local" || strings.EqualFold(tz, "local") {
		return nil, fmt.Errorf("unknown time zone %q", tz)
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("unknown time zone %q", tz)
	}
	return loc, nil
}

func validateCronJob(c *batchv1.CronJob) field.ErrorList {
	var errs field.ErrorList
	spec := field.NewPath("spec")
	if len(c.Name) > maxCronJobName {
		errs = append(errs, field.Invalid(field.NewPath("metadata", "name"), c.Name, fmt.Sprintf("must be no more than %d characters", maxCronJobName)))
	}
	if c.Spec.TimeZone != nil {
		if _, err := loadZone(*c.Spec.TimeZone); err != nil {
			errs = append(errs, field.Invalid(spec.Child("timeZone"), *c.Spec.TimeZone, err.Error()))
		}
	}
	if _, err := ParseSchedule(c.Spec.Schedule, nil); err != nil {
		errs = append(errs, field.Invalid(spec.Child("schedule"), c.Spec.Schedule, err.Error()))
	}
	switch p := c.Spec.ConcurrencyPolicy; p {
	case batchv1.AllowConcurrent, batchv1.ForbidConcurrent, batchv1.ReplaceConcurrent:
	default:
		errs = append(errs, field.NotSupported(spec.Child("concurrencyPolicy"), p,
			[]batchv1.ConcurrencyPolicy{batchv1.AllowConcurrent, batchv1.ForbidConcurrent, batchv1.ReplaceConcurrent}))
	}
	if d := c.Spec.StartingDeadlineSeconds; d != nil && *d < 0 {
		errs = append(errs, field.Invalid(spec.Child("startingDeadlineSeconds"), *d, "must be greater than or equal to 0"))
	}
	for name, v := range map[string]*int32{"successfulJobsHistoryLimit": c.Spec.SuccessfulJobsHistoryLimit, "failedJobsHistoryLimit": c.Spec.FailedJobsHistoryLimit} {
		if v != nil && *v < 0 {
			errs = append(errs, field.Invalid(spec.Child(name), *v, "must be greater than or equal to 0"))
		}
	}
	// the template's selector is generated with each Job: none here
	js := c.Spec.JobTemplate.Spec.DeepCopy()
	defaultJobSpec(js)
	tp := spec.Child("jobTemplate", "spec")
	if js.Selector != nil {
		errs = append(errs, field.Forbidden(tp.Child("selector"), "set by the server for each job"))
	}
	js.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{jobUIDLabel: "template"}}
	if js.Template.Labels == nil {
		js.Template.Labels = map[string]string{}
	}
	js.Template.Labels[jobUIDLabel] = "template"
	return append(errs, validateJobSpec(js, tp)...)
}
