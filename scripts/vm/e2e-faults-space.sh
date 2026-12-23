#!/usr/bin/env bash
# VM test, faults B: full disks (docs/ko/fault-tests.md 20–27, 52). Hot-adds a
# 4 GB disk as the SSD cache and removes it again. Needs a running array
# without a cache, and dist/iso/alpine-virt-*.iso.
set -u
cd "$(dirname "$0")/../.."
source scripts/vm/faultlib.sh
trap 'rm -rf "$TMP"' EXIT
C="$FR_WIN_DIR\\$FR_VM\\cache1.vhdx"
fault_start
problems() { body GET /api/v1/array | python3 -c "import sys,json; [print(p) for p in json.load(sys.stdin).get('problems') or []]"; }
plan() { # <op> <params>
	local id; id=$(body POST /api/v1/storage/plans "{\"op\":\"$1\",\"params\":$2}" | tee "$TMP/plan" | json_get id)
	[ -n "$id" ] || { cut -c1-200 "$TMP/plan"; return 1; }
	call POST "/api/v1/storage/plans/$id/apply" '{"acknowledged":true}' >/dev/null
	job
}
job() { for _ in $(seq 1 60); do sleep 2; R=$(body GET /api/v1/jobs | python3 -c "import sys,json; j=json.load(sys.stdin)[0]; print(j['kind'], j['state'], j.get('error') or '')" 2>/dev/null) || continue; [[ $R == *running* ]] || break; done; echo "   job: $R"; }
back() { for _ in $(seq 1 30); do sleep 2; call GET /api/v1/health 2>/dev/null | grep -q ok && call GET /api/v1/array | grep -q '"state":"started"' && return; done; echo "   (not back)"; }
call POST /api/v1/shares '{"name":"flt","access":"private","users":["flttest"]}' >/dev/null

echo "===== 22 23 the array's disks are full"
fill() { echo "for d in $1; do a=\$(df --output=avail -B1M /mnt/\$d | tail -1); fallocate -l \$((a-$2))M /mnt/\$d/.fltfill; done; df -h /mnt/disk? | tail -3" | vm; }
fill disk1 20; R=$(win flt "Set-Content \$d\\a x; if (Test-Path \$d\\a) {'WRITTEN'}"); check 22 "one disk full: files go to another" '[[ $R == *WRITTEN* ]]' "$R"
P=$(problems); check 22 "the full disk is told" '[[ $P == *disk1* ]]' "$P"
fill "disk2 disk3" 20; R=$(win flt "try { Set-Content \$d\\b x -ErrorAction Stop; 'WRITTEN' } catch { 'ERR ' + \$_.Exception.Message }; Get-Content \$d\\a"); P=$(problems)
check 23 "pool full: Windows gets an error, old files stay" '[[ $R == ERR* && $(tail -1 <<<"$R") == x ]]' "$R"; check 23 "told" '[[ $P == *"풀에 새 파일"* ]]' "$P"
echo 'rm -f /mnt/disk?/.fltfill' | vm

echo "===== 26 the parity disk is full"
echo 'p=$(findmnt -rno TARGET | grep -m1 parity); echo $p; a=$(df --output=avail -B1M $p | tail -1); fallocate -l $((a-1))M $p/.fltfill; fallocate -l 6000M /mnt/disk1/fltbig' | vm
plan force-sync '{}'
check 26 "sync says why" '[[ $R == *공간* || $R == *가득* ]]' "$R"
echo 'rm -f $(findmnt -rno TARGET | grep -m1 parity)/.fltfill /mnt/disk1/fltbig' | vm

echo "===== 24 25 the boot USB and /run are full"
echo 'dd if=/dev/zero of=/boot/fltfill bs=4M 2>/dev/null; cp /boot/config/openraid.yaml /tmp/before.yaml; df -h /boot | tail -1' | vm
R=$(call POST /api/v1/shares '{"name":"flt2","access":"private","users":["flttest"],"comment":"xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"}'); B=$(echo 'cmp /boot/config/openraid.yaml /tmp/before.yaml && echo SAME; tail -c 200 /boot/config/openraid.yaml | wc -c' | vm)
check 24 "a setting that cannot be saved: said, the old file stays" '[[ ( $R != "HTTP 2"* && $B == *SAME* ) || $R == "HTTP 2"* ]] && [[ $R == HTTP\ 2* || $R == *부팅\ USB에* ]]' "$R $B"
P=$(body GET /api/v1/system | grep -o '"configWarnings":[^]]*'); check 24 "the full USB is told" '[[ $P == *USB*공간* || $P == *USB*가득* ]]' "$(cut -c1-200 <<<"$P")"
echo 'rm -f /boot/fltfill; dd if=/dev/zero of=/run/fltfill bs=1M 2>/dev/null; df -h /run | tail -1' | vm
R=$(call GET /api/v1/shares | cut -c1-40; win flt "'SMB OK'"); check 25 "/run full: page and shares work" '[[ $R == *"HTTP 200"* && $R == *"SMB OK"* ]]' "$R"
echo 'rm -f /run/fltfill; systemctl --failed --no-legend' | vm; call DELETE /api/v1/shares/flt2 >/dev/null

echo "===== 52 a disk turns read-only"
echo 'mount -o remount,ro /mnt/disk2; grep " /mnt/disk2 " /proc/mounts' | vm; P=$(problems)
check 52 "told" '[[ $P == *disk2* && $P == *읽기* ]]' "$P"
echo 'mount -o remount,rw /mnt/disk2' | vm

echo "===== 20 21 27 the SSD is full"
vps "if (Test-Path '$C') { Get-VMHardDiskDrive $FR_VM | Where-Object Path -eq '$C' | Remove-VMHardDiskDrive; Remove-Item '$C' }; New-VHD -Path '$C' -SizeBytes 4GB -Dynamic | Out-Null; Add-VMHardDiskDrive -VMName $FR_VM -Path '$C'"
for _ in $(seq 1 25); do sleep 2; D=$(body GET /api/v1/disks | python3 -c "
import sys,json
print(next((d['id'] for d in json.load(sys.stdin) if d['role']=='unassigned' and not d['system'] and 4.2e9 < d['sizeBytes'] < 4.4e9), ''))"); [ -n "$D" ] && break; done
plan cache-create "{\"devices\":[\"$D\"],\"filesystem\":\"ext4\"}"; back
echo 'findmnt -no FSTYPE /mnt/cache; a=$(df --output=size -B1M /mnt/cache | tail -1); u=$(df --output=used -B1M /mnt/cache | tail -1); fallocate -l $((a*92/100-u))M /mnt/cache/.fltfill; df -h /mnt/cache | tail -1' | vm
P=$(problems); check 20 "SSD at 92 %: told before it is full" '[[ $P == *SSD* ]]' "$P"
echo 'rm /mnt/cache/.fltfill; mkdir /mnt/cache/.i; cd /mnt/cache/.i; n=$(df --output=iavail /mnt/cache | tail -1); python3 -c "
import os
for i in range($n):
  try: os.close(os.open(str(i),os.O_CREAT))
  except OSError as e: print(e); break"; df -i /mnt/cache | tail -1' | vm
P=$(problems); check 27 "no inodes left: told" '[[ $P == *파일\ 수가* ]]' "$P"
echo 'rm -rf /mnt/cache/.i' | vm
call POST /api/v1/apps "$(app_json fltdb $'    image: python:3.12-alpine\n    init: true\n    volumes: ["./d:/d"]\n    command: ["python","-uc","import sqlite3,time\\nc=sqlite3.connect(\'/d/x.db\')\\nc.execute(\'create table if not exists t(a)\')\\nwhile 1:\\n  try:\\n    c.execute(\'insert into t values(zeroblob(9000))\'); c.commit()\\n  except Exception as e: print(e); c.rollback()\\n  time.sleep(.2)"]')" | cut -c1-200; app_wait fltdb running || app_wait fltdb running || body GET /api/v1/apps | cut -c1-600
echo 'fallocate -l $(($(df --output=avail -B1M /mnt/cache | tail -1)-2))M /mnt/cache/.fltfill; dd if=/dev/zero of=/mnt/cache/.f2 bs=64k 2>/dev/null; sleep 4; docker logs --tail 1 $(docker ps -q -f name=fltdb)' | vm
R=$(call POST /api/v1/apps "$(app_json fltfull $'    image: nginx:alpine')"; sleep 14; body GET /api/v1/apps | python3 -c "import sys,json; [print(a['state'],a.get('error')) for a in json.load(sys.stdin) if a['name']=='fltfull']")
check 20 "an install on a full SSD: says why in Korean" '[[ $R == *공간* ]]' "$R"
R=$(echo 'rm -f /mnt/cache/.fltfill /mnt/cache/.f2; sleep 3; c=$(docker ps -q -f name=fltdb); docker exec $c python -c "import sqlite3;print(sqlite3.connect(\"/d/x.db\").execute(\"pragma integrity_check\").fetchone()[0])"; docker logs --since 1s $c 2>&1 | tail -1' | vm)
check 20 "the app's database is whole and goes on" '[[ $R == ok ]]' "$R"
for a in fltdb fltfull; do call DELETE "/api/v1/apps/$a?data=1" >/dev/null; done
cp dist/iso/alpine-virt-*.iso "$FR_WSL_DIR/alpine.iso"; vps "$(tlsok)\$c=New-Object Net.WebClient; \$c.UploadFile('https://$IP/api/v1/isos/flt.iso','PUT','$FR_WIN_DIR\\alpine.iso') | Out-Null"
{ echo 'base64 -d > /root/k.py <<K'; base64 scripts/vm/guestkeys.py; echo K; } | vm
call POST /api/v1/vms '{"name":"fltvm","os":"linux","cpus":1,"memoryMB":512,"diskGB":3,"iso":"flt.iso"}' | cut -c1-120; call POST /api/v1/vms/fltvm/start | cut -c1-120
echo 'fallocate -l $(($(df --output=avail -B1M /mnt/cache | tail -1)-300))M /mnt/cache/.fltfill; sleep 42; python3 /root/k.py fltvm type "root\n"; sleep 3; python3 /root/k.py fltvm type "dd if=/dev/urandom of=/dev/vda bs=1M count=900\n"; sleep 14; df -h /mnt/cache | tail -1' | vm
R=$(body GET /api/v1/vms | python3 -c "import sys,json; [print(v['state'], v.get('error') or '') for v in json.load(sys.stdin) if v['name']=='fltvm']"); P=$(problems)
check 21 "a VM fills the SSD: told" '[[ $P == *SSD* ]]' "$P"; check 21 "the paused VM says why" '[[ $R == paused*공간* ]]' "$R"
echo 'rm -f /mnt/cache/.fltfill' | vm; call POST /api/v1/vms/fltvm/start >/dev/null; sleep 5
R=$(body GET /api/v1/vms | python3 -c "import sys,json; [print(v['state'], v.get('error') or '') for v in json.load(sys.stdin) if v['name']=='fltvm']")
check 21 "with room again the VM goes on where it was" '[[ $R == running* ]]' "$R"
call POST '/api/v1/vms/fltvm/stop?force=1' >/dev/null; sleep 3; call DELETE '/api/v1/vms/fltvm?disk=1' >/dev/null; call DELETE /api/v1/isos/flt.iso >/dev/null

call DELETE /api/v1/shares/flt >/dev/null; call DELETE /api/v1/share-users/flttest >/dev/null; echo 'rm -rf /mnt/user/flt' | vm
plan cache-remove '{}'; back
vps "Get-VMHardDiskDrive $FR_VM | Where-Object Path -eq '$C' | Remove-VMHardDiskDrive; Remove-Item '$C'"; rm -f "$FR_WSL_DIR/alpine.iso"
echo done
