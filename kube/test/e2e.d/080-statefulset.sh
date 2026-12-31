# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 8. a StatefulSet: pods db-0..2 started in order, each with its own
# name in DNS under a headless service; scaled down from the top
cat <<'YAML' | k apply -f - >/dev/null
apiVersion: v1
kind: Service
metadata: {name: db}
spec:
  clusterIP: None
  selector: {app: db}
  ports: [{port: 8080}]
---
apiVersion: apps/v1
kind: StatefulSet
metadata: {name: db}
spec:
  serviceName: db
  replicas: 3
  selector: {matchLabels: {app: db}}
  template:
    metadata: {labels: {app: db}}
    spec:
      terminationGracePeriodSeconds: 2
      containers:
      - name: c
        image: mirror.gcr.io/library/busybox:1.36
        command: [sh, -c, 'mkdir -p /www && hostname > /www/index.html && exec httpd -f -p 8080 -h /www']
YAML
k rollout status sts/db --timeout=240s >/dev/null || dump "the statefulset"
for i in 0 1 2; do
	until_ok 60 "db-$i by name" "[ \"\$(kubectl --kubeconfig $kc exec client -- wget -q -T 2 -O - http://db-$i.db.default.svc.cluster.local:8080/)\" = db-$i ]"
done
k scale sts/db --replicas=1 >/dev/null
until_ok 120 "db scaled down to db-0" "[ \"\$(kubectl --kubeconfig $kc get pods -l app=db --no-headers -o custom-columns=N:.metadata.name | tr '\n' ' ')\" = 'db-0 ' ]"
k delete sts/db svc/db >/dev/null
say "a statefulset: ordered pods with stable names"
