#!/bin/sh
# Runs sax k server and drives it with a real kubectl: what it supports so
# far (Namespaces, ConfigMaps, Pods, Deployments and ReplicaSets: create,
# apply, patch, scale, get, watch, delete; rollouts by the controllers).
#   kube/test/kubectl-e2e.sh SAX_K_BINARY [WORKDIR]
set -eu
bin=${1:?usage: kubectl-e2e.sh SAX_K_BINARY [WORKDIR]}
work=${2:-$(mktemp -d)}
port=${PORT:-16443}
mkdir -p "$work"
"$bin" k server --listen "127.0.0.1:$port" --data-dir "$work/data" >"$work/server.log" 2>&1 &
pid=$!
kpid=
whpid=
here=$(cd "$(dirname "$0")" && pwd)
trap 'kill $pid $kpid $whpid 2>/dev/null || true' EXIT
i=0
until "$bin" k kubeconfig --data-dir "$work/data" >"$work/kubeconfig" 2>/dev/null && curl -fsk "https://127.0.0.1:$port/readyz" >/dev/null 2>&1; do
	i=$((i + 1))
	[ $i -lt 50 ] || { cat "$work/server.log"; exit 1; }
	sleep 0.2
done
export KUBECONFIG="$work/kubeconfig"
fail() { echo "kubectl-e2e: $*" >&2; cat "$work/server.log" >&2; exit 1; }
check() { # check WANT CMD...: CMD's output contains WANT
	want=$1
	shift
	out=$("$@" 2>&1) || fail "$* failed: $out"
	case $out in *"$want"*) ;; *) fail "$*: want \"$want\" in: $out" ;; esac
}
eventually() { # eventually WANT CMD...: CMD's output comes to contain WANT
	want=$1
	shift
	n=0
	until out=$("$@" 2>&1) && case $out in *"$want"*) true ;; *) false ;; esac; do
		n=$((n + 1))
		[ $n -lt 100 ] || fail "$*: want \"$want\", last: $out"
		sleep 0.3
	done
}
# kubelet NS: until k1's node agent, mark NS's pending pods that are
# bound to a node running and ready, and finish deleting terminating ones,
# as the node would
kubelet() {
	ip=2
	beat=0
	while :; do
		# node-1's heartbeat, as a kubelet renews its lease: else the node
		# goes NotReady 40s in, however long the steps before take
		if [ "$beat" -le 0 ]; then
			kubectl apply -f - >/dev/null 2>&1 <<LEASE || true
apiVersion: coordination.k8s.io/v1
kind: Lease
metadata: {name: node-1, namespace: kube-node-lease}
spec: {holderIdentity: node-1, leaseDurationSeconds: 40, renewTime: "$(date -u +%Y-%m-%dT%H:%M:%S.000000Z)"}
LEASE
			beat=30
		fi
		beat=$((beat - 1))
		for p in $(kubectl -n "$1" get pods -o 'jsonpath={range .items[?(@.metadata.deletionTimestamp)]}{.metadata.name}{" "}{end}' 2>/dev/null); do
			kubectl -n "$1" delete pod "$p" --grace-period=0 --force >/dev/null 2>&1 || true
		done
		now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
		for pn in $(kubectl -n "$1" get pods -o 'jsonpath={range .items[?(@.status.phase=="Pending")]}{.metadata.name}={.spec.nodeName}{" "}{end}' 2>/dev/null); do
			p=${pn%%=*}
			[ -n "${pn#*=}" ] || continue
			kubectl -n "$1" patch pod "$p" --subresource=status --type=merge \
				-p "{\"status\":{\"phase\":\"Running\",\"podIP\":\"10.244.0.$ip\",\"conditions\":[{\"type\":\"Ready\",\"status\":\"True\",\"lastTransitionTime\":\"$now\"}]}}" >/dev/null 2>&1 || true
			ip=$((ip + 1))
		done
		sleep 0.3
	done
}

check 'Server Version: v1.37.0-sax.' kubectl version
check kube-system kubectl get ns
check 'namespace/demo created' kubectl create ns demo
check 'configmap/app created' kubectl -n demo create configmap app --from-literal=a=1
cat >"$work/cm.yaml" <<'YAML'
apiVersion: v1
kind: ConfigMap
metadata:
  name: web
  namespace: demo
  labels: {tier: front}
data:
  index: hello
YAML
check 'configmap/web created' kubectl apply -f "$work/cm.yaml"
sed 's/hello/world/' "$work/cm.yaml" >"$work/cm2.yaml"
check 'configmap/web configured' kubectl apply -f "$work/cm2.yaml"
check 'configmap/web unchanged' kubectl apply -f "$work/cm2.yaml"
check world kubectl -n demo get cm web -o 'jsonpath={.data.index}'
check 'configmap/app patched' kubectl -n demo patch cm app -p '{"data":{"b":"2"}}'
check 'configmap/app patched' kubectl -n demo patch cm app --type=merge -p '{"data":{"a":null}}'
check 'configmap/app patched' kubectl -n demo patch cm app --type=json -p '[{"op":"add","path":"/data/c","value":"3"}]'
check '{"b":"2","c":"3"}' kubectl -n demo get cm app -o 'jsonpath={.data}'
check 'web    1' kubectl -n demo get cm -l tier=front
check 'unknown field "bogus"' sh -c "printf 'apiVersion: v1\nkind: ConfigMap\nmetadata: {name: s, namespace: demo}\nbogus: 1\n' | kubectl apply -f - 2>&1 || true"
# kubectl explain reads /openapi/v3: a built-in kind's nested fields
check 'FIELD: containers <[]Container>' kubectl explain pod.spec.containers
check 'imagePullPolicy	<string>' kubectl explain pod.spec.containers
check 'GROUP:      apps' kubectl explain deployments.spec.strategy
check 'ConfigMap holds configuration data' kubectl explain configmap
check '(server dry run)' kubectl -n demo create cm dry --dry-run=server
check 'not found' sh -c 'kubectl -n demo get cm dry 2>&1 || true'
kubectl -n demo get cm -w --output-watch-events -o json >"$work/watch.txt" 2>&1 &
wpid=$!
sleep 1
kubectl -n demo create cm w >/dev/null
kubectl -n demo delete cm w >/dev/null
sleep 1
kill $wpid 2>/dev/null || true
check 'DELETED' cat "$work/watch.txt"
# server-side apply: managedFields kept, conflicts between managers,
# --force-conflicts, and the upgrade from client-side apply
printf 'apiVersion: v1\nkind: ConfigMap\nmetadata: {name: ssa, namespace: demo}\ndata: {owner: kubectl}\n' >"$work/ssa.yaml"
sed 's/owner: kubectl/owner: other/' "$work/ssa.yaml" >"$work/ssa2.yaml"
check 'configmap/ssa serverside-applied' kubectl apply --server-side -f "$work/ssa.yaml"
check 'manager: kubectl' kubectl -n demo get cm ssa -o yaml --show-managed-fields
check 'hidden' sh -c 'kubectl -n demo get cm ssa -o yaml | grep -q managedFields && echo shown || echo hidden'
check 'conflict with "kubectl"' sh -c "kubectl apply --server-side --field-manager=other -f '$work/ssa2.yaml' 2>&1 || true"
check 'configmap/ssa serverside-applied' kubectl apply --server-side --field-manager=other --force-conflicts -f "$work/ssa2.yaml"
check 'other' kubectl -n demo get cm ssa -o 'jsonpath={.data.owner}'
check 'configmap/web serverside-applied' kubectl apply --server-side -f "$work/cm2.yaml"
check 'kubectl Apply' kubectl -n demo get cm web -o 'jsonpath={range .metadata.managedFields[*]}{.manager} {.operation}{"\n"}{end}'
# a node (registered as k1's agent will), the scheduler, and workloads:
# the controllers roll them out, the stand-in kubelet readies their pods
cat >"$work/node.yaml" <<'YAML'
apiVersion: v1
kind: Node
metadata:
  name: node-1
  labels: {node-role.kubernetes.io/worker: ""}
status:
  conditions: [{type: Ready, status: "True"}]
  allocatable: {cpu: "2", memory: 2Gi, pods: "20"}
  nodeInfo: {kubeletVersion: v1.37.0-sax.e2e}
YAML
check 'node/node-1 created' kubectl apply -f "$work/node.yaml"
check 'node-1   Ready    worker' kubectl get nodes
kubelet demo &
kpid=$!
check 'deployment.apps/web created' kubectl -n demo create deployment web --image=nginx:1.27 --replicas=2
check 'successfully rolled out' kubectl -n demo rollout status deploy/web --timeout=60s
check 'deployment.apps/web scaled' kubectl -n demo scale deploy web --replicas=3
check 'successfully rolled out' kubectl -n demo rollout status deploy/web --timeout=60s
check '3/3' kubectl -n demo get deploy web
check 'node-1' kubectl -n demo get pods -o wide
# events (k8.1): the scheduler's and the controllers', in kubectl get
# events, describe and events --for, and through events.k8s.io/v1
eventually 'Scheduled' kubectl -n demo get events
check 'LAST SEEN' sh -c 'kubectl -n demo get events | head -n 1'
eventually 'ScalingReplicaSet' kubectl -n demo get events
eventually 'SuccessfulCreate' kubectl -n demo get events
check 'replicaset/web-' kubectl -n demo get events --field-selector reason=SuccessfulCreate
evpod=$(kubectl -n demo get pods -l app=web -o 'jsonpath={.items[0].metadata.name}')
eventually "Successfully assigned demo/$evpod to node-1" kubectl -n demo describe pod "$evpod"
check 'default-scheduler' kubectl -n demo describe pod "$evpod"
check 'Scheduled' kubectl -n demo events --for "pod/$evpod"
check 'ScalingReplicaSet' kubectl -n demo events --for deployment/web
check 'default-scheduler' kubectl -n demo get events.v1.events.k8s.io --field-selector "regarding.name=$evpod,reason=Scheduled" -o 'jsonpath={.items[0].reportingController}'
check "Successfully assigned demo/$evpod" kubectl -n demo get events.v1.events.k8s.io --field-selector "regarding.name=$evpod" -o 'jsonpath={.items[*].note}'
check 'deployment.apps/web image updated' kubectl -n demo set image deploy/web nginx=nginx:1.28
check 'successfully rolled out' kubectl -n demo rollout status deploy/web --timeout=60s
check '3 nginx:1.28' kubectl -n demo get deploy web -o 'jsonpath={.spec.replicas} {.spec.template.spec.containers[0].image}'
eventually 'nginx:1.28 nginx:1.28 nginx:1.28 .' kubectl -n demo get pods -l app=web -o 'jsonpath={range .items[*]}{.spec.containers[0].image}{" "}{end}.'
check '2         <none>' kubectl -n demo rollout history deploy/web
check 'deployment.apps/web rolled back' kubectl -n demo rollout undo deploy/web
check 'successfully rolled out' kubectl -n demo rollout status deploy/web --timeout=60s
check '3 nginx:1.27' kubectl -n demo get deploy web -o 'jsonpath={.metadata.annotations.deployment\.kubernetes\.io/revision} {.spec.template.spec.containers[0].image}'
check 'deployment.apps/web restarted' kubectl -n demo rollout restart deploy/web
check 'successfully rolled out' kubectl -n demo rollout status deploy/web --timeout=60s
check 'deployment.apps/web paused' kubectl -n demo rollout pause deploy/web
kubectl -n demo set image deploy/web nginx=nginx:1.29 >/dev/null
check '3' sh -c 'kubectl -n demo get rs -o name | wc -l'
check 'deployment.apps/web resumed' kubectl -n demo rollout resume deploy/web
check 'successfully rolled out' kubectl -n demo rollout status deploy/web --timeout=60s
check 'deployment.apps/web scaled' kubectl -n demo scale deploy web --replicas=1
eventually '1' sh -c 'kubectl -n demo get pods -l app=web -o name | wc -l'
check 'replicaset.apps/web-' kubectl -n demo get all
check 'deployment.apps "web" deleted' kubectl -n demo delete deploy web
eventually 'No resources found' kubectl -n demo get rs,pods -l app=web
check 'deployment.apps/keep created' kubectl -n demo create deployment keep --image=nginx:1.27
check 'successfully rolled out' kubectl -n demo rollout status deploy/keep --timeout=60s
check 'deployment.apps "keep" deleted' kubectl -n demo delete deploy keep --cascade=orphan
sleep 1
check 'keep-' kubectl -n demo get rs -l app=keep
eventually '10.244.0.0/24' kubectl get node node-1 -o 'jsonpath={.spec.podCIDR}'
check 'node/node-1 cordoned' kubectl cordon node-1
check 'Ready,SchedulingDisabled' kubectl get nodes
check 'pod/box created' kubectl -n demo run box --image=busybox -- sleep 3600
eventually '1 node(s) were unschedulable' kubectl -n demo get pod box -o 'jsonpath={.status.conditions[0].message}'
check 'node/node-1 uncordoned' kubectl uncordon node-1
eventually 'node-1' kubectl -n demo get pod box -o 'jsonpath={.spec.nodeName}'
check 'service/box exposed' kubectl -n demo expose pod box --port 80 --target-port 8080 --type NodePort
check '10.96.0.' kubectl -n demo get svc box -o 'jsonpath={.spec.clusterIP}'
check '80:3' kubectl -n demo get svc box
eventually 'IPv4          8080    10.244.0.' kubectl -n demo get endpointslices -l kubernetes.io/service-name=box
check 'service/db created' kubectl -n demo create service clusterip db --clusterip=None
check 'already allocated' sh -c "kubectl -n demo create service nodeport dup --tcp=80 --node-port=\$(kubectl -n demo get svc box -o 'jsonpath={.spec.ports[0].nodePort}') 2>&1 || true"

check 'replicaset.apps/keep-' kubectl -n demo get all
check 'secret/creds created' kubectl -n demo create secret generic creds --from-literal=user=admin
check 'Opaque   1' kubectl -n demo get secret creds
check 'YWRtaW4=' kubectl -n demo get secret creds -o 'jsonpath={.data.user}'
check 'pod "box" deleted' kubectl -n demo delete pod box
check 'saxvm   saxvm' kubectl get runtimeclass
check 'pod/micro created' kubectl -n demo run micro --image=nginx --overrides='{"spec":{"runtimeClassName":"saxvm"}}'
check '64Mi' kubectl -n demo get pod micro -o 'jsonpath={.spec.overhead.memory}'
eventually "didn't match Pod's node affinity/selector" kubectl -n demo get pod micro -o 'jsonpath={.status.conditions[0].message}'
check 'RuntimeClass "nope" not found' sh -c "kubectl -n demo run nope --image=nginx --overrides='{\"spec\":{\"runtimeClassName\":\"nope\"}}' 2>&1 || true"
check metrics.k8s.io/v1beta1 kubectl api-versions
check 'deployment.apps/auto created' kubectl -n demo create deployment auto --image=nginx
check 'horizontalpodautoscaler.autoscaling/auto autoscaled' kubectl -n demo autoscale deploy auto --min=1 --max=3 --cpu-percent=50 # --cpu=50% from kubectl 1.34
check 'cpu: <unknown>/50%' kubectl -n demo get hpa auto
check '"targetCPUUtilizationPercentage": 50' kubectl -n demo get horizontalpodautoscalers.v1.autoscaling auto -o json
eventually FailedGetResourceMetric kubectl -n demo get hpa auto -o 'jsonpath={.status.conditions[*].reason}'
# RBAC: the admin may do anything; alice, only what a binding grants
check yes kubectl auth can-i '*' '*' --all-namespaces
check no sh -c 'kubectl auth can-i list pods -n demo --as=alice 2>&1 || true'
check 'role.rbac.authorization.k8s.io/pod-reader created' kubectl -n demo create role pod-reader --verb=get,list --resource=pods,pods/log
check 'rolebinding.rbac.authorization.k8s.io/alice-reads created' kubectl -n demo create rolebinding alice-reads --role=pod-reader --user=alice
eventually yes kubectl auth can-i list pods -n demo --as=alice
check no sh -c 'kubectl auth can-i delete pods -n demo --as=alice 2>&1 || true'
check no sh -c 'kubectl auth can-i list pods -n default --as=alice 2>&1 || true'
check 'Forbidden' sh -c 'kubectl -n demo get secrets --as=alice 2>&1 || true'
check 'pods' kubectl auth can-i --list -n demo --as=alice
check 'alice' kubectl auth whoami --as=alice
# alice may make roles, but none granting more than she holds
check 'role.rbac.authorization.k8s.io/role-maker created' kubectl -n demo create role role-maker --verb=create --resource=roles.rbac.authorization.k8s.io
check 'rolebinding.rbac.authorization.k8s.io/role-makers created' kubectl -n demo create rolebinding role-makers --role=role-maker --group=role-makers
eventually yes kubectl auth can-i create roles -n demo --as=alice --as-group=role-makers
check 'role.rbac.authorization.k8s.io/less created' kubectl -n demo create role less --verb=get --resource=pods --as=alice --as-group=role-makers
check 'attempting to grant RBAC permissions not currently held' sh -c 'kubectl -n demo create role more --verb=delete --resource=pods --as=alice --as-group=role-makers 2>&1 || true'
check 'cluster-admin' kubectl get clusterrolebinding cluster-admin
eventually 'secrets' kubectl get clusterrole edit -o 'jsonpath={.rules[*].resources}'
# service account tokens: kubectl create token, used with nothing else
check 'serviceaccount/robot created' kubectl -n demo create serviceaccount robot
token=$(kubectl -n demo create token robot --duration=10m) || fail "create token"
server=$(kubectl config view --minify -o 'jsonpath={.clusters[0].cluster.server}')
tk="kubectl --kubeconfig=/dev/null --server=$server --insecure-skip-tls-verify --token=$token"
check 'system:serviceaccount:demo:robot' $tk auth whoami
check 'Forbidden' sh -c "$tk -n demo get pods 2>&1 || true"
check 'rolebinding.rbac.authorization.k8s.io/robot-reads created' kubectl -n demo create rolebinding robot-reads --role=pod-reader --serviceaccount=demo:robot
eventually 'No resources found' sh -c "$tk -n demo get pods -l app=nothing 2>&1"
check 'must be logged in' sh -c "kubectl --kubeconfig=/dev/null --server=$server --insecure-skip-tls-verify --token=${token}x get ns 2>&1 || true"
check 'must be logged in' sh -c "kubectl -n demo delete serviceaccount robot >/dev/null && $tk auth whoami 2>&1 || true"
# every namespace has the cluster's CA, and pods mount a token, the CA and their namespace
eventually 'BEGIN CERTIFICATE' kubectl -n demo get configmap kube-root-ca.crt -o 'jsonpath={.data.ca\.crt}'
check 'pod/tokpod created' kubectl -n demo run tokpod --image=busybox -- sleep 3600
check 'default' kubectl -n demo get pod tokpod -o 'jsonpath={.spec.serviceAccountName}'
check '/var/run/secrets/kubernetes.io/serviceaccount' kubectl -n demo get pod tokpod -o 'jsonpath={.spec.containers[0].volumeMounts[*].mountPath}'
check 'kube-root-ca.crt' kubectl -n demo get pod tokpod -o 'jsonpath={.spec.volumes[*].projected.sources[*].configMap.name}'
# TokenReview, issuer discovery, and a legacy token Secret
check 'serviceaccount/reviewer created' kubectl -n demo create serviceaccount reviewer
rtoken=$(kubectl -n demo create token reviewer) || fail "create token"
cat >"$work/review.yaml" <<YAML
apiVersion: authentication.k8s.io/v1
kind: TokenReview
spec: {token: "$rtoken"}
YAML
check 'true system:serviceaccount:demo:reviewer' kubectl create -f "$work/review.yaml" -o 'jsonpath={.status.authenticated} {.status.user.username}'
sed "s/$rtoken/forged/" "$work/review.yaml" >"$work/forged.yaml"
check 'not a token this cluster issued' kubectl create -f "$work/forged.yaml" -o 'jsonpath={.status.error}'
check '"issuer":"https://kubernetes.default.svc.cluster.local"' kubectl get --raw /.well-known/openid-configuration
check '"jwks_uri":"https://kubernetes.default.svc.cluster.local/openid/v1/jwks"' kubectl get --raw /.well-known/openid-configuration
check '"kty":"EC"' kubectl get --raw /openid/v1/jwks
cat >"$work/legacy.yaml" <<'YAML'
apiVersion: v1
kind: Secret
metadata:
  name: reviewer-token
  annotations: {kubernetes.io/service-account.name: reviewer}
type: kubernetes.io/service-account-token
YAML
check 'secret/reviewer-token created' kubectl -n demo apply -f "$work/legacy.yaml"
ltoken=$(kubectl -n demo get secret reviewer-token -o 'jsonpath={.data.token}' | base64 -d) || fail "the legacy token"
check 'system:serviceaccount:demo:reviewer' kubectl --kubeconfig=/dev/null --server="$server" --insecure-skip-tls-verify --token="$ltoken" auth whoami
check 'serviceaccount "reviewer" deleted' kubectl -n demo delete serviceaccount reviewer
eventually 'NotFound' sh -c 'kubectl -n demo get secret reviewer-token 2>&1 || true'
# a node reads only what its own pods use (the Node authorizer)
check yes kubectl auth can-i list pods --as=system:node:k1 --as-group=system:nodes
check no sh -c 'kubectl -n demo auth can-i get secrets --as=system:node:k1 --as-group=system:nodes 2>&1 || true'
check no sh -c 'kubectl auth can-i create pods -n demo --as=system:node:k1 --as-group=system:nodes 2>&1 || true'
# custom resources: a CRD with a schema, status and scale, and printer
# columns; its objects applied, read, patched, scaled and deleted, as
# kubectl does them; deleting the CRD deletes them and the kind
cat >"$work/crd.yaml" <<'YAML'
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.com
spec:
  group: example.com
  scope: Namespaced
  names: {plural: widgets, singular: widget, kind: Widget, shortNames: [wd]}
  versions:
  - name: v1
    served: true
    storage: true
    schema:
      openAPIV3Schema:
        type: object
        properties:
          spec:
            type: object
            x-kubernetes-validations:
            - {rule: "!has(self.replicas) || self.replicas <= 100", message: at most 100 replicas}
            properties:
              replicas: {type: integer, minimum: 0}
              size: {type: string, default: small}
              selector: {type: string}
          status:
            type: object
            properties:
              replicas: {type: integer}
    subresources:
      status: {}
      scale: {specReplicasPath: .spec.replicas, statusReplicasPath: .status.replicas, labelSelectorPath: .spec.selector}
    additionalPrinterColumns:
    - {name: Size, type: string, jsonPath: .spec.size}
    - {name: Replicas, type: integer, jsonPath: .spec.replicas}
    - {name: Age, type: date, jsonPath: .metadata.creationTimestamp}
YAML
check 'customresourcedefinition.apiextensions.k8s.io/widgets.example.com created' kubectl apply -f "$work/crd.yaml"
check 'condition met' kubectl wait --for condition=established crd/widgets.example.com --timeout=30s
check 'widgets.example.com' kubectl get crd
# kubectl explain reads the CRD's schema from /openapi/v3 (and /openapi/v2
# carries it), and --validate=strict has the server refuse unknown fields
eventually 'FIELD: spec <Object>' kubectl explain widgets.spec
check 'replicas	<integer>' kubectl explain widgets.spec
check 'com.example.v1.Widget' sh -c "kubectl get --raw /openapi/v2 | grep -o com.example.v1.Widget | head -1"
check 'unknown field "spec.bogus"' sh -c "printf 'apiVersion: example.com/v1\nkind: Widget\nmetadata: {name: strict}\nspec: {bogus: 1}\n' | kubectl -n demo apply --validate=strict -f - 2>&1 || true"
eventually 'v1.example.com' kubectl get apiservices
cat >"$work/widget.yaml" <<'YAML'
apiVersion: example.com/v1
kind: Widget
metadata: {name: w1}
spec: {replicas: 1, selector: app=w1}
YAML
check 'widget.example.com/w1 created' kubectl -n demo apply -f "$work/widget.yaml"
check 'NAME   SIZE    REPLICAS   AGE' kubectl -n demo get widgets
check 'w1     small   1' kubectl -n demo get wd
check 'widget.example.com/w1 unchanged' kubectl -n demo apply -f "$work/widget.yaml"
sed 's/replicas: 1/replicas: 2/' "$work/widget.yaml" >"$work/widget2.yaml"
check 'widget.example.com/w1 configured' kubectl -n demo apply -f "$work/widget2.yaml"
check 'widget.example.com/w1 patched' kubectl -n demo patch widget w1 --type=merge -p '{"spec":{"size":"large"}}'
check 'large 2' kubectl -n demo get widget w1 -o 'jsonpath={.spec.size} {.spec.replicas}'
check 'widget.example.com/w1 scaled' kubectl -n demo scale widget w1 --replicas=4
check '4' kubectl -n demo get widget w1 -o 'jsonpath={.spec.replicas}'
check 'unknown field "spec.bogus"' sh -c "kubectl -n demo patch widget w1 --type=merge -p '{\"spec\":{\"bogus\":1}}' 2>&1 || true"
check 'Invalid value' sh -c "kubectl -n demo patch widget w1 --type=merge -p '{\"spec\":{\"replicas\":-1}}' 2>&1 || true"
# the CRD's CEL rule refuses a bad widget, and a rule that doesn't compile
check 'at most 100 replicas' sh -c "kubectl -n demo patch widget w1 --type=merge -p '{\"spec\":{\"replicas\":101}}' 2>&1 || true"
check 'compilation failed' sh -c "kubectl patch crd widgets.example.com --type=json -p '[{\"op\":\"replace\",\"path\":\"/spec/versions/0/schema/openAPIV3Schema/properties/spec/x-kubernetes-validations/0/rule\",\"value\":\"self.nope > 1\"}]' 2>&1 || true"
check 'widget.example.com "w1" deleted' kubectl -n demo delete widget w1
kubectl -n demo apply -f "$work/widget.yaml" >/dev/null
printf 'apiVersion: example.com/v1\nkind: Widget\nmetadata: {name: w2}\nspec: {replicas: 1}\n' >"$work/w2.yaml"
check 'widget.example.com/w2 serverside-applied' kubectl -n demo apply --server-side -f "$work/w2.yaml"
check 'small 1' kubectl -n demo get widget w2 -o 'jsonpath={.spec.size} {.spec.replicas}'
check 'conflict with "kubectl"' sh -c "sed 's/replicas: 1/replicas: 3/' '$work/w2.yaml' | kubectl -n demo apply --server-side --field-manager=other -f - 2>&1 || true"
check 'widget.example.com/w2 serverside-applied' sh -c "sed 's/replicas: 1/replicas: 3/' '$work/w2.yaml' | kubectl -n demo apply --server-side --field-manager=other --force-conflicts -f -"
check '3' kubectl -n demo get widget w2 -o 'jsonpath={.spec.replicas}'
# a Deployment applied server-side: its controller's status writes are
# recorded beside the appliers
cat >"$work/ssa-deploy.yaml" <<'YAML'
apiVersion: apps/v1
kind: Deployment
metadata: {name: ssa-web, namespace: demo}
spec:
  replicas: 1
  selector: {matchLabels: {app: ssa-web}}
  template:
    metadata: {labels: {app: ssa-web}}
    spec: {containers: [{name: nginx, image: nginx:1.27}]}
YAML
check 'deployment.apps/ssa-web serverside-applied' kubectl apply --server-side -f "$work/ssa-deploy.yaml"
sed 's/replicas: 1/replicas: 2/' "$work/ssa-deploy.yaml" >"$work/ssa-deploy2.yaml"
check 'conflict with "kubectl"' sh -c "kubectl apply --server-side --field-manager=scaler -f '$work/ssa-deploy2.yaml' 2>&1 || true"
check 'deployment.apps/ssa-web serverside-applied' kubectl apply --server-side --field-manager=scaler --force-conflicts -f "$work/ssa-deploy2.yaml"
eventually 'status' kubectl -n demo get deploy ssa-web -o 'jsonpath={.metadata.managedFields[*].subresource}'
check 'customresourcedefinition.apiextensions.k8s.io "widgets.example.com" deleted' kubectl delete crd widgets.example.com
check 'NotFound' sh -c 'kubectl -n demo get widgets 2>&1 || true'
eventually 'gone' sh -c 'kubectl get --raw /openapi/v3 | grep -q example.com && echo there || echo gone'
# a ValidatingAdmissionPolicy and its binding refuse a deployment of
# more than 5 replicas
cat >"$work/vap.yaml" <<'YAML'
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata: {name: max-replicas}
spec:
  failurePolicy: Fail
  matchConstraints:
    resourceRules:
    - {apiGroups: [apps], apiVersions: [v1], operations: [CREATE, UPDATE], resources: [deployments]}
  validations:
  - {expression: "object.spec.replicas <= 5", message: replicas must be no more than 5}
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicyBinding
metadata: {name: max-replicas}
spec:
  policyName: max-replicas
  validationActions: [Deny]
YAML
check 'validatingadmissionpolicy.admissionregistration.k8s.io/max-replicas created' kubectl apply -f "$work/vap.yaml"
check 'max-replicas' kubectl get validatingadmissionpolicybindings
eventually "ValidatingAdmissionPolicy 'max-replicas' with binding 'max-replicas' denied request: replicas must be no more than 5" \
	sh -c 'kubectl -n demo create deployment big --image=nginx --replicas=6 --dry-run=server 2>&1 || true'
check 'deployment.apps/small created' kubectl -n demo create deployment small --image=nginx --replicas=2
check 'validatingadmissionpolicybinding.admissionregistration.k8s.io "max-replicas" deleted' kubectl delete validatingadmissionpolicybinding max-replicas
kubectl delete validatingadmissionpolicy max-replicas >/dev/null
# admission webhooks: a ValidatingWebhookConfiguration pointing at a URL
# webhook (kube/test/webhook, with a certificate made here) refuses a
# ConfigMap labelled deny=true in demo, and lets the others through
if command -v go >/dev/null && command -v openssl >/dev/null; then
	whport=${WEBHOOK_PORT:-18443}
	(cd "$here/.." && CGO_ENABLED=0 go build -o "$work/webhook" ./test/webhook) || fail "build the test webhook"
	openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=webhook-ca -addext basicConstraints=critical,CA:TRUE \
		-addext keyUsage=keyCertSign -keyout "$work/wh-ca.key" -out "$work/wh-ca.crt" 2>/dev/null || fail "the webhook's CA"
	openssl req -newkey rsa:2048 -nodes -subj /CN=webhook -keyout "$work/wh.key" -out "$work/wh.csr" 2>/dev/null
	printf 'subjectAltName=IP:127.0.0.1\nextendedKeyUsage=serverAuth\n' >"$work/wh.ext"
	openssl x509 -req -in "$work/wh.csr" -CA "$work/wh-ca.crt" -CAkey "$work/wh-ca.key" -CAcreateserial -days 1 \
		-extfile "$work/wh.ext" -out "$work/wh.crt" 2>/dev/null || fail "the webhook's certificate"
	"$work/webhook" --listen "127.0.0.1:$whport" --cert "$work/wh.crt" --key "$work/wh.key" >"$work/webhook.log" 2>&1 &
	whpid=$!
	cat >"$work/vwc.yaml" <<YAML
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata: {name: deny-labelled}
webhooks:
- name: deny.webhook.example.com
  clientConfig:
    url: https://127.0.0.1:$whport/validate
    caBundle: $(base64 <"$work/wh-ca.crt" | tr -d '\n')
  rules: [{operations: [CREATE], apiGroups: [""], apiVersions: [v1], resources: [configmaps]}]
  namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: demo}}
  sideEffects: None
  admissionReviewVersions: [v1]
  timeoutSeconds: 5
YAML
	printf 'apiVersion: v1\nkind: ConfigMap\nmetadata: {name: refused, namespace: demo, labels: {deny: "true"}}\n' >"$work/deny.yaml"
	check 'validatingwebhookconfiguration.admissionregistration.k8s.io/deny-labelled created' kubectl apply -f "$work/vwc.yaml"
	check 'deny-labelled   1' kubectl get validatingwebhookconfigurations
	# the servers' webhook cache follows the store: the first refusal may lag
	eventually 'denied the request' sh -c "kubectl apply --dry-run=server -f $work/deny.yaml 2>&1 || true"
	check 'refused by the test webhook' sh -c "kubectl apply -f $work/deny.yaml 2>&1 || true"
	check 'NotFound' sh -c 'kubectl -n demo get cm refused 2>&1 || true'
	check 'configmap/allowed created' kubectl -n demo create configmap allowed --from-literal=a=1
	check 'deleted' kubectl delete validatingwebhookconfiguration deny-labelled
	eventually 'configmap/refused created' sh -c "kubectl apply -f $work/deny.yaml 2>&1 || true"
	kill $whpid 2>/dev/null || true
	wait $whpid 2>/dev/null || true
else
	echo "kubectl-e2e: no go or openssl: skipping the admission webhook"
fi
# the rest of kube-apiserver's built-in API surface (k8.2), discovered
# through aggregated discovery
api=$(kubectl api-resources 2>&1) || fail "api-resources: $api"
for r in volumeattachments priorityclasses resourceslices certificatesigningrequests flowschemas servicecidrs \
	replicationcontrollers apiservices; do
	case $api in *"$r"*) ;; *) fail "api-resources lacks $r: $api" ;; esac
done
cat >"$work/surface.yaml" <<EOF
apiVersion: storage.k8s.io/v1
kind: VolumeAttachment
metadata: {name: va-e2e}
spec: {attacher: csi.example.com, nodeName: node-1, source: {persistentVolumeName: pv-e2e}}
---
apiVersion: scheduling.k8s.io/v1
kind: PriorityClass
metadata: {name: high-e2e}
value: 1000
---
apiVersion: resource.k8s.io/v1
kind: ResourceSlice
metadata: {name: slice-e2e}
spec: {driver: gpu.example.com, nodeName: node-1, pool: {name: node-1, resourceSliceCount: 1}, devices: [{name: gpu-0}]}
EOF
check 'volumeattachment.storage.k8s.io/va-e2e created' kubectl create -f "$work/surface.yaml"
check 'csi.example.com' kubectl get volumeattachment va-e2e
check '1000' kubectl get priorityclass high-e2e -o 'jsonpath={.value}'
check 'system-node-critical' kubectl get priorityclass
check 'gpu.example.com' kubectl get resourceslice slice-e2e
check 'deleted' kubectl delete -f "$work/surface.yaml"
check 'Local' kubectl get apiservices v1.apps
kill $kpid 2>/dev/null || true
wait $kpid 2>/dev/null || true
check 'namespace "demo" deleted' kubectl delete ns demo
check 'No resources found' kubectl get cm -A --field-selector metadata.name!=kube-root-ca.crt
check 'forbidden' sh -c 'kubectl delete ns default 2>&1 || true'
echo "kubectl-e2e: ok"
