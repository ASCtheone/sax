#!/bin/bash
# The Docker CLI compatibility checks (roadmap 3.2), run against a sax
# engine: CI's Engine workflow and the Linux distro tests (5.1) run it.
#   DOCKER_HOST=unix:///run/sax/engine.sock BUILDKIT_ADDR=unix://... SAX_BUILD=sax-build \
#     engine/compat/cli-suite.sh
# Needs the docker CLI with its compose and buildx plugins, curl, a registry
# on localhost:5000 and the engine's BuildKit at BUILDKIT_ADDR.
set -e
# bash's set -e ignores "! cmd": each negative check below ends with
# || exit, so a command that should fail and succeeds stops the suite.
: "${DOCKER_HOST:?DOCKER_HOST must name the sax engine}"
: "${BUILDKIT_ADDR:?BUILDKIT_ADDR must name the engine BuildKit}"
SAX_BUILD=${SAX_BUILD:-sax-build}
export DOCKER_HOST

docker version
docker version --format '{{.Server.Platform.Name}}' | grep -q 'sax engine'
docker info --format '{{.OSType}} {{.Swarm.LocalNodeState}}' | grep -q 'linux inactive'
docker pull alpine:3.22
docker pull alpine:3.22 | grep -q 'Image is up to date'
docker images
docker images --tree
docker tag alpine:3.22 sax/ci:v1
docker image inspect sax/ci:v1 --format '{{.Os}} {{.RepoTags}}' | grep -q 'linux .*sax/ci:v1'
docker rmi sax/ci:v1 alpine:3.22
! docker image inspect alpine:3.22 >/dev/null 2>&1 || { echo "line $LINENO: expected to fail" >&2; exit 1; }
! docker pull alpine:no-such-tag-sax || { echo "line $LINENO: expected to fail" >&2; exit 1; }
docker pull alpine:3.22
docker history alpine:3.22
# name:tag@digest: the digest names the image (dockerd ignores the tag)
digest=$(docker image inspect alpine:3.22 --format '{{index .RepoDigests 0}}')
test "$(docker run --rm "alpine:3.22@${digest#*@}" echo pinned)" = pinned
docker tag alpine:3.22 localhost:5000/sax/ci:v1
docker push localhost:5000/sax/ci:v1 | tee /tmp/push.log
grep -q 'v1: digest: sha256:' /tmp/push.log
docker push localhost:5000/sax/ci:v1 | grep -q 'Layer already exists'
docker save alpine:3.22 -o /tmp/alpine.tar
docker rmi alpine:3.22 localhost:5000/sax/ci:v1
docker load -i /tmp/alpine.tar | grep -q 'Loaded image: alpine:3.22'
docker pull localhost:5000/sax/ci:v1
docker image prune -a -f | grep -q 'Total reclaimed space'
test -z "$(docker images -q)"
! docker login -u sax-ci-nobody -p wrong-pass || { echo "line $LINENO: expected to fail" >&2; exit 1; }
# containers
docker run -d --name web alpine:3.22 sh -c 'echo hello-sax; sleep 300'
sleep 1
docker ps --format '{{.Names}} {{.Status}}' | grep -q '^web Up'
docker logs web | grep -q hello-sax
docker stop -t 1 web
docker inspect web --format '{{.State.Status}} {{.State.ExitCode}}' | grep -q 'exited 137'
docker start web
docker rm -f web
test "$(docker run -d --rm alpine:3.22 true | wc -c)" -gt 60
sleep 1
test -z "$(docker ps -aq)"
docker run -d --name iso --network none alpine:3.22 sh -c 'ip -o link | wc -l'
docker wait iso | grep -q 0
docker logs iso | grep -q '^1$'
docker container prune -f
# I/O: foreground run, piped stdin, exec, logs -f
test "$(docker run --rm alpine:3.22 sh -c 'echo out; echo err >&2' 2>/dev/null)" = out
docker run --rm alpine:3.22 sh -c 'exit 3' || test $? -eq 3
test "$(docker run --rm alpine:3.22 echo hi)" = hi
test "$(printf 'a\nb\n' | docker run --rm -i alpine:3.22 wc -l)" = 2
docker run -d --name ex alpine:3.22 sleep 300
test "$(docker exec ex sh -c 'echo inside')" = inside
docker exec ex sh -c 'exit 5' || test $? -eq 5
test "$(echo x y z | docker exec -i ex wc -w)" = 3
docker rm -f ex
docker run -d --name tick alpine:3.22 sh -c 'for i in 1 2 3; do echo t$i; sleep 0.5; done'
test "$(docker logs -f tick | wc -l)" -eq 3
docker rm -f tick
# networks: DNS by name and alias, live connect, modes, compose
docker network create ci-app
docker network ls --filter type=custom --format '{{.Name}}' | grep -qx ci-app
docker run -d --name ci-web --network ci-app --network-alias www alpine:3.22 sleep 300
docker run --rm --network ci-app alpine:3.22 sh -c 'nslookup ci-web && ping -c1 -W3 www'
! docker run --rm alpine:3.22 nslookup ci-web || { echo "line $LINENO: expected to fail" >&2; exit 1; }
docker run --rm alpine:3.22 wget -q -T 10 -O /dev/null http://example.com
docker run -d --name ci-other alpine:3.22 sleep 300
docker network connect --alias db ci-app ci-other
docker exec ci-web nslookup db
docker network disconnect ci-app ci-other
test "$(docker run --rm --network container:ci-web alpine:3.22 cat /etc/hostname)" = "$(docker inspect -f '{{.Config.Hostname}}' ci-web)"
docker network inspect ci-app --format '{{len .Containers}}' | grep -qx 1
! docker network rm ci-app || { echo "line $LINENO: expected to fail" >&2; exit 1; }
! docker run --rm --network ci-nope alpine:3.22 true || { echo "line $LINENO: expected to fail" >&2; exit 1; }
docker rm -f ci-web ci-other
docker network rm ci-app
! docker network rm bridge || { echo "line $LINENO: expected to fail" >&2; exit 1; }
# sandbox networks (7.2): internal and walled off from the host; the
# engine's egress proxy on the gateway is the only way out, to the allowed
# hosts and ports only
docker network create --internal -o sax.egress.allow=example.com:80,example.com:443 ci-sbx
! docker network create -o sax.egress.allow=example.com ci-sbx-open || { echo "line $LINENO: expected to fail" >&2; exit 1; }
sgw=$(docker network inspect -f '{{(index .IPAM.Config 0).Gateway}}' ci-sbx)
sport=$(docker network inspect -f '{{index .Options "sax.egress.port"}}' ci-sbx)
test -n "$sport"
docker run --rm --network ci-sbx -e http_proxy=http://$sgw:$sport alpine:3.22 wget -q -T 10 -O /dev/null http://example.com
docker run --rm --network ci-sbx -e http_proxy=http://$sgw:$sport alpine:3.22 sh -c 'wget -T 10 -O /dev/null http://example.org 2>&1 || true' | grep -q '403 Forbidden'
! docker run --rm --network ci-sbx alpine:3.22 wget -q -T 5 -O /dev/null http://1.1.1.1 || { echo "line $LINENO: expected to fail" >&2; exit 1; }
# (busybox nc quits at the end of its input: keep it open for the reply)
sbx_connect() { docker run --rm --network ci-sbx alpine:3.22 sh -c "(printf 'CONNECT $1 HTTP/1.1\r\nHost: $1\r\n\r\n'; sleep 3) | timeout 5 nc $sgw $sport" | tr -d '\r'; }
sbx_connect example.com:443 | head -1 | grep -q ' 200 '
sbx_connect example.org:443 > /tmp/sbx.out || true
grep -q '^HTTP/1.1 403 ' /tmp/sbx.out && grep -qi '^X-Sax-Egress: denied' /tmp/sbx.out
sbx_connect example.com:22 > /tmp/sbx.out || true
grep -q '^HTTP/1.1 403 ' /tmp/sbx.out && grep -qi '^X-Sax-Egress: denied' /tmp/sbx.out
# a port published on the host answers, but not to the sandbox, which sees
# only the proxy and DNS on the gateway
docker run -d --name ci-hostport -p 18099:80 alpine:3.22 sh -c 'while true; do echo reachable | nc -l -p 80; done'
sleep 1
curl -s --http0.9 -m5 http://127.0.0.1:18099/ | grep -q reachable
test -z "$(docker run --rm --network ci-sbx alpine:3.22 sh -c "sleep 3 | timeout 5 nc $sgw 18099" || true)"
docker rm -f ci-hostport
docker network rm ci-sbx
mkdir -p /tmp/cnet && printf 'services:\n  db:\n    image: alpine:3.22\n    command: sleep 300\n  app:\n    image: alpine:3.22\n    command: sh -c "nslookup db && sleep 300"\n    depends_on: [db]\n' > /tmp/cnet/compose.yaml
(cd /tmp/cnet && docker compose -p cnet up -d)
sleep 3
docker logs cnet-app-1 | grep -q 'Name:.*db'
(cd /tmp/cnet && docker compose -p cnet down)
test -z "$(docker network ls -q --filter name=cnet)"
# published ports: -p, -P, loopback ranges, conflicts, release on stop
docker run -d --name ci-p -p 18080:80 --expose 81 -P alpine:3.22 sh -c 'while true; do hostname | nc -l -p 80; done'
sleep 1
curl -s --http0.9 -m5 http://127.0.0.1:18080/ | grep -q "$(docker inspect -f '{{.Config.Hostname}}' ci-p)"
docker port ci-p 80/tcp | grep -q '0.0.0.0:18080'
docker port ci-p 81/tcp | grep -Eq '0.0.0.0:(3[2-9]|[45][0-9]|60)[0-9]{3}'
docker ps --filter name=ci-p --format '{{.Ports}}' | grep -q '0.0.0.0:18080->80/tcp'
! docker run -d --name ci-p2 -p 18080:80 alpine:3.22 sh -c 'while true; do hostname | nc -l -p 80; done' 2>/tmp/p2.err || { echo "line $LINENO: expected to fail" >&2; exit 1; }
grep -q 'port is already allocated' /tmp/p2.err
docker stop -t 1 ci-p
! curl -sf --http0.9 -m3 http://127.0.0.1:18080/ || { echo "line $LINENO: expected to fail" >&2; exit 1; }
docker start ci-p2
sleep 1
curl -s --http0.9 -m5 http://127.0.0.1:18080/ | grep -q "$(docker inspect -f '{{.Config.Hostname}}' ci-p2)"
docker run -d --name ci-p3 -p 127.0.0.1:18090-18095:80 alpine:3.22 sh -c 'while true; do hostname | nc -l -p 80; done'
docker port ci-p3 80/tcp | grep -q '127.0.0.1:1809[0-5]'
docker rm -f ci-p ci-p2 ci-p3
# volumes: named, copy-up, binds, tmpfs, anonymous, in use, rm -v, prune
docker volume create ci-data
docker run --rm -v ci-data:/d alpine:3.22 sh -c 'echo kept > /d/f'
test "$(docker run --rm -v ci-data:/d alpine:3.22 cat /d/f)" = kept
docker run --rm -v ci-etc:/etc alpine:3.22 test -f /etc/os-release
docker run --rm -v ci-etc:/x alpine:3.22 test -f /x/os-release
mkdir -p /tmp/ci-bind && echo host > /tmp/ci-bind/h
test "$(docker run --rm -v /tmp/ci-bind:/b:ro alpine:3.22 cat /b/h)" = host
! docker run --rm -v /tmp/ci-bind:/b:ro alpine:3.22 touch /b/x || { echo "line $LINENO: expected to fail" >&2; exit 1; }
docker run --rm --tmpfs /scratch:size=1m alpine:3.22 sh -c 'mount | grep -q "/scratch type tmpfs"'
docker run -d --name ci-v -v ci-data:/d --mount type=volume,target=/anon alpine:3.22 sleep 300
! docker volume rm ci-data || { echo "line $LINENO: expected to fail" >&2; exit 1; }
test "$(docker inspect -f '{{len .Mounts}}' ci-v)" = 2
test "$(docker volume ls -q | wc -l)" -eq 3
docker rm -f -v ci-v
test "$(docker volume ls -q | wc -l)" -eq 2
docker volume rm ci-data ci-etc
docker volume create ci-named && docker volume prune -f && docker volume inspect ci-named >/dev/null
docker volume prune -af && test -z "$(docker volume ls -q)"
# volume backup and restore (sax's /sax/volumes endpoints): a volume a
# container wrote, exported while that container runs (paused meanwhile),
# restored into a fresh volume with its owners, modes and links
sock=${DOCKER_HOST#unix://}
sax_api() { curl -sS --unix-socket "$sock" -o /tmp/ci-api.out -w '%{http_code}' "$@" "http://sax${path}"; }
docker run --rm -v ci-bk:/d alpine:3.22 sh -c 'mkdir /d/sub && echo db-row > /d/sub/data && chown -R 999:998 /d/sub &&
	chmod 0700 /d/sub && ln -s sub/data /d/link && ln /d/sub/data /d/hard && chmod 0751 /d'
docker run -d --name ci-bk -v ci-bk:/d alpine:3.22 sh -c 'while true; do date > /d/clock; sleep 0.1; done'
path='/sax/volumes/ci-bk/export?compress=gzip&pause=1' && test "$(sax_api)" = 200 && mv /tmp/ci-api.out /tmp/ci-bk.tar.gz
test "$(docker inspect -f '{{.State.Status}}' ci-bk)" = running
tar -tzf /tmp/ci-bk.tar.gz | grep -qx 'sub/data'
path=/sax/volumes/ci-bk/import && test "$(sax_api -T /tmp/ci-bk.tar.gz)" = 409 # its container runs
docker volume create ci-rs
path=/sax/volumes/ci-rs/import && test "$(sax_api -T /tmp/ci-bk.tar.gz)" = 200 && grep -q '"Entries"' /tmp/ci-api.out
test "$(sax_api -T /tmp/ci-bk.tar.gz)" = 409 # not empty
path='/sax/volumes/ci-rs/import?replace=1' && test "$(sax_api -T /tmp/ci-bk.tar.gz)" = 200
docker run --rm -v ci-rs:/d alpine:3.22 sh -c 'test "$(cat /d/sub/data)" = db-row && test "$(stat -c %u:%g:%a /d/sub)" = 999:998:700 &&
	test "$(stat -c %a /d)" = 751 && test "$(readlink /d/link)" = sub/data && test "$(stat -c %i /d/hard)" = "$(stat -c %i /d/sub/data)"'
# an archive that climbs out of the volume is refused, and nothing lands
mkdir -p /tmp/ci-evil && echo pwned > /tmp/ci-evil/x
tar -cPf /tmp/ci-evil.tar -C /tmp/ci-evil --transform 's,^,../../,' x
docker volume create ci-evil
path=/sax/volumes/ci-evil/import && test "$(sax_api -T /tmp/ci-evil.tar)" = 400
test -z "$(docker run --rm -v ci-evil:/d alpine:3.22 ls -A /d)"
docker rm -f ci-bk && docker volume rm ci-bk ci-rs ci-evil
# events and restart policies
docker run --name ci-ev alpine:3.22 sh -c 'exit 3' || true
docker events --since 60s --until 0s --filter container=ci-ev --format '{{.Action}} {{.Actor.Attributes.exitCode}}' > /tmp/ev.log
grep -qx 'create ' /tmp/ev.log && grep -qx 'start ' /tmp/ev.log && grep -qx 'die 3' /tmp/ev.log
docker rm ci-ev
docker run -d --name ci-rf --restart on-failure:2 alpine:3.22 sh -c 'exit 1'
docker run -d --name ci-ra --restart always alpine:3.22 sleep 1
docker run -d --name ci-ru --restart unless-stopped alpine:3.22 sleep 300
sleep 5
test "$(docker inspect -f '{{.RestartCount}} {{.State.Status}}' ci-rf)" = '2 exited'
test "$(docker inspect -f '{{.RestartCount}}' ci-ra)" -ge 2
docker stop -t 1 ci-ru ci-ra
sleep 2
test "$(docker inspect -f '{{.State.Status}}' ci-ru)" = exited
test "$(docker inspect -f '{{.State.Status}}' ci-ra)" = exited
docker rm ci-rf ci-ra ci-ru
! docker run --rm --restart always alpine:3.22 true || { echo "line $LINENO: expected to fail" >&2; exit 1; }
# health checks
docker run -d --name ci-hok --health-cmd 'test -f /tmp/ready' --health-interval 1s --health-retries 2 alpine:3.22 sh -c 'sleep 2; touch /tmp/ready; sleep 300'
docker run -d --name ci-hbad --health-cmd 'exit 1' --health-interval 1s --health-retries 2 alpine:3.22 sleep 300
docker ps --filter name=ci-hok --format '{{.Status}}' | grep -q 'health: starting'
sleep 6
test "$(docker inspect -f '{{.State.Health.Status}}' ci-hok)" = healthy
test "$(docker inspect -f '{{.State.Health.Status}}' ci-hbad)" = unhealthy
test "$(docker ps -q --filter health=unhealthy | wc -l)" -eq 1
docker events --since 30s --until 0s --filter event=health_status --format '{{.Action}}' | grep -q 'health_status: healthy'
docker rm -f ci-hok ci-hbad
# security: Docker's default seccomp profile, opt-outs, a profile file,
# no-new-privileges; AppArmor's sax-default where the host has AppArmor
docker info --format '{{json .SecurityOptions}}' | grep -q 'name=seccomp,profile=builtin'
docker run --rm alpine:3.22 grep -q 'Seccomp:[[:space:]]*2' /proc/self/status
docker run --rm --security-opt seccomp=unconfined alpine:3.22 grep -q 'Seccomp:[[:space:]]*0' /proc/self/status
docker run --rm --privileged alpine:3.22 grep -q 'Seccomp:[[:space:]]*0' /proc/self/status
docker run --rm --security-opt no-new-privileges alpine:3.22 grep -q 'NoNewPrivs:[[:space:]]*1' /proc/self/status
docker run --rm alpine:3.22 grep -q 'NoNewPrivs:[[:space:]]*0' /proc/self/status
printf '{"defaultAction":"SCMP_ACT_ALLOW","syscalls":[{"names":["mkdir","mkdirat"],"action":"SCMP_ACT_ERRNO"}]}' > /tmp/no-mkdir.json
! docker run --rm --security-opt seccomp=/tmp/no-mkdir.json alpine:3.22 mkdir /x 2>/dev/null || { echo "line $LINENO: expected to fail" >&2; exit 1; }
docker run --rm alpine:3.22 mkdir /x
! docker run --rm --security-opt bogus=1 alpine:3.22 true 2>/tmp/sec.err || { echo "line $LINENO: expected to fail" >&2; exit 1; }
grep -q 'invalid --security-opt' /tmp/sec.err
# systempaths=unconfined (the CLI sends empty MaskedPaths/ReadonlyPaths): /proc/sys is not a read-only mount
docker run --rm alpine:3.22 grep -q ' /proc/sys ' /proc/self/mountinfo
! docker run --rm --security-opt systempaths=unconfined alpine:3.22 grep -q ' /proc/sys ' /proc/self/mountinfo || { echo "line $LINENO: expected to fail" >&2; exit 1; }
docker run --rm alpine:3.22 awk '$5 == "/sys/fs/cgroup" { print $6 }' /proc/self/mountinfo | grep -q '^ro'
docker run --rm --security-opt writable-cgroups=true alpine:3.22 awk '$5 == "/sys/fs/cgroup" { print $6 }' /proc/self/mountinfo | grep -q '^rw'
if docker info --format '{{json .SecurityOptions}}' | grep -q 'name=apparmor'; then
	docker run --rm alpine:3.22 cat /proc/self/attr/current | grep -q 'sax-default (enforce)'
	docker run --rm --security-opt apparmor=unconfined alpine:3.22 cat /proc/self/attr/current | grep -q unconfined
fi
# system df and prune
docker run --name ci-df alpine:3.22 sh -c 'dd if=/dev/zero of=/f bs=1k count=300 2>/dev/null'
docker run --name ci-keep --label keep=1 alpine:3.22 true
docker system df
docker system df -v | grep -q ci-df
DOCKER_API_VERSION=1.47 docker system df | grep -q '^Images'
docker system prune -f --filter 'label!=keep' | tee /tmp/prune.log
grep -q 'Total reclaimed space: [1-9]' /tmp/prune.log
! docker inspect ci-df >/dev/null 2>&1 || { echo "line $LINENO: expected to fail" >&2; exit 1; }
docker inspect ci-keep >/dev/null
docker rm ci-keep
# sax cm build: BuildKit's containerd worker in the engine's namespace
mkdir -p /tmp/bctx
printf 'FROM alpine:3.22 AS base\nARG MSG\nRUN echo "$MSG" > /msg\nFROM base\nCOPY . /ctx\nRUN test ! -e /ctx/secret.txt\nCMD cat /msg /ctx/hello.txt\n' > /tmp/bctx/Dockerfile
echo hi > /tmp/bctx/hello.txt; echo no > /tmp/bctx/secret.txt; echo secret.txt > /tmp/bctx/.dockerignore
"$SAX_BUILD" --addr "$BUILDKIT_ADDR" -t sax/built:ci --build-arg MSG=from-ci --progress plain /tmp/bctx
docker run --rm sax/built:ci | tr '\n' ' ' | grep -q 'from-ci hi'
"$SAX_BUILD" --addr "$BUILDKIT_ADDR" -q -t sax/built:ci --build-arg MSG=from-ci /tmp/bctx
id=$("$SAX_BUILD" --addr "$BUILDKIT_ADDR" -q --target base --build-arg MSG=base /tmp/bctx)
test -n "$id"
docker images -q -f dangling=true | grep -q "$(echo ${id#sha256:} | cut -c1-12)"
test "$(docker images -f reference=sax/built --format '{{.Tag}}')" = ci
! "$SAX_BUILD" --addr "$BUILDKIT_ADDR" --target nope /tmp/bctx || { echo "line $LINENO: expected to fail" >&2; exit 1; }
docker rmi sax/built:ci "$id"
# docker build itself: buildx's docker driver on the engine's /grpc and /session
docker buildx ls | grep -q ' docker '
docker build -t sax/dbuild:ci --build-arg MSG=via-docker /tmp/bctx
docker run --rm sax/dbuild:ci | tr '\n' ' ' | grep -q 'via-docker hi'
printf 'FROM alpine:3.22\nRUN echo stdin\n' | docker build -q -t sax/stdin:ci -
docker image inspect sax/stdin:ci >/dev/null
printf 'FROM alpine:3.22\nRUN echo host-net\n' | docker build -q --network host - >/dev/null
docker builder prune -af | grep -q 'Total'
docker rmi sax/dbuild:ci sax/stdin:ci
