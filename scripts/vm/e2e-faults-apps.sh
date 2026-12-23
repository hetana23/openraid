#!/usr/bin/env bash
# VM test, faults C: apps that fail (docs/ko/fault-tests.md 28–37). Needs a
# running array, the current image and the internet.
set -u
cd "$(dirname "$0")/../.."
source scripts/vm/faultlib.sh
trap 'rm -rf "$TMP"' EXIT
NO_USER=1
fault_start
APPS="fltreg fltloop fltexit fltsick fltoom fltperm fltgone fltpair fltupd fltpull"
clean() { for a in $APPS; do call DELETE "/api/v1/apps/$a?data=1" >/dev/null & done; wait; }
add() { call POST /api/v1/apps "$(app_json "$1" "$2")"; }
appstate() { body GET /api/v1/apps | python3 -c "
import sys,json
for a in json.load(sys.stdin):
  if a['name']=='$1': print(a['state'], a.get('health') or '-', a.get('op') or '-', a['running'], '/', a['services'], a.get('error') or '')"; }
notes() { body GET /api/v1/notifications | python3 -c "
import sys,json
for n in json.load(sys.stdin):
  if n['time']>='$T0': print(n['title'],'|',n['message'])"; }
clean
T0=$(echo 'date +%Y-%m-%dT%H:%M:%S' | vm)
A='    image: alpine:3'

echo "===== apps that fail in different ways"
add fltreg $'    image: registry:2\n    ports: ["5000:5000"]' | cut -c1-120
app_wait fltreg running
add fltloop "$A"$'\n    command: sh -c "echo cannot-open-database; sleep 1; exit 1"\n    restart: unless-stopped' >/dev/null
add fltexit "$A"$'\n    command: sh -c "sleep 8; exit 3"\n    restart: "no"' >/dev/null
add fltsick "$A"$'\n    command: sleep 1d\n    init: true\n    restart: unless-stopped\n    healthcheck: {test: ["CMD","false"], interval: 3s, retries: 2}' >/dev/null
add fltoom "$A"$'\n    command: sh -c "sleep 5; tail /dev/zero"\n    mem_limit: 20m\n    restart: unless-stopped' >/dev/null
add fltperm "$A"$'\n    user: "${PUID}:${PGID}"\n    command: sh -c "mkdir /rootonly && sleep 1d"\n    restart: unless-stopped' >/dev/null

echo "===== 31 port clashes"
R=$(call POST /api/v1/apps/check "$(app_json fltport "$A"$'\n    ports: ["443:80"]')"); check 31 "the NAS's own port" '[[ $R == *443* ]]' "$R"
R=$(call POST /api/v1/apps/check "$(app_json fltport "$A"$'\n    ports: ["5000:80"]')"); check 31 "another app's port" '[[ $R == *5000* && $R == *fltreg* ]]' "$R"

echo "===== 35 the shared folder is gone"
echo 'mkdir -p /mnt/user/fltgone; chown nobody:users /mnt/user/fltgone' | vm
add fltgone "$A"$'\n    command: sleep 1d\n    init: true\n    volumes: ["/mnt/user/fltgone:/m"]' >/dev/null; app_wait fltgone running
call POST /api/v1/apps/fltgone/stop '{}' >/dev/null; app_wait fltgone stopped
echo 'rm -r /mnt/user/fltgone' | vm
call POST /api/v1/apps/fltgone/start '{}' >/dev/null; sleep 6
R=$(appstate fltgone); B=$(echo 'stat -c %U:%G /mnt/user/fltgone 2>&1' | vm)
check 35 "no folder made as root" '[[ $B != root* ]]' "$R / $B"

echo "===== 37 the VPN container dies"
call POST /api/v1/apps "$(python3 - <<'P' | q
import json
print(json.dumps({"name":"fltpair","acknowledged":True,"compose":"services:\n  vpn:\n    image: alpine:3\n    command: sleep 1d\n    init: true\n  user:\n    image: alpine:3\n    network_mode: service:vpn\n    command: sleep 1d\n    init: true\n"}))
P
)" >/dev/null; app_wait fltpair running
R=$(vm <<'E'
u=$(docker ps -q -f name=fltpair-user); v=$(docker ps -q -f name=fltpair-vpn)
docker exec $u wget -qT5 -O /dev/null http://example.com && echo before-net
docker kill $v >/dev/null; sleep 1
docker exec $u wget -qT5 -O /dev/null http://example.com 2>/dev/null && echo LEAK || echo closed
E
); check 37 "no way out without the VPN" '[[ $R == *before-net* && $R == *closed* ]]' "$R"

echo "===== 32 the internet goes away during a download"
echo 'docker rmi -f python:3.12-slim >/dev/null 2>&1; (sleep 4; iptables -I OUTPUT -p tcp --dport 443 -j REJECT --reject-with tcp-reset) >/dev/null 2>&1 &' | vm
add fltpull $'    image: python:3.12-slim\n    command: sleep 1d\n    init: true' >/dev/null
for i in $(seq 1 25); do R=$(appstate fltpull); [[ $R == *" - "[0-9]* && $R != *install* ]] && break; sleep 3; done
check 32 "the failure is told" '[[ $R == error* ]]' "$R"
echo 'iptables -D OUTPUT -p tcp --dport 443 -j REJECT --reject-with tcp-reset; iptables -S OUTPUT | tail -n +2' | vm

echo "===== 33 an update that does not start"
vm <<'E'
cd /tmp; b() { printf "FROM alpine:3\nCMD $1\n" | docker build -q -t localhost:5000/flt:1 - >/dev/null 2>&1 && docker push -q localhost:5000/flt:1; }
b '["sleep","1d"]'
E
add fltupd $'    image: localhost:5000/flt:1\n    init: true\n    restart: unless-stopped' >/dev/null; app_wait fltupd running
vm <<'E'
cd /tmp; docker tag localhost:5000/flt:1 keep:1
printf 'FROM alpine:3\nCMD ["false"]\n' | docker build -q -t localhost:5000/flt:1 - >/dev/null 2>&1; docker push -q localhost:5000/flt:1; docker tag keep:1 localhost:5000/flt:1
E
call POST /api/v1/apps/check-updates '{}' | cut -c1-80; echo; sleep 6
call POST /api/v1/apps/fltupd/update '{}' | cut -c1-80; echo
for i in $(seq 1 25); do R=$(appstate fltupd); [[ $R == *update* ]] || break; sleep 3; done; sleep 3; R=$(appstate fltupd)
check 33 "back to the version that worked, and told" '[[ $R == running* && $(notes) == *fltupd* ]]' "$R | $(notes | grep fltupd)"

echo "===== 28 29 30 34 is anyone told?"
# openraidd looks every two minutes and tells what two looks found.
for _ in $(seq 1 26); do N=$(notes); [[ $N == *fltloop* && $N == *fltexit* && $N == *fltsick* && $N == *fltoom* && $N == *fltperm* ]] && break; sleep 10; done
for a in fltloop fltexit fltsick fltoom fltperm; do echo "   $a: $(appstate $a)"; done
body GET /api/v1/apps | python3 -c "import sys,json; [print('   ', a.get('trouble')) for a in json.load(sys.stdin) if a.get('trouble')]"
for x in 28:fltloop 29:fltexit 29:fltsick 30:fltoom 34:fltperm; do check "${x%:*}" "a notice about ${x#*:}" '[[ $N == *${x#*:}* ]]' "$(grep "${x#*:}" <<<"$N" | head -1)"; done
clean
echo 'rm -rf /mnt/user/fltgone; docker rmi -f keep:1 localhost:5000/flt:1 python:3.12-slim >/dev/null 2>&1' | vm
echo done
