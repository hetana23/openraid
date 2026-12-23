#!/usr/bin/env bash
# VM test, faults E: power cuts, missing disks, broken settings
# (docs/ko/fault-tests.md 45–47, 49, 50, 54, 55). Needs a running array without
# a cache. The other E situations have their own tests: replace, stage3,
# rename, cache, plans.
set -u
cd "$(dirname "$0")/../.."
source scripts/vm/faultlib.sh
trap 'rm -rf "$TMP"' EXIT
fault_start
D="$FR_WIN_DIR\\$FR_VM"
problems() { body GET /api/v1/array | python3 -c "import sys,json; a=json.load(sys.stdin); print(a['state']); [print(p) for p in a.get('problems') or []]"; }
job() { for _ in $(seq 1 60); do sleep 2; R=$(body GET /api/v1/jobs | python3 -c "import sys,json; j=json.load(sys.stdin)[0]; print(j['kind'], j['state'], j.get('error') or '', ' '.join(j.get('reasons') or []))" 2>/dev/null) || continue; [[ $R == *running* ]] || break; done; echo "   job: $R"; }
plan() { local id; id=$(body POST /api/v1/storage/plans "{\"op\":\"$1\",\"params\":{}}" | json_get id); call POST "/api/v1/storage/plans/$id/apply" '{"acknowledged":true}' >/dev/null; job; }
up() { # wait for the page and the array after a boot
	for _ in $(seq 1 40); do sleep 3; IP=$(vmip); [[ $IP == *.*.*.* ]] && call GET /api/v1/array | grep -q '"state":"\(started\|degraded\)"' && return; done; echo "   (the array is not up)"; }
powercut() { vps "Stop-VM $FR_VM -TurnOff -Force; $1; Start-VM $FR_VM"; up; }
call POST /api/v1/shares '{"name":"flt","access":"private","users":["flttest"]}' >/dev/null
vm <<'E'
mkdir -p /mnt/user/flt/keep; for i in $(seq 1 60); do head -c 300000 /dev/urandom > /mnt/user/flt/keep/$i; done; chown -R nobody:users /mnt/user/flt
cd /mnt/user/flt/keep && sha256sum * > /boot/config/flt.sums; sync
E
kept() { echo 'cd /mnt/user/flt/keep && sha256sum -c --quiet /boot/config/flt.sums 2>&1 | tail -2 && echo WHOLE' | vm | tail -1; }
plan force-sync

echo "===== 46 power cut while SMB, a database and the settings are written"
call POST /api/v1/apps "$(app_json fltdb $'    image: python:3.12-alpine\n    init: true\n    restart: unless-stopped\n    volumes: ["./d:/d"]\n    command: ["python","-uc","import sqlite3,time\\nc=sqlite3.connect(\'/d/x.db\')\\nc.execute(\'create table if not exists t(a)\')\\nwhile 1: c.execute(\'insert into t values(zeroblob(9000))\'); c.commit()"]')" >/dev/null; app_wait fltdb running
(win flt "\$b=New-Object byte[] 4194304; try { \$f=[IO.File]::Create(\$d+'\\half'); 1..400 | ForEach-Object { \$f.Write(\$b,0,\$b.Length) } } catch {}" >/dev/null 2>&1 &)
(for i in 1 2 3 4 5 6 7 8; do call PUT /api/v1/shares/flt "{\"name\":\"flt\",\"access\":\"private\",\"users\":[\"flttest\"],\"comment\":\"n$i\"}"; done >/dev/null 2>&1 &)
sleep 4; powercut ""
check 46 "old files whole" '[ "$(kept)" = WHOLE ]'
R=$(body GET /api/v1/system | python3 -c "import sys,json; s=json.load(sys.stdin); print(s['configSource'], s['configWarnings'])"); check 46 "settings readable" '[[ $R == file* ]]' "$R"
app_wait fltdb running; R=$(echo 'c=$(docker ps -q -f name=fltdb); docker exec $c python -c "import sqlite3;print(sqlite3.connect(\"/d/x.db\",timeout=20).execute(\"pragma integrity_check\").fetchone()[0])"' | vm); check 46 "app database whole, app runs again" '[ "$R" = ok ]' "$R"

echo "===== 47 power cut during a sync"
echo 'fallocate -l 1 /mnt/user/flt/x; head -c 1500000000 /dev/urandom > /mnt/user/flt/big; sync' | vm
call POST /api/v1/storage/sync '{}' >/dev/null; sleep 4; R=$(body GET /api/v1/jobs | grep -o '"state":"[a-z]*"' | head -1); echo "   when cut: $R"; powercut ""
P=$(body GET /api/v1/array | grep -o '"syncInProgress":[a-z]*'); call POST /api/v1/storage/sync '{}' >/dev/null; job
check 47 "the next sync finishes, or says in plain words why not" '[[ $R == "sync succeeded"* || $R == *"강제 동기화"* ]]' "$P / $R"
[[ $R == *refused* ]] && plan force-sync; check 47 "then it is protected again" '[[ $R == *succeeded* && $(problems) == started ]]' "$R / $(problems)"
check 47 "files whole" '[ "$(kept)" = WHOLE ]'

echo "===== 55 many files deleted, then a sync"
echo 'mkdir -p /root/k; mv /mnt/user/flt/keep/* /root/k/; find /mnt/user/data -type f | wc -l' | vm
call POST /api/v1/storage/sync '{}' >/dev/null; job
check 55 "the sync is refused and says why" '[[ $R == *refused*삭제됨* ]]' "$R"
echo 'mv /root/k/* /mnt/user/flt/keep/; chown -R nobody:users /mnt/user/flt' | vm

echo "===== 54 broken settings files"
for how in empty garbage; do
	case $how in empty) c=': > /boot/config/openraid.yaml' ;; *) c='head -c 700 /dev/urandom > /boot/config/openraid.yaml' ;; esac
	echo "cp /boot/config/openraid.yaml /root/good.yaml; $c; systemctl restart openraidd; sleep 12; cp /root/good.yaml /root/g2" | vm
	R=$(body GET /api/v1/system | grep -o '"configSource":"[a-z]*"'); P=$(problems | head -1)
	check 54 "$how: runs on the copy, array up, told" '[[ $R == *backup* && $P == started ]]' "$R $P"
	echo 'cp /root/g2 /boot/config/openraid.yaml; sync; systemctl restart openraidd; sleep 10' | vm
done

echo "===== 45 the clock is wrong"
R=$(echo 'systemctl stop systemd-timesyncd; date -s "2020-01-01 00:00:00" >/dev/null; systemctl restart openraidd; sleep 10; systemctl is-active openraidd' | vm; call GET /api/v1/array | head -c 40; win flt "'SMB OK'")
check 45 "2020: page and shares work" '[[ $R == *"HTTP 200"* && $R == *"SMB OK"* ]]' "$R"
echo 'systemctl restart systemd-timesyncd; sleep 8; date' | vm

echo "===== 49 the parity disk is missing"
PD=$(echo 'lsblk -dno HCTL /dev/$(lsblk -no PKNAME $(findmnt -no SOURCE /mnt/parity1)) | tr -d " " | sed "s/.*://"' | vm); echo "   parity is disk no. $PD"
powercut "\$p=Get-VMHardDiskDrive $FR_VM | Where-Object ControllerLocation -eq $PD; \$p.Path | Set-Content '$FR_WIN_DIR\\flt-parity.txt'; \$p | Remove-VMHardDiskDrive"
P=$(problems); R=$(win flt "(Get-ChildItem \$d\\keep).Count"); check 49 "files still served, and told" '[[ $R == 60 && $P == *패리티* || $R == 60 && $P == *parity* ]]' "$R $P"
powercut "Add-VMHardDiskDrive -VMName $FR_VM -Path (Get-Content '$FR_WIN_DIR\\flt-parity.txt')"
P=$(problems); check 49 "back: normal again" '[[ $P == started* ]]' "$P"; check 49 "files whole" '[ "$(kept)" = WHOLE ]'
call DELETE '/api/v1/apps/fltdb?data=1' >/dev/null; call DELETE /api/v1/shares/flt >/dev/null; call DELETE /api/v1/share-users/flttest >/dev/null
echo 'rm -rf /mnt/user/flt /boot/config/flt.sums /root/k /root/good.yaml /root/g2' | vm; plan force-sync
echo done
