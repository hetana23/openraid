#!/usr/bin/env bash
# VM test: the Docker pages — app store, app form, autostart across a restart,
# terminal, Docker off and on, cleaning up. Needs a running array and the
# internet.
set -u
cd "$(dirname "$0")/../.."
source scripts/vm/vmlib.sh
source scripts/vm/netlib.sh
OUT=${OUT:-dist/vm-docker}; mkdir -p "$OUT"
IP=$(vmip | tr -d '\r')
v() { at "$IP" "$1" "/api/v1$2" "${3:-}"; }
a() { v "$1" "/apps$2" "${3:-}"; }
has() { if echo "$2" | grep -qE "$3"; then echo "   ok: $1"; else echo "   FAIL: $1: $(echo "$2" | cut -c1-600)"; fi; }
wait_for() { for i in $(seq 1 60); do sleep 4; S=$(a GET ''); echo "$S" | grep -qE "$2" && { echo "   ok: $1"; return; }; done; echo "   FAIL: $1: $(echo "$S" | cut -c1-900)"; }
# The state of one app, e.g. "one:running".
states() { a GET '' | sed 's/^HTTP 200 //' | python3 -c "import sys,json; print(' '.join(x['name']+':'+x['state']+(':'+x['op'] if x.get('op') else '') for x in json.load(sys.stdin)))"; }
wait_state() { for i in $(seq 1 60); do sleep 4; S=$(states 2>/dev/null); [ "$S" = "$2" ] && { echo "   ok: $1"; return; }; done; echo "   FAIL: $1: $S"; }

echo "== app store"
has "the list" "$(v GET /app-store | head -c 3000)" '"name":"adguardhome-sync"'
has "search" "$(v GET '/app-store/search?q=jellyfin')" '"image":"jellyfin/jellyfin"'
has "what an image needs" "$(v GET '/app-store/image?ref=louislam/uptime-kuma:1')" '"ports":\["3001/tcp"\],"folders":\["/app/data"\]'
has "the shares" "$(v GET '/system/folders?path=')" 'HTTP 200 \['
has "not outside them" "$(v GET '/system/folders?path=../../etc')" 'HTTP [45]'

echo "== two apps as the form writes them"
app() { a POST '' "{\"name\":\"$1\",\"compose\":\"services:\\n  $1:\\n    image: \\\"traefik/whoami\\\"\\n    ports:\\n      - \\\"$2:80\\\"\\n    volumes:\\n      - \\\"./data:/data\\\"\\n    restart: unless-stopped\\n\"}" | cut -c1-120; }
app one 8091
wait_state installed "one:running"
a POST '' '{"name":"two","compose":"services:\n  two:\n    image: \"nginx:alpine\"\n    ports:\n      - \"8092:80\"\n    restart: unless-stopped\n"}' | cut -c1-120
wait_state "both run" "one:running two:running"
wait_for "ports, folders and start time" '"startedAt":"20.*"links":\[\{"host":8091,"app":80,"type":"tcp"\}\],"folders":\[\{"app":"/data","nas":""\}\]'
has "the form reads it back" "$(a GET /one)" '"forms":\[\{"name":"one",[^]]*"image":"traefik/whoami"'
a POST /two/restart '{}' | cut -c1-80; wait_state restarted "one:running two:running"

echo "== terminal (real browser; the page itself needs an account)"
has "a command runs" "$(browser /login "$OUT/terminal.png" "new Promise(d=>{const w=new WebSocket('wss://'+location.host+'/api/v1/apps/two/terminal');w.binaryType='arraybuffer';let t='';w.onmessage=e=>{t+=new TextDecoder().decode(e.data)};w.onopen=()=>{w.send('100,30');setTimeout(()=>w.send(new TextEncoder().encode('echo sum-\$((40+2)); stty size\n')),1500)};setTimeout(()=>{w.close();d(t)},4500)})" | tr -d '\r\n')" 'sum-42.*30 100'

echo "== after a restart: one was stopped by hand, two does not start by itself"
a POST /one/stop '{}' | cut -c1-80
a PUT /two/autostart '{"on":false}' | cut -c1-80
wait_state stopped "one:stopped two:running"
v POST /system/reboot '{}' | cut -c1-80; sleep 60
IP=$(vmip | tr -d '\r')
wait_state "one starts, two does not" "one:running two:stopped"

echo "== Docker off and on"
SET='"backup":"0 4 * * 1","keep":4,"updateCheck":"30 3 * * *","autoUpdate":false'
v PUT /apps/settings "{$SET,\"enabled\":false}" | cut -c1-80
wait_state "all stopped" "one:stopped two:stopped"
has "the engine is off" "$(con 'systemctl is-active docker.service')" inactive
a POST /one/start '{}' | cut -c1-80
wait_for "starting says why not" 'Docker 가 꺼져'
v PUT /apps/settings "{$SET,\"enabled\":true}" | cut -c1-80
wait_state "one is back" "one:running two:stopped"

echo "== disk space"
a DELETE '/two?data=1' | cut -c1-80; wait_state "two deleted" "one:running"
v GET /system/docker-space | cut -c1-250
v POST /system/docker-prune '{}' | cut -c1-200
has "nothing unused left" "$(v GET /system/docker-space)" '"unused":0'
a DELETE '/one?data=1' | cut -c1-80
echo done
