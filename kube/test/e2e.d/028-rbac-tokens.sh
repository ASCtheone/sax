# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 2c. RBAC and service account tokens: a pod on node-2 calls the API
# with the token its node mounted, and is refused until a RoleBinding
# allows it; the nodes and the admin keep their access
ns=rbac-check
k create namespace $ns >/dev/null
until_ok 60 "$ns's default service account" "kubectl --kubeconfig $kc -n $ns get serviceaccount default"
k -n $ns create serviceaccount reader >/dev/null
cat >"$work/tok.yaml" <<'EOF'
apiVersion: v1
kind: Pod
metadata: {name: tok}
spec:
  serviceAccountName: reader
  nodeName: node-2
  containers:
  - name: c
    image: mirror.gcr.io/library/busybox:1.37
    command: [sleep, '3600']
EOF
k -n $ns apply -f "$work/tok.yaml" >/dev/null
k -n $ns wait --for=condition=Ready pod/tok --timeout=120s >/dev/null || dump "the token pod"
sa=/var/run/secrets/kubernetes.io/serviceaccount
[ "$(k -n $ns exec tok -- cat $sa/namespace)" = $ns ] || dump "the pod's namespace file"
k -n $ns exec tok -- cat $sa/ca.crt | grep -q 'BEGIN CERTIFICATE' || dump "the pod's ca.crt"
# busybox's wget checks no certificate; it is the token that matters here
cat >"$work/call.sh" <<EOF
wget -O - --no-check-certificate --header "Authorization: Bearer \$(cat $sa/token)" \
	https://\$KUBERNETES_SERVICE_HOST:\$KUBERNETES_SERVICE_PORT/api/v1/namespaces/$ns/pods 2>&1
EOF
k -n $ns exec -i tok -- sh -c 'cat >/tmp/call.sh' <"$work/call.sh" || dump "copy the call into the pod"
out=$(k -n $ns exec tok -- sh /tmp/call.sh || true)
case $out in *403*) ;; *) dump "the token before a binding: want 403, got: $out" ;; esac
k -n $ns create role pod-reader --verb=get,list --resource=pods >/dev/null
k -n $ns create rolebinding reader --role=pod-reader --serviceaccount=$ns:reader >/dev/null
until_ok 60 "the pod's token lists pods" "kubectl --kubeconfig $kc -n $ns exec tok -- sh /tmp/call.sh | grep -q PodList"
[ "$(k auth can-i list pods -n $ns --as=system:serviceaccount:$ns:reader)" = yes ] || dump "can-i as the reader"
[ "$(k auth can-i list secrets -n $ns --as=system:serviceaccount:$ns:reader 2>/dev/null)" = no ] || dump "can-i secrets as the reader"
[ "$(k auth can-i update pods --subresource=status --as=system:node:node-1 --as-group=system:nodes)" = yes ] || dump "the node role"
k delete namespace $ns --wait=false >/dev/null
say "a pod's token is refused, then allowed by a RoleBinding"
