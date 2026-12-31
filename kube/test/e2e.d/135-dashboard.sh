# shellcheck shell=sh
# sourced by cluster-e2e.sh, after cluster-up.sh and the steps before
# 13b. sax k dashboard on node-1 (its server is back after step 13): the
# overview, read with the run's token, lists the 3 nodes; without the
# token it is refused
dash='dashboard --listen 127.0.0.1:8099'
on 1 "rm -f /root/dash.out; setsid nohup sax k $dash >/root/dash.out 2>&1 </dev/null &" || dump "start the dashboard"
until_ok 30 "the dashboard's URL" "docker exec $(node 1) grep -q 'token=' /root/dash.out"
url=$(on 1 "grep -o 'http://[^ ]*token=[0-9a-f]*' /root/dash.out")
base=${url%%/\?token=*}
token=${url##*token=}
[ "$(on 1 "curl -s -o /dev/null -w '%{http_code}' $base/api/overview")" = 401 ] || dump "the dashboard without its token"
on 1 "curl -sf -H 'Authorization: Bearer $token' $base/api/overview" >"$work/overview.json" || dump "the dashboard's overview"
[ "$(grep -o '"resource":"nodes","name":"node-[123]"' "$work/overview.json" | sort -u | wc -l)" -eq 3 ] ||
	dump "the dashboard lists the 3 nodes: $(cat "$work/overview.json")"
on 1 "pkill -f '$dash'" || true
say "sax k dashboard: the overview lists the 3 nodes, with the run's token only"
