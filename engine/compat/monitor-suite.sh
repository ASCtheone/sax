#!/bin/bash
# sax cm monitor against a running sax engine: a container that exits
# non-zero reaches a local webhook, a stopped one doesn't, and /health,
# /metrics and `sax cm monitor test` answer. CI's Engine workflow runs it:
#   SAX_CLI=/tmp/sax-cli SAX_ENGINE_SOCK=/tmp/sax/engine.sock \
#     DOCKER_HOST=unix:///tmp/sax/engine.sock engine/compat/monitor-suite.sh
# Needs the docker CLI, curl and python3 (the receiver).
set -e
: "${SAX_CLI:?SAX_CLI must name a sax binary with the cm module}"
: "${SAX_ENGINE_SOCK:?SAX_ENGINE_SOCK must name the engine socket}"
dir=$(mktemp -d)
alerts=$dir/alerts
hook_port=18765
mon_port=19419
hook=http://127.0.0.1:$hook_port/hook/not-a-real-token
touch "$alerts"

# the receiver: one line per POST body
python3 -c '
import http.server, sys
out = sys.argv[1]
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        with open(out, "ab") as f:
            f.write(body + b"\n")
        self.send_response(200)
        self.end_headers()
    def log_message(self, *args):
        pass
http.server.HTTPServer(("127.0.0.1", int(sys.argv[2])), H).serve_forever()
' "$alerts" $hook_port &
recv=$!
"$SAX_CLI" cm monitor --engine "$SAX_ENGINE_SOCK" --webhook "$hook" --listen 127.0.0.1:$mon_port \
	--root / --disk-min-percent 0 --disk-min-free 0 >"$dir/monitor.log" 2>&1 &
mon=$!
cleanup() {
	kill $mon $recv 2>/dev/null || true
	docker rm -f ci-mon-crash ci-mon-stop >/dev/null 2>&1 || true
	echo "--- monitor log"; cat "$dir/monitor.log"
	echo "--- alerts"; cat "$alerts"
}
trap cleanup EXIT

health() { curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:$mon_port/health || true; }
for _ in $(seq 50); do [ "$(health)" = 200 ] && break; sleep 0.2; done
test "$(health)" = 200
sleep 1 # the event stream connects

# a user stop is not alerted; an exit 3 is
docker run -d --name ci-mon-stop alpine:3.22 sleep 300
docker stop -t 1 ci-mon-stop
docker rm ci-mon-stop
! docker run --name ci-mon-crash alpine:3.22 sh -c 'exit 3' || exit 1
for _ in $(seq 50); do grep -q '"container":"ci-mon-crash"' "$alerts" && break; sleep 0.2; done
grep '"container":"ci-mon-crash"' "$alerts" | grep -q '"kind":"die"'
grep -q 'exited with code 3' "$alerts"
! grep -q ci-mon-stop "$alerts" || exit 1
docker rm ci-mon-crash

curl -fsS http://127.0.0.1:$mon_port/metrics | grep -q '^sax_monitor_alerts_sent_total [1-9]'
curl -fsS http://127.0.0.1:$mon_port/metrics | grep -q '^sax_engine_up 1'
# the token in the webhook's path never reaches the log
! grep -q not-a-real-token "$dir/monitor.log" || exit 1

"$SAX_CLI" cm monitor test --webhook "$hook"
grep -q '"kind":"test"' "$alerts"
! "$SAX_CLI" cm monitor test --webhook http://127.0.0.1:1/nothing-here || exit 1
echo "monitor suite passed"
