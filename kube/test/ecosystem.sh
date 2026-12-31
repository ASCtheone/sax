#!/bin/sh
# What the ecosystem does unchanged on a 3-node sax k cluster
# (cluster-up.sh): ecosystem-smoke.sh's charts and Argo CD. Fails when a
# check that should pass fails (kube-ecosystem.yml).
#   kube/test/ecosystem.sh DIST OUT
# OUT gets ecosystem.md (the table) and ecosystem.log. Needs docker,
# kubectl, helm and curl on the host. ARCH and KEEP as cluster-up.sh's.
set -eu

out=${2:?usage: ecosystem.sh DIST OUT}
mkdir -p "$out"
out=$(cd "$out" && pwd)
here=$(cd "$(dirname "$0")" && pwd)
. "$here/cluster-up.sh"

rc=0
"$here/ecosystem-smoke.sh" "$kc" "$out" || rc=$?
[ $rc = 0 ] || k get pods -A -o wide 2>&1 | tail -n 60
exit $rc
