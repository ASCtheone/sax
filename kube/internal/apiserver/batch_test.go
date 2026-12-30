package apiserver

import (
	"net/http"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	jobsPath = "/apis/batch/v1/namespaces/default/jobs"
	cronPath = "/apis/batch/v1/namespaces/default/cronjobs"
)

func job(name string, spec map[string]any) map[string]any {
	if spec == nil {
		spec = map[string]any{}
	}
	spec["template"] = map[string]any{"spec": map[string]any{"restartPolicy": "Never",
		"containers": []map[string]any{{"name": "c", "image": "busybox", "command": []string{"true"}}}}}
	return map[string]any{"apiVersion": "batch/v1", "kind": "Job", "metadata": map[string]any{"name": name}, "spec": spec}
}

func TestJobs(t *testing.T) {
	_, h := testServer(t)
	m := expect(t, do(t, h, http.MethodPost, jobsPath, job("pi", nil)), 201, "")
	uid := dig(m, "metadata", "uid").(string)
	if dig(m, "spec", "completions") != 1.0 || dig(m, "spec", "parallelism") != 1.0 || dig(m, "spec", "backoffLimit") != 6.0 ||
		dig(m, "spec", "completionMode") != "NonIndexed" || dig(m, "spec", "suspend") != false ||
		dig(m, "spec", "selector", "matchLabels", jobUIDLabel) != uid || dig(m, "spec", "template", "metadata", "labels", "job-name") != "pi" {
		t.Fatalf("defaults %v", dig(m, "spec"))
	}
	// apply's way: an update without the generated selector keeps it
	body := job("pi", map[string]any{"suspend": true})
	body["metadata"].(map[string]any)["resourceVersion"] = dig(m, "metadata", "resourceVersion")
	m = expect(t, do(t, h, http.MethodPut, jobsPath+"/pi", body), 200, "")
	if dig(m, "spec", "selector", "matchLabels", jobUIDLabel) != uid || dig(m, "spec", "suspend") != true {
		t.Fatalf("update %v", dig(m, "spec"))
	}
	// but the pods' template is as it was
	expect(t, do(t, h, http.MethodPatch, jobsPath+"/pi", `{"spec":{"template":{"spec":{"containers":[{"name":"c","image":"busybox:2"}]}}}}`,
		"Content-Type", "application/strategic-merge-patch+json"), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, h, http.MethodPatch, jobsPath+"/pi", `{"spec":{"completions":3}}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	// a work queue: parallelism, no completions
	m = expect(t, do(t, h, http.MethodPost, jobsPath, job("queue", map[string]any{"parallelism": 3})), 201, "")
	if dig(m, "spec", "completions") != nil {
		t.Fatalf("work queue completions %v", dig(m, "spec", "completions"))
	}
	for name, spec := range map[string]map[string]any{
		"always":   {"x": 1},
		"negative": {"parallelism": -1},
		"deadline": {"activeDeadlineSeconds": 0},
		"indexed":  {"completionMode": "Indexed", "parallelism": 2},
		"mode":     {"completionMode": "Sometimes"},
		"policy":   {"podFailurePolicy": map[string]any{"rules": []any{}}},
		"ttl":      {"ttlSecondsAfterFinished": -1},
	} {
		b := job("bad-"+name, spec)
		delete(spec, "x")
		if name == "always" {
			b["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["restartPolicy"] = "Always"
		}
		expect(t, do(t, h, http.MethodPost, jobsPath, b), 422, metav1.StatusReasonInvalid)
	}
	// manual selectors are the user's
	b := job("manual", map[string]any{"manualSelector": true, "selector": map[string]any{"matchLabels": map[string]string{"x": "y"}}})
	b["spec"].(map[string]any)["template"].(map[string]any)["metadata"] = map[string]any{"labels": map[string]string{"x": "y"}}
	m = expect(t, do(t, h, http.MethodPost, jobsPath, b), 201, "")
	if dig(m, "spec", "template", "metadata", "labels", "job-name") != nil {
		t.Fatalf("manual %v", dig(m, "spec", "template"))
	}
	// kubectl get's table
	rec := do(t, h, http.MethodGet, jobsPath, nil, "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
	if !strings.Contains(rec.Body.String(), `"Completions"`) || !strings.Contains(rec.Body.String(), `"0/1 of 3"`) || !strings.Contains(rec.Body.String(), `"Suspended"`) {
		t.Fatalf("table %s", rec.Body.String())
	}
}

func TestJobCells(t *testing.T) {
	three, start := int32(3), metav1.NewTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	done := metav1.NewTime(start.Add(90 * time.Second))
	j := &batchv1.Job{Spec: batchv1.JobSpec{Completions: &three}, Status: batchv1.JobStatus{Succeeded: 3, StartTime: &start, CompletionTime: &done,
		Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: "True"}}}}
	if jobStatus(j) != "Complete" || jobCompletions(j) != "3/3" || jobDuration(j, time.Now()) != "90s" {
		t.Errorf("%s %s %s", jobStatus(j), jobCompletions(j), jobDuration(j, time.Now()))
	}
	j = &batchv1.Job{ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &start}}
	if jobStatus(j) != "Terminating" || jobCompletions(j) != "0/1" || jobDuration(j, time.Now()) != "" {
		t.Errorf("%s %s", jobStatus(j), jobCompletions(j))
	}
}

func cronJob(name, schedule string, mutate func(spec map[string]any)) map[string]any {
	spec := map[string]any{"schedule": schedule, "jobTemplate": map[string]any{"spec": job("x", nil)["spec"]}}
	if mutate != nil {
		mutate(spec)
	}
	return map[string]any{"apiVersion": "batch/v1", "kind": "CronJob", "metadata": map[string]any{"name": name}, "spec": spec}
}

func TestCronJobs(t *testing.T) {
	_, h := testServer(t)
	m := expect(t, do(t, h, http.MethodPost, cronPath, cronJob("tick", "*/5 * * * *", nil)), 201, "")
	if dig(m, "spec", "concurrencyPolicy") != "Allow" || dig(m, "spec", "successfulJobsHistoryLimit") != 3.0 ||
		dig(m, "spec", "failedJobsHistoryLimit") != 1.0 || dig(m, "spec", "suspend") != false {
		t.Fatalf("defaults %v", dig(m, "spec"))
	}
	expect(t, do(t, h, http.MethodPost, cronPath, cronJob("zoned", "@hourly", func(s map[string]any) { s["timeZone"] = "Europe/Paris" })), 201, "")
	for name, c := range map[string]map[string]any{
		"schedule": cronJob("bad", "every minute", nil),
		"tz-field": cronJob("bad", "TZ=UTC * * * * *", nil),
		"zone":     cronJob("bad", "* * * * *", func(s map[string]any) { s["timeZone"] = "Mars/Olympus" }),
		"local":    cronJob("bad", "* * * * *", func(s map[string]any) { s["timeZone"] = "Local" }),
		"policy":   cronJob("bad", "* * * * *", func(s map[string]any) { s["concurrencyPolicy"] = "Sometimes" }),
		"deadline": cronJob("bad", "* * * * *", func(s map[string]any) { s["startingDeadlineSeconds"] = -1 }),
		"history":  cronJob("bad", "* * * * *", func(s map[string]any) { s["failedJobsHistoryLimit"] = -1 }),
		"long":     cronJob(strings.Repeat("a", 53), "* * * * *", nil),
		"selector": cronJob("bad", "* * * * *", func(s map[string]any) {
			s["jobTemplate"].(map[string]any)["spec"].(map[string]any)["selector"] = map[string]any{"matchLabels": map[string]string{"a": "b"}}
		}),
		"restart": cronJob("bad", "* * * * *", func(s map[string]any) {
			s["jobTemplate"].(map[string]any)["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["restartPolicy"] = "Always"
		}),
	} {
		if rec := do(t, h, http.MethodPost, cronPath, c); rec.Code != 422 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	rec := do(t, h, http.MethodGet, cronPath, nil, "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
	if !strings.Contains(rec.Body.String(), `"*/5 * * * *"`) || !strings.Contains(rec.Body.String(), `"Europe/Paris"`) {
		t.Fatalf("table %s", rec.Body.String())
	}
}

func TestParseSchedule(t *testing.T) {
	paris := "Europe/Paris"
	s, err := ParseSchedule("0 9 * * *", &paris)
	if err != nil {
		t.Fatal(err)
	}
	next := s.Next(time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
	if next.UTC().Hour() != 7 { // 9:00 in Paris, in summer
		t.Errorf("next %v", next)
	}
	s, _ = ParseSchedule("0 9 * * *", nil)
	if next := s.Next(time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)); next.UTC().Hour() != 9 {
		t.Errorf("UTC next %v", next)
	}
}
