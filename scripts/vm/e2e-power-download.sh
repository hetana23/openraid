#!/usr/bin/env bash
# VM test: the power schedule waits for an app that downloads by itself (it
# has a .part file open for writing), and goes on when the download ended.
# About 7 minutes. SKIP_BUILD is not needed: it uses the image in the VM.
set -u
cd "$(dirname "$0")/../.."
source scripts/vm/faultlib.sh
ok() { if eval "$2"; then echo "   ok: $1"; else echo "   FAIL: $1 ${3:-}"; fi; }
state() { vps "(Get-VM $FR_VM).State" | tail -1; }
p() { body "$1" /api/v1/system/power-schedule "${2:-}"; }
NO_USER=1 fault_start
BACKUP=$(echo 'base64 -w0 /boot/config/openraid.yaml' | vm)

echo "== an app that downloads inside its own process"
call DELETE '/api/v1/apps/dl?data=1' >/dev/null
call POST /api/v1/apps "$(app_json dl '    image: python:3-alpine
    init: true
    command: ["python3", "-c", "import os,time; f=open(\"/tmp/a.mp4.part\",\"ab\"); [(f.write(b\"x\"),f.flush(),time.sleep(1)) for _ in iter(lambda: os.path.exists(\"/tmp/stop\"),True)]; f.close(); os.rename(\"/tmp/a.mp4.part\",\"/tmp/a.mp4\"); time.sleep(86400)"]')" | cut -c1-120; echo
app_wait dl running || app_wait dl running
R=$(echo 'docker ps --format "{{.Names}} {{.Status}}"; docker exec $(docker ps -qf name=dl) ls -l /tmp' | vm); ok "it downloads" '[[ $R == *"a.mp4.part"* ]]' "$R"
UP=$(echo 'cut -d. -f1 /proc/uptime; systemctl show -p ActiveEnterTimestampMonotonic --value openraidd' | vm | tr '\n' ' ')
set -- $UP; AGE=$(( $1 - $2 / 1000000 )); [ $AGE -lt 200 ] && sleep $((200 - AGE)) # it ignores the time in its first 3 minutes
NOW=$(echo 'date +%H:%M' | vm); OFF=$(date -d "$NOW 2 minutes" +%H:%M); ON=$(date -d "$NOW 120 minutes" +%H:%M)
echo "== off at $OFF must wait"
p PUT "{\"off\":\"$OFF\",\"on\":\"$ON\"}"; echo
sleep 230
ok "still on past $OFF" '[ "$(state)" = Running ]' "$(state)"
R=$(p GET); ok "says that it waits" '[[ $R == *"\"waiting\":true"* ]]' "$R"
R=$(echo 'journalctl -b -u openraidd -o cat | grep "waits for"' | vm); ok "for that file" '[[ $R == *"a.mp4.part"* ]]' "$R"
cp scripts/vm/ui-power.mjs "$FR_WSL_DIR/"
vps "[Console]::OutputEncoding=[Text.Encoding]::UTF8; node '$FR_WIN_DIR\\ui-power.mjs' $IP '$FR_WIN_DIR\\ui'"
echo 'docker exec $(docker ps -qf name=dl) touch /tmp/stop; date +"   download ended %T"' | vm
for i in $(seq 1 60); do [ "$(state)" = Off ] && break; sleep 4; done
ok "off after the download, the app still running ($(date +%T))" '[ "$(state)" = Off ]' "$(state)"

vps "Start-VM $FR_VM; Start-Sleep 60" >/dev/null; IP=$(vmip)
for i in $(seq 1 30); do [ "$(echo 'findmnt -n /mnt/user >/dev/null && echo up' | vm)" = up ] && break; sleep 4; done
app_wait dl running; call DELETE '/api/v1/apps/dl?data=1' >/dev/null
echo "echo $BACKUP | base64 -d > /boot/config/openraid.yaml; systemctl restart openraidd; sleep 15; echo restored" | vm
echo done
