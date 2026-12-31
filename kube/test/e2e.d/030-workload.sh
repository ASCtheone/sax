# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 3. the workload, applied with sax k
cat >"$work/web.yaml" <<'EOF'
apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec:
  replicas: 4
  selector: {matchLabels: {app: web, variant: ctr}}
  template:
    metadata: {labels: {app: web, variant: ctr}}
    spec:
      containers:
      - name: web
        image: mirror.gcr.io/library/busybox:1.37
        command: [sh, -c, 'mkdir -p /www && hostname > /www/index.html && echo started && exec httpd -f -p 8080 -h /www']
        ports: [{containerPort: 8080}]
---
apiVersion: v1
kind: Service
metadata: {name: web}
spec:
  selector: {app: web}
  ports: [{port: 80, targetPort: 8080}]
EOF
if [ -n "${VM:-}" ]; then
	cat >>"$work/web.yaml" <<'EOF'
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: web-vm}
spec:
  replicas: 2
  selector: {matchLabels: {app: web, variant: vm}}
  template:
    metadata: {labels: {app: web, variant: vm}}
    spec:
      runtimeClassName: saxvm
      containers:
      - name: web
        image: mirror.gcr.io/library/busybox:1.37
        command: [sh, -c, 'mkdir -p /www && hostname > /www/index.html && exec httpd -f -p 8080 -h /www']
EOF
fi
docker cp "$work/web.yaml" "$(node 1):/root/web.yaml"
sk apply -f /root/web.yaml || dump "sax k apply"
k rollout status deploy/web --timeout=240s || dump "web's rollout"
[ -z "${VM:-}" ] || k rollout status deploy/web-vm --timeout=300s || dump "web-vm's rollout"
spread=$(k get pods -l variant=ctr -o jsonpath='{range .items[*]}{.spec.nodeName}{"\n"}{end}' | sort -u | wc -l)
[ "$spread" = 3 ] || dump "web's 4 pods are on $spread nodes, not 3"
say "web spread over the 3 nodes"
