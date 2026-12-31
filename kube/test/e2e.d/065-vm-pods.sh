# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 6a. VM=1: a micro-VM pod of two containers in one VM (k5.7)
if [ -n "${VM:-}" ]; then
# Sourced by cluster-e2e.sh with VM=1 (k5.7): a micro-VM pod of two
# containers runs both in one VM, sized for the pod. It uses the main
# script's k, on, dump, until_ok, say and $work.
#   - one VM: both containers see the same kernel boot ID, not the node's
#   - its containers reach each other on localhost
#   - the VM's memory and CPUs are the pod's limits with saxvm's overhead
#     (cpu 50m, memory 64Mi): 448Mi and 1 vCPU here

cat <<'YAML' | k apply -f - >/dev/null
apiVersion: v1
kind: Pod
metadata: {name: duo}
spec:
  runtimeClassName: saxvm
  terminationGracePeriodSeconds: 2
  initContainers:
  - name: init
    image: mirror.gcr.io/library/busybox:1.37
    command: [sh, -c, 'echo from-init > /shared/init']
    volumeMounts: [{name: shared, mountPath: /shared}]
  containers:
  - name: web
    image: mirror.gcr.io/library/busybox:1.37
    command: [sh, -c, 'mkdir -p /www && echo duo-web > /www/index.html && exec httpd -f -p 8080 -h /www']
    resources: {limits: {cpu: 300m, memory: 256Mi}}
  - name: probe
    image: mirror.gcr.io/library/busybox:1.37
    command: [sleep, '3600']
    resources: {limits: {cpu: 200m, memory: 128Mi}}
    volumeMounts: [{name: shared, mountPath: /shared}]
  volumes:
  - {name: shared, emptyDir: {}}
YAML
k wait --for=condition=Ready pod/duo --timeout=300s >/dev/null || dump "the 2-container VM pod"
vm_node=$(k get pod duo -o jsonpath='{.spec.nodeName}')
node_n=${vm_node#node-}

# one VM: the same kernel for both containers, not the node's
web_boot=$(k exec duo -c web -- cat /proc/sys/kernel/random/boot_id) || dump "exec in web"
probe_boot=$(k exec duo -c probe -- cat /proc/sys/kernel/random/boot_id) || dump "exec in probe"
node_boot=$(on "$node_n" 'cat /proc/sys/kernel/random/boot_id')
[ -n "$web_boot" ] && [ "$web_boot" = "$probe_boot" ] || dump "web ($web_boot) and probe ($probe_boot) in different VMs"
[ "$web_boot" != "$node_boot" ] || dump "the VM pod runs on the node's kernel"
vms=$(on "$node_n" 'pgrep -c cloud-hyperviso || true')
say "duo's containers share one VM ($vms VMs on $vm_node)"

# localhost between them, and the init container's volume
until_ok 30 "web on localhost from probe" "kubectl --kubeconfig $kc exec duo -c probe -- wget -q -T 2 -O - http://127.0.0.1:8080/ | grep -qx duo-web"
[ "$(k exec duo -c probe -- cat /shared/init)" = from-init ] || dump "the init container's emptyDir in the VM"
say "duo's containers reach each other on localhost"

# the VM's size: MemTotal is its memory less what the guest kernel keeps
mem_kb=$(k exec duo -c probe -- awk '/^MemTotal:/ {print $2}' /proc/meminfo) || dump "duo's meminfo"
want_kb=$((448 * 1024))
[ "$mem_kb" -le "$want_kb" ] && [ "$mem_kb" -ge $((want_kb * 80 / 100)) ] ||
	dump "duo's VM has MemTotal ${mem_kb}kB, want about ${want_kb}kB (448Mi)"
cpus=$(k exec duo -c probe -- nproc) || dump "duo's nproc"
[ "$cpus" = 1 ] || dump "duo's VM has $cpus vCPUs, want 1"
say "duo's VM: ${mem_kb}kB of memory (448Mi asked), $cpus vCPU"

k delete pod duo --wait=true --timeout=60s >/dev/null || dump "delete the VM pod"
fi
