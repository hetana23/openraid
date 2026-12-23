#!/usr/bin/env bash
# VM test: files an app makes as root in a share (docs/ko/design-shares.md).
#  1. the check warns; Windows cannot delete the files (the problem itself)
#  2. 권한 고치기 (POST /shares/<name>/fix-owners): Windows deletes them
#  3. the daily pass at 05:30 does the same by itself
#  4. the app switched to the shared account: its own data changes hands, it
#     keeps writing it, and Windows deletes its new files
# SKIP_BUILD=1 uses the image already in the VM.
set -u
cd "$(dirname "$0")/../.."
source scripts/vm/faultlib.sh
TMP=$(mktemp -d); trap 'rm -rf "$TMP"' EXIT
PW="Own-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n')"
ok() { if eval "$2"; then echo "   ok: $1"; else echo "   FAIL: $1 ${3:-}"; fi; }

if [ "${SKIP_BUILD:-0}" != 1 ]; then
	make image-dev >"$TMP/build.log" 2>&1 && make usb-img vhdx >/dev/null 2>&1 || { echo "FAIL: build"; tail -5 "$TMP/build.log"; exit 1; }
fi
IP=$(vmip | tr -d '\r')
call() { at "$IP" "$@"; }
NO_USER=1 fault_start # SSH: the serial console mixes kernel lines into the answers
# In Windows: delete a folder in the share; prints GONE or STAYS.
windel() {
	vps "net use X: /delete /y 2>\$null | Out-Null; \$o = net use X: \\\\$IP\\owners /user:owntest $PW 2>&1; if (\$LASTEXITCODE -ne 0) { 'MAP FAILED: ' + (\$o -join ' ') } else { Remove-Item -Recurse -Force 'X:\\$1' -ErrorAction SilentlyContinue; if (Test-Path 'X:\\$1') { 'STAYS' } else { 'GONE' }; net use X: /delete /y | Out-Null }" | tail -1
}
running() { for i in $(seq 1 40); do call GET /api/v1/apps | sed 's/^HTTP 200 //' | python3 -c "import sys,json; sys.exit(0 if any(a['name']=='rooter' and a['state']=='running' and not a.get('op') for a in json.load(sys.stdin)) else 1)" && return; sleep 3; done; echo "   (rooter does not run)"; }
app() { # [user line]: the app's JSON
	python3 - "${1:-}" <<'P'
import json,sys
print(json.dumps({"name":"rooter","acknowledged":True,"compose":"services:\n  rooter:\n    image: alpine:3\n"+sys.argv[1]+"    command: sh -c \"mkdir -p /media/x.trickplay; echo a > /media/x.trickplay/1.jpg; echo run >> /state/db; sleep 1d\"\n    init: true\n    volumes:\n      - ./state:/state\n      - /mnt/user/owners:/media\n    restart: unless-stopped\n"}).replace("'", "''"))
P
}
clean() { call DELETE '/api/v1/apps/rooter?data=1' >/dev/null; call DELETE /api/v1/shares/owners >/dev/null; call DELETE /api/v1/share-users/owntest >/dev/null; }

echo "===== 1. an app as root in a share"
clean
echo 'rm -rf /mnt/user/owners' | vm # what a stopped run left is fixed already and would not count
call POST /api/v1/share-users "{\"name\":\"owntest\",\"password\":\"$PW\"}" | cut -c1-80; echo
call POST /api/v1/shares '{"name":"owners","access":"private","users":["owntest"]}' | cut -c1-120; echo
R=$(call POST /api/v1/apps/check "$(app)"); ok "the check warns" '[[ $R == *"공유 계정으로 실행"* ]]' "$R"
call POST /api/v1/apps "$(app)" | cut -c1-120; echo
running; sleep 3
con 'stat -c "%U %n" /mnt/user/owners/x.trickplay /mnt/user/owners/x.trickplay/1.jpg' | tail -2
R=$(windel x.trickplay); ok "Windows cannot delete it (the problem)" '[ "$R" = STAYS ]' "$R"

echo "===== 2. fix now"
R=$(call POST /api/v1/shares/owners/fix-owners '{}'); ok "two entries fixed" '[[ $R == *"\"fixed\":2"* ]]' "$R"
R=$(windel x.trickplay); ok "Windows deletes it" '[ "$R" = GONE ]' "$R"

echo "===== 3. the daily pass"
# The scheduler counts down from when it was set: restart it at the new time.
# Hyper-V and timesyncd (openraidd restarts it) would set the clock back at
# once; both are off meanwhile.
timesync() { vps "Get-VMIntegrationService -VMName $FR_VM | Where-Object { \$_.Id -like '*2497F4DE-E9FA-4204-80E4-4B75C46419C0' } | $1-VMIntegrationService"; }
timesync Disable
vm <<'E' | grep : | tail -2 >"$TMP/daily"
mkdir -p "/mnt/user/owners/by root"; echo x > "/mnt/user/owners/by root/a"; chmod 444 "/mnt/user/owners/by root/a"; systemctl mask --runtime --now systemd-timesyncd; date -s "05:29:15" >/dev/null; systemctl restart openraidd; sleep 60; journalctl -u openraidd -n 40 --no-pager | grep -c "share owners fixed"; stat -c "%U:%G" /mnt/user/owners/*/ ; stat -c "%U:%G:%a" "/mnt/user/owners/by root/a"
E
echo 'systemctl unmask --runtime systemd-timesyncd; systemctl start systemd-timesyncd' | vm
timesync Enable
ok "root's files handed over at 05:30" 'grep -q nobody:users "$TMP/daily" && ! grep -q root "$TMP/daily"' "$(cat "$TMP/daily")"
ok "a locked file stays locked" 'grep -q nobody:users:444 "$TMP/daily"' "$(cat "$TMP/daily")"
R=$(call GET /api/v1/shares); ok "the share says how many" '[[ $R == *"ownersFixed\":2"* ]]' "$(grep -o '"name":"owners".*' <<<"$R") $(echo 'journalctl -u openraidd -b --no-pager | grep -E "starting|shutting|owners fixed|panic|Main process" | tail -8' | vm)"

echo "===== 4. the shared account"
call PUT /api/v1/apps/rooter "$(app $'    user: "${PUID}:${PGID}"\n')" | cut -c1-120; echo
sleep 3; running; sleep 3
vm <<'E' | tail -4 >"$TMP/sw"
C=$(docker ps -q -f name=rooter); docker exec $C id -u; D=$(docker inspect -f "{{range .Mounts}}{{if eq .Destination \"/state\"}}{{.Source}}{{end}}{{end}}" $C); stat -c "%U:%G" $D/db; wc -l < $D/db; stat -c "%U:%G" /mnt/user/owners/x.trickplay
E
ok "runs as nobody, its data moved over and grew" '[ "$(tr "\n" " " <"$TMP/sw")" = "65534 nobody:users 2 nobody:users " ]' "$(tr '\n' ' ' <"$TMP/sw")"
R=$(windel x.trickplay); ok "Windows deletes its new files at once" '[ "$R" = GONE ]' "$R"
clean
con 'rm -r /mnt/user/owners; echo removed' | tail -1
