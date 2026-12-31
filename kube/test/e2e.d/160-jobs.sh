# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 16. a Job runs to completion, a CronJob starts one on its schedule
cat <<'YAML' | k apply -f - >/dev/null
apiVersion: batch/v1
kind: Job
metadata: {name: count}
spec:
  completions: 3
  parallelism: 2
  completionMode: Indexed
  template:
    spec:
      restartPolicy: Never
      containers:
      - {name: c, image: mirror.gcr.io/library/busybox:1.36, command: [sh, -c, 'echo index $JOB_COMPLETION_INDEX']}
YAML
k wait --for=condition=Complete job/count --timeout=180s >/dev/null || dump "the indexed job"
[ "$(k get job count -o jsonpath='{.status.completedIndexes}')" = 0-2 ] || dump "completed indexes"
k logs -l batch.kubernetes.io/job-completion-index=1 | grep -qx 'index 1' || dump "job logs"
k create cronjob tick --image mirror.gcr.io/library/busybox:1.36 --schedule '* * * * *' -- true >/dev/null
until_ok 150 "tick's first job complete" "kubectl --kubeconfig $kc get jobs --no-headers | grep '^tick-' | grep -q Complete"
k delete cronjob tick >/dev/null
until_ok 60 "tick's jobs collected" "! kubectl --kubeconfig $kc get jobs --no-headers | grep -q '^tick-'"
say "jobs and cronjobs run"
