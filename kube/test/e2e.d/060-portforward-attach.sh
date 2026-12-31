# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 6. port-forward to a pod on node-3 from this machine, and attach to a
# container's own stdin and stdout
pod=$(k get pods -l variant=ctr --field-selector spec.nodeName=node-3 -o name | head -1) # one after the update
k port-forward "$pod" 18080:8080 >"$work/pf" 2>&1 &
pf=$!
until_ok 30 "the port-forward" "curl -fsS -m 2 http://127.0.0.1:18080/ | grep -qx '${pod#pod/}'"
kill "$pf" 2>/dev/null; wait "$pf" 2>/dev/null || true
echo hello | k run attach-me -i --rm --restart=Never --image=mirror.gcr.io/library/busybox:1.36 --overrides='{"spec":{"nodeName":"node-2"}}' \
	-- sh -c 'read x; echo got $x' >"$work/attach.out" 2>"$work/attach.err" || true
if [ "$(grep -v '^pod ' "$work/attach.out")" != "got hello" ]; then
	echo "--- kubectl run -i: stdout"; cat "$work/attach.out"; echo "--- stderr"; cat "$work/attach.err"
	dump "kubectl run -i (attach)"
fi
say "port-forward and attach"
