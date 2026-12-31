# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 3b. events (k8.1): a web pod's say the scheduler placed it and the
# kubelet on its node pulled its image and started it; its node and the
# deployment have theirs; events.k8s.io/v1 reads the same
pod=$(k get pods -l variant=ctr -o jsonpath='{.items[0].metadata.name}')
on_node=$(k get pod "$pod" -o jsonpath='{.spec.nodeName}')
[ -n "$pod" ] && [ -n "$on_node" ] || dump "a web pod on a node"
reasons="kubectl --kubeconfig $kc get events --field-selector involvedObject.kind=Pod,involvedObject.name=$pod -o jsonpath='{range .items[*]}{.reason}/{.reportingComponent}/{.reportingInstance} {end}'"
until_ok 60 "$pod's Scheduled event, from default-scheduler" "$reasons | grep -q 'Scheduled/default-scheduler/'"
until_ok 60 "$pod's Pulled event, from the kubelet on $on_node" "$reasons | grep -q 'Pulled/kubelet/$on_node '"
until_ok 60 "$pod's Started event, from the kubelet on $on_node" "$reasons | grep -q 'Started/kubelet/$on_node '"
k describe pod "$pod" | grep -q "Successfully assigned default/$pod to $on_node" || dump "kubectl describe pod $pod: no Scheduled event"
k events --for "pod/$pod" | grep -q Started || dump "kubectl events --for pod/$pod: no Started event"
k get events --field-selector reason=ScalingReplicaSet -o name | grep -q . || dump "the deployment controller's ScalingReplicaSet events"
k get events --field-selector reason=SuccessfulCreate -o name | grep -q . || dump "the replica set controller's SuccessfulCreate events"
k get events.v1.events.k8s.io --field-selector "regarding.name=$pod,reason=Scheduled" -o jsonpath='{.items[0].reportingController}' |
	grep -q default-scheduler || dump "events.k8s.io/v1: $pod's Scheduled event"
k get events -A --field-selector involvedObject.kind=Node -o jsonpath='{range .items[*]}{.reason} {end}' |
	grep -q -e RegisteredNode -e NodeReady || dump "the nodes' events"
say "events: Scheduled, Pulled and Started for $pod on $on_node, through both APIs"
