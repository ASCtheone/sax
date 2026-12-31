#!/bin/sh
# What the ecosystem does unchanged against a sax k cluster, each step a
# row of OUT/ecosystem.md (their output in OUT/ecosystem.log):
#   - helm create's chart: install, test, upgrade, rollback, uninstall;
#   - cert-manager from its Helm repo (CRDs, RBAC, a controller), and a
#     certificate it issues;
#   - a StatefulSet chart (redis) with a claim, its data kept when its pod
#     is replaced;
#   - Argo CD's install manifest: its workloads up, a login through its
#     API, an Application from argocd-example-apps synced and running.
# A step marked with a reason is expected to fail until that lands; it
# is reported, and never fails the script. Any other failing step does.
#   kube/test/ecosystem-smoke.sh KUBECONFIG OUT
# Needs kubectl, helm 3, curl and python3. Versions are pinned below.
# PARTS="argo_cd ..." runs only those (the functions at the end).
set -u

kc=${1:?usage: ecosystem-smoke.sh KUBECONFIG OUT}
out=${2:?usage: ecosystem-smoke.sh KUBECONFIG OUT}
mkdir -p "$out"
report=$out/ecosystem.md
log=$out/ecosystem.log
work=$(mktemp -d)
pf=
trap '[ -z "$pf" ] || kill $pf 2>/dev/null; rm -rf "$work"' EXIT
export KUBECONFIG="$kc"

cm_version=v1.22.0                  # cert-manager, https://charts.jetstack.io
redis_chart=oci://registry-1.docker.io/cloudpirates/redis
redis_version=0.42.11               # official redis image, a StatefulSet
argo_version=${ARGOCD_VERSION:-v3.6.7}
examples=https://github.com/argoproj/argocd-example-apps.git
examples_rev=8088f4c0d970abb09e250248cc97e35623447cb5

# The marks: why a step cannot pass yet (another lane's work)
xfail_webhooks="admission webhooks (k5.6): no admissionregistration.k8s.io"
xfail_ssa="server-side apply (k5.5)"

failed=0
: >"$log"
printf '| Step | Result |\n|---|---|\n' >"$report"

# check NAME MARK COMMAND...: runs COMMAND as one row; MARK, if not
# empty, is why it is expected to fail
check() {
	name=$1 mark=$2
	shift 2
	printf '== %s\n' "$name" >>"$log"
	if "$@" >"$work/out" 2>&1; then
		if [ -n "$mark" ]; then
			row="XPASS: passes though marked ($mark): drop the mark"
		else
			row=pass
		fi
	elif [ -n "$mark" ]; then
		row="expected failure: $mark"
	else
		row="FAIL: $(grep -v '^[[:space:]]*$' "$work/out" | tail -n 1 | tr '|' '/' | cut -c1-200)"
		failed=1
	fi
	cat "$work/out" >>"$log"
	printf '| %s | %s |\n' "$name" "$row" | tee -a "$report"
	case $row in pass | XPASS*) return 0 ;; esac
	return 1
}

# eventually SECS COMMAND...: until COMMAND succeeds
eventually() {
	t=$1
	shift
	i=0
	until "$@"; do
		i=$((i + 2))
		[ $i -lt "$t" ] || return 1
		sleep 2
	done
}

. "$(dirname "$0")/ecosystem-helm.sh"
. "$(dirname "$0")/ecosystem-argocd.sh"

for part in ${PARTS:-helm_create_chart cert_manager redis_statefulset argo_cd}; do
	"$part"
done

cat "$report"
exit $failed
