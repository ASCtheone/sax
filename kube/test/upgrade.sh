#!/bin/sh
# A cluster made by the previous release upgrades in place (k9.4): the
# 3-node harness (cluster-up.sh) on OLD's packages; workloads made on it
# (a Deployment behind a node-port Service, a StatefulSet with a claim,
# a Secret, a ConfigMap, and where the old release serves them a CRD
# with objects and RBAC); then each server in turn gets NEW's packages
# and restarts while the others serve, then each agent. Throughout, the
# API (through any server, as the agents fail over) and the Service
# answer (no gap over MAX_GAP seconds). After: every object as it was,
# on every server; the pods the same, not restarted; the claim's data
# kept; and what the old release lacked works: Events, OpenAPI v3, CRDs,
# RBAC, the agents acting as their nodes.
#   kube/test/upgrade.sh OLD NEW
# OLD and NEW hold sax, sax-cm and sax-k .debs (OLD: a release's, e.g.
# gh release download v1.48.0 -p 'sax*_amd64.deb'; NEW: this commit's,
# packaging/linux/build-tarball.sh --packages). ARCH and KEEP as
# cluster-up.sh's; MAX_GAP (default 15) bounds an outage in seconds.
set -eu

old=${1:?usage: upgrade.sh OLD NEW}
new=${2:?usage: upgrade.sh OLD NEW}
new=$(cd "$new" && pwd)
max_gap=${MAX_GAP:-15}
here=$(cd "$(dirname "$0")" && pwd)
GRACE= # the defaults: a restart is no lost node
set -- "$old"
. "$here/cluster-up.sh"
. "$here/upgrade.d/probe.sh"
. "$here/upgrade.d/state.sh"

pkg_version() { on "$1" "dpkg-query -W -f '\${Version}' sax-k"; }
# install_new N: NEW's packages on node-N (apt-get replaces the files; the
# sax k units keep running the old binary until restarted; sax-cm's
# scripts restart the engine, which leaves the containers running)
install_new() {
	for d in $debs; do docker cp "$(ls "$new"/"${d}"_*_"$arch".deb)" "$(node "$1"):/root/new-$d.deb"; done
	on "$1" "DEBIAN_FRONTEND=noninteractive apt-get install -y --allow-downgrades $(for d in $debs; do printf '/root/new-%s.deb ' "$d"; done) >/dev/null" ||
		dump "node-$1's new packages"
	[ "$(pkg_version "$1")" = "$to" ] || dump "node-$1 has sax-k $(pkg_version "$1"), not $to"
}
from=$(pkg_version 1)
to=$(dpkg-deb -f "$(ls "$new"/sax-k_*_"$arch".deb)" Version)
say "upgrading from sax-k $from to $to"
[ "$from" != "$to" ] || say "(the same version: a reinstall)"
for n in 2 3; do on "$n" 'sax k kubeconfig' >"$work/kubeconfig-$n" || dump "node-$n's kubeconfig"; done
cp "$kc" "$work/kubeconfig-1"
# the commit a server was built from (its /version's gitCommit); NEW's
# is this checkout's, as build-tarball.sh names it (NEW_COMMIT= for
# packages built elsewhere)
server_commit() {
	kubectl --kubeconfig "$work/kubeconfig-$1" get --raw /version | tr -d ' \n' | sed 's/.*"gitCommit":"\([^"]*\)".*/\1/'
}
new_commit=${NEW_COMMIT:-$(git -C "$here" rev-parse --short HEAD)}
[ "$(server_commit 1)" != "$new_commit" ] || dump "the old release's server is already at $new_commit"

# 1. workloads on the old release
. "$here/upgrade.d/workloads.sh"
snapshot "$work/before"
say "workloads up on $from"

# 2. probes: the API through any server, the Service through any node
probe_start
# 3. each server in turn: the new packages, then its restart, while the
# other two serve; then each agent
for n in $nodes; do
	install_new "$n"
	on "$n" 'systemctl restart sax-k-server'
	until_ok 120 "node-$n's server on $to" \
		"kubectl --kubeconfig $work/kubeconfig-$n get --raw /version | tr -d ' \n' | grep -q '\"gitCommit\":\"$new_commit\"'"
	until_ok 60 "node-$n's server ready" "kubectl --kubeconfig $work/kubeconfig-$n get --raw /readyz"
	until_ok 60 "3 servers, one leading, after node-$n's" \
		"[ \$(docker exec $(node "$n") sax k members | grep -c ' https://') = 3 ] && [ \$(docker exec $(node "$n") sax k members | grep -c ' leader ') = 1 ]"
	sleep 5 # serving a while before the next goes
	say "node-$n's server upgraded"
done
for n in $nodes; do
	on "$n" 'systemctl restart sax-k-agent'
	until_ok 120 "node-$n's agent acting as its node" \
		"docker exec $(node "$n") sh -c 'journalctl -u sax-k-agent --no-pager | grep -q \"acting as system:node:node-$n (system:nodes\"'"
	until_ok 120 "node-$n Ready" "kubectl --kubeconfig $kc get node node-$n --no-headers | grep -q ' Ready '"
	sleep 5
	say "node-$n's agent upgraded"
done
sleep 10 # the agents' first syncs, before the pods are compared
probe_stop
probe_check "$max_gap"

# 4. after: as before, on every server, and the new features
. "$here/upgrade.d/after.sh"
say "ok: $from upgraded in place to $to, one server at a time, serving throughout"
