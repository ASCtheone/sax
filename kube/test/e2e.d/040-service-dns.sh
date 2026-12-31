# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 4. from a pod on node-1, the service by name reaches pods on every node
k run client --image=mirror.gcr.io/library/busybox:1.37 --overrides='{"spec":{"nodeName":"node-1"}}' -- sleep 3600 >/dev/null
k wait --for=condition=Ready pod/client --timeout=120s >/dev/null || dump "the client pod"
k exec client -- sh -c 'for i in $(seq 60); do wget -q -T 2 -O - http://web.default.svc.cluster.local/; done' >"$work/answers" ||
	dump "the service from a pod"
for n in $nodes; do
	hit=0
	for p in $(k get pods -l variant=ctr --field-selector "spec.nodeName=node-$n" -o name | sed 's#pod/##'); do
		grep -qx "$p" "$work/answers" && hit=1
	done
	[ $hit = 1 ] || dump "no answer from node-$n's pods: $(sort "$work/answers" | uniq -c | tr '\n' ' ')"
done
say "web.default.svc.cluster.local reaches pods on all 3 nodes"
