# ecosystem-smoke.sh's Argo CD steps (sourced: check, eventually, work,
# pf, the versions and marks are its).

argo_cd() {
	manifest=https://raw.githubusercontent.com/argoproj/argo-cd/$argo_version/manifests/install.yaml
	check "Argo CD $argo_version: download its install manifest" "" \
		curl -fsSL --retry 5 -o "$work/argocd.yaml" "$manifest" || return 0
	kubectl create namespace argocd >/dev/null 2>&1
	# As Argo CD's docs say: client-side apply's last-applied annotation
	# is too big for the ApplicationSet CRD
	if ! check "Argo CD: kubectl apply --server-side" "$xfail_ssa" \
		kubectl apply -n argocd --server-side --force-conflicts -f "$work/argocd.yaml"; then
		check "Argo CD: kubectl create (instead)" "" argo_create || return 0
	fi
	check "Argo CD: its workloads ready" "" argo_ready || return 0
	check "Argo CD: log in through its API" "" argo_login || return 0
	check "Argo CD: an Application created through its API" "" argo_create_app || return 0
	# guestbook's image (gb-frontend:v5) is amd64 only: on arm64 nodes it
	# syncs but stays Progressing
	arch_mark=
	[ "${ARCH:-amd64}" = amd64 ] || arch_mark="the guestbook's image is amd64 only"
	check "Argo CD: the guestbook synced and healthy" "$arch_mark" eventually 300 argo_synced
	check "Argo CD: the guestbook's pod runs" "$arch_mark" \
		kubectl -n guestbook wait --for=condition=Available deployment/guestbook-ui --timeout=3m
}

# argo_synced: the guestbook Synced and Healthy (else its state and why)
argo_synced() {
	state=$(kubectl -n argocd get application guestbook \
		-o jsonpath='{.status.sync.status} {.status.health.status} {.status.conditions[*].message}')
	case $state in "Synced Healthy"*) return 0 ;; esac
	echo "guestbook: $state" | cut -c1-300
	return 1
}

# argo_create: what server-side apply left out created, then all there
argo_create() {
	kubectl create -n argocd -f "$work/argocd.yaml" 2>&1 | grep -v AlreadyExists
	kubectl get -n argocd -f "$work/argocd.yaml" >/dev/null
}

argo_ready() {
	kubectl -n argocd wait --for=condition=Available deployment --all --timeout=10m &&
		kubectl -n argocd rollout status statefulset/argocd-application-controller --timeout=3m
}

# argo_login: a session token for admin (its initial password) in
# $work/token, through a port-forward to argocd-server
argo_login() {
	kubectl -n argocd port-forward svc/argocd-server 18080:443 >"$work/pf.log" 2>&1 &
	pf=$!
	eventually 30 curl -fsk -o /dev/null https://127.0.0.1:18080/healthz || return 1
	password=$(kubectl -n argocd get secret argocd-initial-admin-secret -o jsonpath='{.data.password}' | base64 -d) &&
		printf '{"username":"admin","password":"%s"}' "$password" |
		curl -fsk -H 'Content-Type: application/json' -d @- https://127.0.0.1:18080/api/v1/session |
			python3 -c 'import json, sys; print(json.load(sys.stdin)["token"])' >"$work/token" &&
		[ -s "$work/token" ]
}

argo_create_app() {
	cat <<EOF | curl -fsk -H "Authorization: Bearer $(cat "$work/token")" -H 'Content-Type: application/json' \
		-d @- https://127.0.0.1:18080/api/v1/applications
{"metadata": {"name": "guestbook", "namespace": "argocd"},
 "spec": {"project": "default",
  "source": {"repoURL": "$examples", "targetRevision": "$examples_rev", "path": "guestbook"},
  "destination": {"server": "https://kubernetes.default.svc", "namespace": "guestbook"},
  "syncPolicy": {"automated": {}, "syncOptions": ["CreateNamespace=true"]}}}
EOF
}
