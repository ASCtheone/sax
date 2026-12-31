# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 2d. the Node authorizer: with node-1's own certificate (the one its
# agent serves with and, since k9.3, authenticates with even on a
# control-plane server: CN=system:node:node-1 in system:nodes), node-1
# reads the secret of its pod, not the secret of a pod on node-2, lists
# no secrets, and can't change node-2
ns=node-authz
k create namespace $ns >/dev/null
for n in 1 2; do
	k -n $ns create secret generic "s$n" --from-literal=k=v >/dev/null
	cat >"$work/authz-$n.yaml" <<EOF
apiVersion: v1
kind: Pod
metadata: {name: p$n}
spec:
  nodeName: node-$n
  volumes: [{name: s, secret: {secretName: s$n}}]
  containers:
  - name: c
    image: mirror.gcr.io/library/busybox:1.37
    command: [sleep, '3600']
    volumeMounts: [{name: s, mountPath: /s}]
EOF
	k -n $ns apply -f "$work/authz-$n.yaml" >/dev/null
done
for n in 1 2; do
	k -n $ns wait --for=condition=Ready "pod/p$n" --timeout=120s >/dev/null || dump "pod p$n"
done
# every server's own agent (given the admin's kubeconfig by init and
# join --control-plane) acts as its node: at its start it asks the API
# server who it is (a SelfSubjectReview, as kubectl auth whoami) and logs
# the answer, the server's word
for n in $nodes; do
	until_ok 60 "node-$n's agent acting as system:node:node-$n" \
		"docker exec $(node "$n") sh -c 'journalctl -u sax-k-agent --no-pager | grep -q \"acting as system:node:node-$n (system:nodes\"'"
	! on "$n" 'journalctl -u sax-k-agent --no-pager | grep -q "isn.t held to its own node"' || dump "node-$n's agent isn't held to its node"
done
# a kubeconfig on node-1 with its node certificate, to its own server
cat >"$work/node-1.kubeconfig" <<'EOF'
apiVersion: v1
kind: Config
clusters:
- name: k
  cluster: {server: 'https://127.0.0.1:6443', certificate-authority: /var/lib/sax/k/pki/ca.crt}
users:
- name: node-1
  user: {client-certificate: /var/lib/sax/k/node.crt, client-key: /var/lib/sax/k/node.key}
contexts:
- name: k
  context: {cluster: k, user: node-1}
current-context: k
EOF
# (docker exec passes no stdin: the file goes in as base64)
on 1 "echo $(base64 <"$work/node-1.kubeconfig" | tr -d '\n') | base64 -d >/tmp/node-1.kubeconfig"
nk() { on 1 "KUBECONFIG=/tmp/node-1.kubeconfig sax k kubectl $*"; }
[ "$(nk auth whoami -o 'jsonpath={.status.userInfo.username}')" = system:node:node-1 ] ||
	dump "node-1's certificate isn't system:node:node-1"
[ "$(nk -n $ns get secret s1 -o 'jsonpath={.data.k}')" = dg== ] || dump "node-1 reads its own pod's secret"
case $(nk -n $ns get secret s2 2>&1 || true) in *Forbidden* | *forbidden*) ;; *) dump "node-1 read node-2's pod's secret" ;; esac
case $(nk -n $ns get secrets 2>&1 || true) in *Forbidden* | *forbidden*) ;; *) dump "node-1 listed secrets" ;; esac
case $(nk label node node-2 sax-e2e=x 2>&1 || true) in *Forbidden* | *forbidden*) ;; *) dump "node-1 labelled node-2" ;; esac
nk get pods -A >/dev/null || dump "node-1 lists pods cluster-wide"
on 1 "rm -f /tmp/node-1.kubeconfig"
k delete namespace $ns --wait=false >/dev/null
say "a node reads its own pod's secret, not another node's"
