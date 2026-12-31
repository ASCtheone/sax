# shellcheck shell=sh
# sourced by upgrade.sh: probes that run in the background through the
# upgrade, once a second, each keeping in $work/gap-NAME the longest it
# went without an answer (seconds) and logging its failures in
# $work/probe.log.

# probe_loop NAME CHECK: until probe_stop (or the run's end)
probe_loop() {
	name=$1 check=$2
	last=$(date +%s) worst=0
	echo 0 >"$work/gap-$name"
	while [ -d "$work" ] && [ ! -e "$work/probe-stop" ]; do
		now=$(date +%s)
		if sh -c "$check" >/dev/null 2>&1; then
			last=$now
		else
			echo "$(date -u +%T) $name: no answer" >>"$work/probe.log"
		fi
		gap=$((now - last))
		[ $gap -le $worst ] || worst=$gap
		[ ! -d "$work" ] || echo $worst >"$work/gap-$name"
		sleep 1
	done
}

# probe_start: the API, a read and a write (kubectl annotate gets, then
# patches) through the first of the three servers that answers, as an
# agent fails over; the Service, its node port through the first node
# that answers
probe_start() {
	rm -f "$work/probe-stop" "$work/probe.log"
	api= svc=
	for n in $nodes; do
		api="$api kubectl --kubeconfig $work/kubeconfig-$n --request-timeout=3s -n upg annotate cm probe at=\$(date +%s) --overwrite && exit 0;"
		svc="$svc curl -fsS -m 2 http://$(ip_of "$n"):$np/ && exit 0;"
	done
	probe_loop api "$api exit 1" &
	probe_pids=$!
	probe_loop svc "$svc exit 1" &
	probe_pids="$probe_pids $!"
	say "probing the API and the Service"
}

probe_stop() {
	touch "$work/probe-stop"
	for p in $probe_pids; do wait "$p" || true; done
}

# probe_check MAX: neither went longer than MAX seconds unanswered
probe_check() {
	[ ! -s "$work/probe.log" ] || { echo "---- probe failures"; tail -n 40 "$work/probe.log"; }
	for p in api svc; do
		g=$(cat "$work/gap-$p")
		say "the longest the $p went unanswered: ${g}s"
		[ "$g" -le "$1" ] || dump "the $p went ${g}s unanswered (over ${1}s)"
	done
}
