# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 9. a persistent volume: a StatefulSet's claim, provisioned by the
# default local-path class on the node its pod went to, keeps its data
# when the pod is replaced, is backed up and restored with sax k volume;
# deleted with the claim, its directory goes
cat <<'YAML' | k apply -f - >/dev/null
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
        image: mirror.gcr.io/library/busybox:1.36
        command: [sh, -c, '[ -s /data/stamp ] || cat /proc/sys/kernel/random/uuid > /data/stamp; exec sleep 3600']
        volumeMounts: [{name: data, mountPath: /data}]
  volumeClaimTemplates:
  - metadata: {name: data}
    spec:
      accessModes: [ReadWriteOnce]
      resources: {requests: {storage: 64Mi}}
YAML
k rollout status sts/vol --timeout=180s >/dev/null || dump "the statefulset with a volume"
[ "$(k get pvc data-vol-0 -o jsonpath='{.status.phase} {.spec.storageClassName}')" = "Bound local-path" ] || dump "the claim data-vol-0"
pv=$(k get pvc data-vol-0 -o jsonpath='{.spec.volumeName}')
host=$(k get pod vol-0 -o jsonpath='{.spec.nodeName}')
[ "$(k get pv "$pv" -o jsonpath='{.spec.nodeAffinity.required.nodeSelectorTerms[0].matchExpressions[0].values[0]}')" = "$host" ] ||
	dump "volume $pv isn't on $host"
stamp=$(k exec vol-0 -- cat /data/stamp)
[ -n "$stamp" ] || dump "nothing written to the volume"
k delete pod vol-0 --wait=false >/dev/null
until_ok 120 "vol-0 back with its data" "[ \"\$(kubectl --kubeconfig $kc exec vol-0 -- cat /data/stamp)\" = '$stamp' ]"
# back the volume up (from node-1, whichever node holds it), change it,
# restore it: refused while vol-0 uses it, then the backup's data again
on 1 'sax k volume backup data-vol-0 /root/vol.tar.gz' || dump "volume backup"
k exec vol-0 -- sh -c 'echo changed > /data/stamp' || dump "change the volume"
on 1 'sax k volume restore data-vol-0 /root/vol.tar.gz --replace' 2>&1 | grep -q 'in use by pod default/vol-0' || dump "a restore under a running pod"
k scale sts vol --replicas=0 >/dev/null
until_ok 60 "vol-0 stopped" "! kubectl --kubeconfig $kc get pod vol-0"
on 1 'sax k volume restore data-vol-0 /root/vol.tar.gz --replace' || dump "volume restore"
k scale sts vol --replicas=1 >/dev/null
until_ok 120 "vol-0 back with the backup's data" "[ \"\$(kubectl --kubeconfig $kc exec vol-0 -- cat /data/stamp)\" = '$stamp' ]"
dir=$(k get pv "$pv" -o jsonpath='{.spec.hostPath.path}')
k delete sts/vol >/dev/null
until_ok 60 "vol-0 gone" "! kubectl --kubeconfig $kc get pod vol-0"
k delete pvc data-vol-0 >/dev/null
until_ok 60 "volume $pv reclaimed" "! kubectl --kubeconfig $kc get pv $pv"
on "${host#node-}" "[ ! -e '$dir' ]" || dump "$dir is still on $host"
say "a persistent volume, provisioned, kept across pods, backed up and restored, reclaimed"
