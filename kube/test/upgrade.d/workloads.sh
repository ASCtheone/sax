# shellcheck shell=sh
# sourced by upgrade.sh, on the old release: in namespace upg, a
# Deployment (3 pods answering their names) behind a node-port Service,
# a StatefulSet whose claim holds a stamp, a Secret, a ConfigMap (and
# one the probe writes); a CRD with an object, and a ServiceAccount
# bound to a Role, where the old release serves them (has_crd, has_rbac:
# else after.sh makes them on the new one). Sets np, the node port.
k create namespace upg >/dev/null || dump "namespace upg"
k -n upg create configmap probe >/dev/null
k -n upg create configmap conf --from-literal=colour=blue >/dev/null
k -n upg create secret generic s --from-literal=password=upgrade-me >/dev/null
cat <<'YAML' | k -n upg apply -f - >/dev/null || dump "the workloads"
apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec:
  replicas: 3
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      containers:
      - name: c
        image: mirror.gcr.io/library/busybox:1.37
        command: [sh, -c, 'mkdir -p /www && hostname > /www/index.html && exec httpd -f -p 8080 -h /www']
        env: [{name: COLOUR, valueFrom: {configMapKeyRef: {name: conf, key: colour}}}]
        volumeMounts: [{name: s, mountPath: /s}]
      volumes: [{name: s, secret: {secretName: s}}]
---
apiVersion: v1
kind: Service
metadata: {name: web}
spec:
  type: NodePort
  selector: {app: web}
  ports: [{port: 80, targetPort: 8080}]
---
apiVersion: apps/v1
kind: StatefulSet
metadata: {name: vol}
spec:
  serviceName: vol
  replicas: 1
  selector: {matchLabels: {app: vol}}
  template:
    metadata: {labels: {app: vol}}
    spec:
      terminationGracePeriodSeconds: 1
      containers:
      - name: c
        image: mirror.gcr.io/library/busybox:1.37
        command: [sh, -c, '[ -s /data/stamp ] || cat /proc/sys/kernel/random/uuid > /data/stamp; exec sleep 360000']
        volumeMounts: [{name: data, mountPath: /data}]
  volumeClaimTemplates:
  - metadata: {name: data}
    spec:
      accessModes: [ReadWriteOnce]
      resources: {requests: {storage: 64Mi}}
YAML
k -n upg rollout status deploy/web --timeout=240s >/dev/null || dump "deployment web"
k -n upg rollout status sts/vol --timeout=240s >/dev/null || dump "statefulset vol"
[ "$(k -n upg get pvc data-vol-0 -o jsonpath='{.status.phase}')" = Bound ] || dump "claim data-vol-0"
np=$(k -n upg get svc web -o jsonpath='{.spec.ports[0].nodePort}')
for n in $nodes; do
	until_ok 60 "node port $np on node-$n" "curl -fsS -m 2 http://$(ip_of "$n"):$np/"
done

# make_crd: the CRD gadgets.example.com and gadget g1 in upg
make_crd() {
	cat <<'YAML' | k apply -f - >/dev/null || dump "the CRD"
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: gadgets.example.com}
spec:
  group: example.com
  scope: Namespaced
  names: {plural: gadgets, kind: Gadget}
  versions:
  - name: v1
    served: true
    storage: true
    schema:
      openAPIV3Schema:
        type: object
        properties:
          spec: {type: object, properties: {size: {type: string}}}
YAML
	k wait --for condition=established crd/gadgets.example.com --timeout=60s >/dev/null || dump "the CRD established"
	until_ok 60 "gadget g1" "printf 'apiVersion: example.com/v1\nkind: Gadget\nmetadata: {name: g1, namespace: upg}\nspec: {size: large}\n' | kubectl --kubeconfig $kc apply -f -"
}

# make_rbac: ServiceAccount reader, which may read config maps in upg
make_rbac() {
	k -n upg create serviceaccount reader >/dev/null || dump "serviceaccount reader"
	k -n upg create role read-cms --verb=get,list,watch --resource=configmaps >/dev/null || dump "role read-cms"
	k -n upg create rolebinding reader --role=read-cms --serviceaccount=upg:reader >/dev/null || dump "rolebinding reader"
}

served() { k api-resources --api-group="$1" -o name 2>/dev/null | grep -q "^$2\."; }
has_crd=0 has_rbac=0
if served apiextensions.k8s.io customresourcedefinitions; then
	has_crd=1
	make_crd
fi
if served rbac.authorization.k8s.io roles; then
	has_rbac=1
	make_rbac
fi
stamp=$(k -n upg exec vol-0 -- cat /data/stamp)
[ -n "$stamp" ] || dump "nothing written to the claim"
say "the old release serves CRDs: $has_crd, RBAC: $has_rbac (else made after the upgrade)"
