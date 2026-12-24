#!/usr/bin/env bash
# VM test: the power schedule waits for a recording, and the daily tasks whose
# time passed while the NAS was off run once, 10 minutes after the start.
# Hyper-V does not wake a VM by its clock: the test switches it on. About
# 30 minutes, most of it the two waits of 10 minutes.
set -u
cd "$(dirname "$0")/../.."
source scripts/vm/faultlib.sh
ok() { if eval "$2"; then echo "   ok: $1"; else echo "   FAIL: $1 ${3:-}"; fi; }
state() { vps "(Get-VM $FR_VM).State" | tail -1; }
p() { body "$1" /api/v1/system/power-schedule "${2:-}"; }
NO_USER=1 fault_start
[ "$(echo 'findmnt -n /mnt/user >/dev/null && echo up' | vm)" = up ] || { echo "FAIL: no array"; exit 1; }
BACKUP=$(echo 'base64 -w0 /boot/config/openraid.yaml' | vm)

echo "== an app that records"
call DELETE '/api/v1/apps/rec?data=1' >/dev/null
call POST /api/v1/apps "$(app_json rec '    image: python:3-alpine
    init: true
    command: ["sh", "-c", "printf \"#!/usr/bin/env python3\\nimport time\\ntime.sleep(86400)\\n\" > /usr/local/bin/streamlink; chmod +x /usr/local/bin/streamlink; streamlink"]')" | cut -c1-120; echo
app_wait rec running || app_wait rec running
R=$(echo 'sleep 3; ps -eo args | grep [s]treamlink' | vm); ok "it records" '[[ $R == *"python3 /usr/local/bin/streamlink"* ]]' "$R"

UP=$(echo 'cut -d. -f1 /proc/uptime; systemctl show -p ActiveEnterTimestampMonotonic --value openraidd' | vm | tr '\n' ' ')
set -- $UP; AGE=$(( $1 - $2 / 1000000 )); [ $AGE -lt 200 ] && sleep $((200 - AGE)) # it ignores the time in its first 3 minutes
NOW=$(echo 'date +%H:%M' | vm); OFF=$(date -d "$NOW 2 minutes" +%H:%M); ON=$(date -d "$NOW 120 minutes" +%H:%M)
echo "== a recording runs: off at $OFF must wait"
p PUT "{\"off\":\"$OFF\",\"on\":\"$ON\"}"; echo
sleep 260
ok "still on 2 minutes past $OFF" '[ "$(state)" = Running ]' "$(state)"
R=$(p GET); ok "says that it waits" '[[ $R == *"\"waiting\":true"* ]]' "$R"
cp scripts/vm/ui-power.mjs "$FR_WSL_DIR/"
vps "[Console]::OutputEncoding=[Text.Encoding]::UTF8; node '$FR_WIN_DIR\\ui-power.mjs' $IP '$FR_WIN_DIR\\ui'"
echo "== leave work for the daily tasks (only now: the catch-up of this start may have run)"
call DELETE /api/v1/shares/catchup >/dev/null
call POST /api/v1/shares '{"name":"catchup","access":"public","recycle":true,"recycleDays":30}' | cut -c1-160; echo
vm <<'V'
cd /mnt/user/catchup && rm -rf .recycle '#recycle' && mkdir -p '#recycle/old' byroot && echo x > byroot/f && echo x > '#recycle/new'
chown -R 65534:100 '#recycle'; chown -R 0:0 byroot
# The bin goes by the time a file went in (ctime), which only the clock sets.
n=$(date +%s.%N); date -s '40 days ago' >/dev/null; echo x > '#recycle/old/f'; chown 65534:100 '#recycle/old/f'; date -s "@$n" >/dev/null
stat -c '%z %n' '#recycle/new' '#recycle/old/f'; date
grep -A8 'name: catchup' /boot/config/openraid.yaml
d=$(date -d '2 days ago' +%Y-%m-%dT%H:%M:%S%:z)
S=$(dirname $(ls /mnt/cache/system/jobs.json /mnt/user/system/jobs.json 2>/dev/null | head -1))
echo "state in $S"; ls $S
# As if the NAS was off at 04:40, 05:15 and 05:30 of the last two days.
echo "{\"ran\":{\"share-usage\":\"$d\",\"recycle-clean\":\"$d\",\"os-update-check\":\"$d\"},\"told\":{}}" > $S/schedule.json
V
call POST /api/v1/apps/rec/stop '{}' | cut -c1-80; echo; echo "   recording ended $(date +%T)"
sleep 15; ok "not at once" '[ "$(state)" = Running ]' "$(state)"
for i in $(seq 1 60); do [ "$(state)" = Off ] && break; sleep 4; done
ok "off after the recording ($(date +%T))" '[ "$(state)" = Off ]' "$(state)"
[ "$(state)" = Off ] || exit 1

echo "== on again: the missed tasks"
vps "Start-VM $FR_VM; Start-Sleep 60" >/dev/null; IP=$(vmip)
for i in $(seq 1 30); do [ "$(echo 'findmnt -n /mnt/user >/dev/null && echo up' | vm)" = up ] && break; sleep 4; done
seen() { vm <<'V'
echo "uptime $(cut -d. -f1 /proc/uptime)"
journalctl -b -u openraidd -o cat --no-pager | grep -E 'missed task|owners fixed|recycle bins'
stat -c '%u:%g %n' /mnt/user/catchup/byroot/f
ls '/mnt/user/catchup/#recycle'
cat /mnt/cache/system/schedule.json /mnt/user/system/schedule.json 2>/dev/null
V
}
A=$(seen); echo "$A" | sed 's/^/   /'
ok "nothing yet" '[[ $A != *"missed task"* && $A == *"0:0 /mnt"* ]]'
sleep 610; B=$(seen); echo "$B" | sed 's/^/   /'
ok "all three ran" '[ "$(grep -c "missed task starting" <<<"$B")" = 3 ]'
ok "root's file handed over" '[[ $B == *"65534:100 /mnt"* ]]'
ok "the old deleted file is gone, the new one stays" 'grep -qx new <<<"$B" && ! grep -qx old <<<"$B"'
echo "== the daemon starts again on the same day: not a second time"
p PUT '{"off":"","on":""}' >/dev/null
echo "$BACKUP" | sed 's/.*/echo "&" | base64 -d > \/boot\/config\/openraid.yaml; systemctl restart openraidd; date +"restarted %T"/' | vm
sleep 660; C=$(seen); echo "$C" | sed 's/^/   /'
ok "still three" '[ "$(grep -c "missed task starting" <<<"$C")" = 3 ]'
call DELETE '/api/v1/apps/rec?data=1' >/dev/null; call DELETE /api/v1/shares/catchup >/dev/null; echo 'rm -rf /mnt/user/catchup' | vm
echo done
