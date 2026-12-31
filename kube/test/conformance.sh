#!/bin/sh
# Kubernetes' conformance suite against a 3-node sax k cluster
# (cluster-up.sh): Kubernetes' own e2e.test, from its release, run from
# this machine with the admin's kubeconfig: the conformance tests that
# may run in parallel, then the [Serial] ones (helm and Argo CD are
# ecosystem.sh's, kube-ecosystem.yml). Failing tests do not fail the script:
# it reports how far the cluster is (docs/plan/sax-k.md, phase 4).
#   kube/test/conformance.sh DIST OUT
# OUT gets the JUnit reports, the logs and summary.md (failures by SIG).
#   ARCH, KEEP    as cluster-up.sh's (the suite's binaries are ARCH's too)
#   K8S_VERSION   the suite's release (default: the server's, v1.37.0)
#   FOCUS         a regexp of tests, instead of every [Conformance] one
#   NODES         parallel test processes (default 4)
#   TIMEOUT       each pass's time limit (default 150m; the serial pass's
#                 is a third of it)
#   ARCH, KEEP    as cluster-up.sh's (ARCH also picks the suite's binaries)
set -eu

out=${2:?usage: conformance.sh DIST OUT}
mkdir -p "$out"
out=$(cd "$out" && pwd)
here=$(cd "$(dirname "$0")" && pwd)
. "$here/cluster-up.sh"

version=${K8S_VERSION:-v1.37.0}
timeout=${TIMEOUT:-150m}
suite=$work/kubernetes/test/bin
say "the $version conformance suite"
curl -fsSL --retry 5 "https://dl.k8s.io/$version/kubernetes-test-linux-$arch.tar.gz" |
	tar -xz -C "$work" kubernetes/test/bin/e2e.test kubernetes/test/bin/ginkgo

# run PASS FOCUS SKIP NODES TIMEOUT
run() {
	say "pass $1: $2"
	mkdir -p "$out/$1"
	"$suite/ginkgo" --nodes="$4" --timeout="$5" --keep-going --no-color --output-dir="$out/$1" --junit-report=junit.xml \
		--focus="$2" --skip="$3" "$suite/e2e.test" -- \
		--kubeconfig="$kc" --provider=skeleton --report-dir="$out/$1" \
		--allowed-not-ready-nodes=0 --system-pods-startup-timeout=2m \
		>"$out/$1/log" 2>&1 || true
	tail -n 5 "$out/$1/log"
}
if [ -n "${FOCUS:-}" ]; then
	run focus "$FOCUS" '^$' "${NODES:-4}" "$timeout"
else
	run parallel '\[Conformance\]' '\[Serial\]|\[Disruptive\]' "${NODES:-4}" "$timeout"
	run serial '\[Serial\].*\[Conformance\]|\[Conformance\].*\[Serial\]' '\[Disruptive\]' 1 "$(echo "$timeout" | awk '{ n = $0 + 0; print int(n / 3) "m" }')"
fi

python3 "$here/conformance-summary.py" "$out" >"$out/summary.md"
cat "$out/summary.md"
