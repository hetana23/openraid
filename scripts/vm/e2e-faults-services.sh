#!/usr/bin/env bash
# VM test, faults F: what the NAS cannot do without dies or hangs by itself
# (docs/ko/fault-tests.md 59–64). Needs a running array with parity.
set -u
cd "$(dirname "$0")/../.."
source scripts/vm/faultlib.sh
trap 'rm -rf "$TMP"' EXIT
fault_start
D="$FR_WIN_DIR\\$FR_VM"
state() { body GET /api/v1/array | python3 -c "import sys,json; a=json.load(sys.stdin); print(a['state'], *(a.get('problems') or []), sep=' | ')"; }
notices() { body GET /api/v1/notifications | python3 -c "
import sys,json
for n in json.load(sys.stdin): print(n['time'][:19], n['title'], n['message'])"; }
T0=$(echo 'date +%FT%T' | vm)
told() { notices | awk -v t="$T0" '$1>=t' | grep -m1 "$1"; } # <text>: a notice since the test began
call POST /api/v1/shares '{"name":"flt","access":"private","users":["flttest"]}' >/dev/null
echo 'echo whole > /mnt/user/flt/keep; chown -R nobody:users /mnt/user/flt' | vm
svc() { printf '    image: python:3.12-alpine\n    init: true\n    restart: unless-stopped\n    volumes: ["%s:/d"]\n    command: ["sh","-c","%s"]' "$1" "$2"; }
call POST /api/v1/apps "$(app_json fltpool "$(svc /mnt/user/flt 'sleep 100000')")" >/dev/null
call POST /api/v1/apps "$(app_json fltelse "$(svc /tmp 'sleep 100000')")" >/dev/null
# "records" for 75 s after the file /tmp/go appears, not onto the pool
call POST /api/v1/apps "$(app_json fltrec "$(svc /mnt/user/flt 'echo '\''import time; time.sleep(75)'\'' > /tmp/yt-dlp; while [ ! -e /tmp/go ]; do sleep 1; done; rm /tmp/go; python /tmp/yt-dlp; sleep 100000')")" >/dev/null
for a in fltpool fltelse fltrec; do app_wait $a running; done
cat >"$TMP/lib" <<'E2'
started() { docker inspect -f '{{.State.StartedAt}}' $(docker ps -aq -f name=$1); }
sees() { docker exec $(docker ps -q -f name=$1) cat /d/keep 2>&1 | tail -1; }
until_ok() { local i; for i in $(seq 1 $1); do eval "$2" && { echo "after ${i}s"; return; }; sleep 1; done; echo "NOT in $1 s"; }
E2
run() { cat "$TMP/lib" - | vm; }

echo "===== 59 the pool's program dies"
R=$(run <<'E2'
e=$(started fltelse); docker exec $(docker ps -q -f name=fltrec) touch /tmp/go; sleep 2
pkill -9 -f mergerfs; sleep 0.5; ls /mnt/user >/dev/null 2>&1 && echo "still there?"
echo "pool: $(until_ok 40 'ls /mnt/user/flt >/dev/null 2>&1')"
echo "app: $(until_ok 40 '[ "$(sees fltpool)" = whole ]')"
echo "recorder left alone: $(pgrep -f /tmp/yt-dlp >/dev/null && echo yes)"
[ "$e" = "$(started fltelse)" ] && echo "other app: untouched"
E2
)
echo "$R" | sed 's/^/   /'
check 59 "the pool comes back by itself" '[[ $R == *"pool: after"* ]]' "$(echo "$R" | grep pool:)"
check 59 "the app sees its files again" '[[ $R == *"app: after"* ]]' "$(echo "$R" | grep app:)"
check 59 "an app without the pool is not touched" '[[ $R == *untouched* ]]'
check 59 "an app that records is not interrupted" '[[ $R == *"alone: yes"* ]]'
R=$(win flt "Get-Content \$d\\keep"); check 59 "Windows opens the file" '[[ $R == whole ]]' "$R"
R=$(told '저장소 풀을 다시 연결함'); check 59 "told, with the apps" '[[ $R == *fltpool* && $R == *fltrec* ]]' "$R"
R=$(state); check 59 "the page says normal" '[[ $R == started* && $R != *끊겨* ]]' "$R"
R=$(run <<<'until_ok 55 "[ \"\$(sees fltrec)\" = whole ]"'); [[ $R == NOT* ]] && R=$(run <<<'until_ok 55 "[ \"\$(sees fltrec)\" = whole ]"')
check 59 "after the recording that app is restarted too" '[[ $R == after* ]]' "$R"

echo "===== 60 file sharing dies"
R=$(run <<'E2'
kill -9 $(systemctl show -p MainPID --value smbd); sleep 0.5
echo "smbd: $(until_ok 20 'systemctl is-active -q smbd')"
echo "wsdd2: $(until_ok 45 'systemctl is-active -q wsdd2 && systemctl is-active -q smbd')"
systemctl kill -s KILL avahi-daemon; sleep 0.5; echo "avahi: $(until_ok 20 'systemctl is-active -q avahi-daemon')"
E2
)
check 60 "smbd, wsdd2 and avahi are back" '[[ $R != *NOT* && $R == *avahi* ]]' "$R"
R=$(win flt "Get-Content \$d\\keep"); check 60 "Windows opens the file" '[[ $R == whole ]]' "$R"
sleep 25; R=$(told '파일 공유가 꺼졌었음'); check 60 "told" '[ -n "$R" ]' "$R"
R=$(run <<'E2'
mkdir -p /run/systemd/system/smbd.service.d; printf '[Service]\nRestart=no\n' > /run/systemd/system/smbd.service.d/zz.conf; systemctl daemon-reload
kill -9 $(systemctl show -p MainPID --value smbd); sleep 0.5; until_ok 45 'systemctl is-active -q smbd'
rm -r /run/systemd/system/smbd.service.d; systemctl daemon-reload
E2
)
check 60 "openraidd starts it when systemd does not" '[[ $R == after* ]]' "$R"

echo "===== 61 stopping the array still works, nothing starts it again"
for op in stop start; do
	id=$(body POST /api/v1/storage/plans "{\"op\":\"$op\",\"params\":{}}" | json_get id)
	call POST "/api/v1/storage/plans/$id/apply" '{"acknowledged":true}' >/dev/null
	want=stopped; [ $op = start ] && want=started
	for _ in $(seq 1 30); do sleep 2; [[ $(state) == $want* ]] && break; done
	[ $op = stop ] && { sleep 40; R="$(state) / $(echo 'systemctl is-active smbd mnt-user.mount docker | tr "\n" " "' | vm)"; check 61 "stays stopped" '[[ $R == stopped* && $R != *" active"* ]]' "$R"; }
done
R=$(state); check 61 "starts again" '[[ $R == started* ]]' "$R"
app_wait fltpool running

echo "===== 62 openraidd hangs"
R=$(run <<'E2'
p=$(systemctl show -p MainPID --value openraidd); s=$(systemctl show -p MainPID --value smbd); a=$(started fltpool)
kill -STOP $p
for i in $(seq 1 17); do sleep 10; n=$(systemctl show -p MainPID --value openraidd); [ $n != 0 ] && [ $n != $p ] && break; done
echo "restarted after about $((i*10)) s: $([ $n != $p ] && echo yes)"
sleep 10; echo "shares and apps went on: $([ $s = $(systemctl show -p MainPID --value smbd) ] && [ "$a" = "$(started fltpool)" ] && ls /mnt/user >/dev/null && echo yes)"
E2
)
check 62 "systemd restarts it" '[[ $R == *"s: yes"* ]]' "$R"
check 62 "shares and apps go on" '[[ $R == *"on: yes"* ]]' "$R"
R=$(call GET /api/v1/array | cut -c1-30); check 62 "the page answers" '[[ $R == *"HTTP 200"* ]]' "$R"

up() { for _ in $(seq 1 50); do sleep 3; IP=$(vmip); [[ $IP == *.*.*.* ]] && call GET /api/v1/array | grep -q '"state":"\(started\|degraded\)"' && return; done; echo "   (the array is not up)"; }
echo "===== 63 a disk goes missing while it is off"
call DELETE '/api/v1/apps/fltrec?data=1' >/dev/null; call DELETE '/api/v1/apps/fltelse?data=1' >/dev/null
PD=$(echo 'lsblk -dno HCTL /dev/$(lsblk -no PKNAME $(findmnt -no SOURCE /mnt/parity1)) | tr -d " " | sed "s/.*://"' | vm)
T0=$(echo 'date +%FT%T' | vm)
vps "Stop-VM $FR_VM -Force; \$p=Get-VMHardDiskDrive $FR_VM | Where-Object ControllerLocation -eq $PD; \$p.Path | Set-Content '$FR_WIN_DIR\\flt-parity.txt'; \$p | Remove-VMHardDiskDrive; Start-VM $FR_VM"; up
for _ in $(seq 1 18); do sleep 10; R=$(told '문제 발생'); [ -n "$R" ] && break; done
check 63 "told after the start" '[[ $R == *parity* || $R == *패리티* ]]' "$R"
vps "Stop-VM $FR_VM -Force; Add-VMHardDiskDrive -VMName $FR_VM -Path (Get-Content '$FR_WIN_DIR\\flt-parity.txt'); Start-VM $FR_VM"; up

echo "===== 64 the whole system hangs (a software watchdog instead of the mainboard's)"
R=$(echo 'systemctl show -p RuntimeWatchdogUSec --value' | vm); check 64 "switched on in the image" '[ "$R" = 2min ]' "$R"
B=$(echo 'cat /proc/sys/kernel/random/boot_id; modprobe softdog; sleep 1; systemctl daemon-reexec; sleep 3; cat /sys/class/watchdog/watchdog0/state' | vm)
check 64 "systemd uses it" '[[ $B == *active && $B != *inactive ]]' "$B"
# Every CPU is taken for good: nothing else runs, as when the machine hangs.
# (Killing PID 1 is something else: systemd then switches the watchdog off.)
S=$(date +%s); vm <<'E2'
[ -e /sys/class/watchdog/watchdog0 ] && [ "$(hostname)" = "$(cat /etc/hostname)" ] && systemd-detect-virt -q || exit 1
cat > /run/hog.py <<'HOG'
import os, time
time.sleep(2)
for c in range(os.cpu_count()):
    if os.fork() == 0:
        os.sched_setaffinity(0, {c}); os.sched_setscheduler(0, os.SCHED_FIFO, os.sched_param(99))
        while True: pass
HOG
# Linux 6.12 keeps 5 % of each CPU for normal programs even so: that too.
mountpoint -q /sys/kernel/debug || mount -t debugfs none /sys/kernel/debug
for f in /sys/kernel/debug/sched/fair_server/cpu*/runtime; do echo 0 > $f; done
sync; echo -1 > /proc/sys/kernel/sched_rt_runtime_us; setsid python3 /run/hog.py >/dev/null 2>&1 </dev/null &
E2
sleep 100; for _ in $(seq 1 30); do sleep 5; IP=$(vmip); N=$(echo 'cat /proc/sys/kernel/random/boot_id' | vm 2>/dev/null); [[ $N == *-*-*-* && $B != *$N* ]] && break; done
check 64 "it restarts by itself" '[[ $N == *-*-*-* && $B != *$N* ]]' "after about $(($(date +%s) - S)) s"
up; R=$(echo 'cat /mnt/user/flt/keep' | vm); check 64 "the file is whole" '[ "$R" = whole ]' "$R"

call DELETE '/api/v1/apps/fltpool?data=1' >/dev/null; call DELETE /api/v1/shares/flt >/dev/null; call DELETE /api/v1/share-users/flttest >/dev/null
echo 'rm -rf /mnt/user/flt' | vm
echo done
