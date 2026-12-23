#!/usr/bin/env bash
# VM test, faults 14, 50, 51 (docs/ko/fault-tests.md): owners after a restore,
# the SSD gone with an app on it, a disk with unreadable places. Needs a
# running array without a cache.
set -u
cd "$(dirname "$0")/../.."
source scripts/vm/faultlib.sh
trap 'rm -rf "$TMP"' EXIT
C="$FR_WIN_DIR\\$FR_VM\\cache1.vhdx"
fault_start
problems() { body GET /api/v1/array | python3 -c "import sys,json; a=json.load(sys.stdin); print(a['state']); [print(p) for p in a.get('problems') or []]"; }
job() { for _ in $(seq 1 60); do sleep 2; R=$(body GET /api/v1/jobs | python3 -c "import sys,json; j=json.load(sys.stdin)[0]; print(j['kind'], j['state'], j.get('error') or '', ' '.join(j.get('reasons') or []))" 2>/dev/null) || continue; [[ $R == *running* ]] || break; done; echo "   job: $R"; }
plan() { local id; id=$(body POST /api/v1/storage/plans "{\"op\":\"$1\",\"params\":$2}" | json_get id); call POST "/api/v1/storage/plans/$id/apply" '{"acknowledged":true}' >/dev/null; job; }
back() { for _ in $(seq 1 40); do sleep 3; IP=$(vmip); [[ $IP == *.*.*.* ]] && call GET /api/v1/array | grep -q '"state":"\(started\|degraded\)"' && return; done; echo "   (the array is not up)"; }
APP=$'    image: alpine:3\n    init: true\n    restart: unless-stopped\n    volumes: ["./d:/d"]\n    command: sh -c "id -u >> /d/runs; sleep 1d"'

echo "===== 14 an app's folder from a backup"
call POST /api/v1/apps "$(app_json fltbak "$APP")" >/dev/null; app_wait fltbak running
D=$(echo 'docker inspect -f "{{range .Mounts}}{{.Source}}{{end}}" $(docker ps -q -f name=fltbak)' | vm)
echo "chown 65534:100 $D/runs; echo z > $D/other; chown 1000:1000 $D/other; chmod 640 $D/other" | vm
call POST /api/v1/apps/backup '{}' >/dev/null; job; app_wait fltbak running
echo "rm $D/other" | vm; AT=$(body GET /api/v1/apps/fltbak/backups | grep -o '20[0-9-]*T[0-9:+]*' | tail -1)
call POST /api/v1/apps/fltbak/restore "{\"at\":\"$AT\"}" | cut -c1-120; echo; sleep 4; app_wait fltbak running
R=$(echo "stat -c '%u:%g %a' $D/runs $D/other | tr '\n' ' '" | vm); check 14 "owners and modes as before" '[[ $R == "65534:100 "*"1000:1000 640 " ]]' "$R"
call DELETE '/api/v1/apps/fltbak?data=1' >/dev/null; echo 'rm -rf /mnt/user/backups/appdata/fltbak' | vm

echo "===== 51 places on a disk that cannot be read"
R=$(vm <<'E'
s=$(findmnt -no SOURCE /mnt/disk3); mkdir -p /mnt/disk3/flt51; head -c 8000000 /dev/urandom > /mnt/disk3/flt51/a; sync
E
); call POST /api/v1/storage/sync '{}' >/dev/null; job; [[ $R == *refused* ]] && plan force-sync '{}'
vm <<'E'
s=$(findmnt -no SOURCE /mnt/disk3); o=$(findmnt -no OPTIONS /mnt/disk3)
b=$(python3 - <<'P'
import fcntl,struct
f=open('/mnt/disk3/flt51/a','rb')
buf=bytearray(struct.pack('=QQLLLL',0,8000000,0,0,1,0)+bytes(56))
fcntl.ioctl(f,0xC020660B,buf); print(struct.unpack_from('=QQQ',buf,32)[1]//512)
P
)
n=$(blockdev --getsz $s); umount /mnt/disk3 || { echo "BUSY"; exit; }
printf "0 $b linear $s 0\n$b 64 error\n$((b+64)) $((n-b-64)) linear $s $((b+64))\n" | dmsetup create flterr && mount -t xfs /dev/mapper/flterr /mnt/disk3 && dd if=/mnt/disk3/flt51/a of=/dev/null bs=1M 2>&1 | tail -1
E
call POST /api/v1/storage/scrub '{"percent":100,"olderThanDays":0}' | cut -c1-150; echo; job; P=$(problems)
S=$(body GET /api/v1/array | grep -o '"errors":[0-9]*')
check 51 "the scrub finds it and it is told" '[[ $S != "\"errors\":0" && $R == */flt51/a* ]]' "$R / $S / $P"
echo 's=$(dmsetup deps -o devname flterr | sed "s/.*(\(.*\))/\/dev\/\1/"); umount /mnt/disk3; dmsetup remove flterr; systemctl restart mnt-disk3.mount || mount $s /mnt/disk3; findmnt -no SOURCE /mnt/disk3; rm -rf /mnt/disk3/flt51' | vm; plan force-sync '{}'

echo "===== 51 damaged content is brought back from parity"
echo 'mkdir -p /mnt/disk3/fltfix; cd /mnt/disk3/fltfix; for f in "it is '"'"'a" mine; do head -c 3000000 /dev/urandom > "$f"; done; chown -R 65534:100 .; sync; sha256sum "it is '"'"'a" | cut -c1-64 > /run/fltfix.sum' | vm
plan force-sync '{}'
echo 'cd /mnt/disk3/fltfix; for f in *; do touch -r "$f" /run/fltfix.t; printf XXXXXXXX | dd of="$f" bs=1 seek=1000000 conv=notrunc 2>/dev/null; touch -r /run/fltfix.t "$f"; done; sync; echo 3 > /proc/sys/vm/drop_caches' | vm
call POST /api/v1/storage/scrub '{"percent":100,"olderThanDays":0}' >/dev/null; job; S=$(body GET /api/v1/array | grep -o '"errors":[0-9]*')
check 51 "the scrub names the damaged file" '[[ $S != "\"errors\":0" && $R == *fltfix/* ]]' "$R / $S"
echo 'echo NEW > /mnt/disk3/fltfix/mine' | vm # my own later work
plan repair '{}'; echo "$R" | cut -c1-300
R=$(echo 'cd /mnt/disk3/fltfix; sha256sum it* | cut -c1-64 | cmp - /run/fltfix.sum && echo SAME; cat mine; ls | wc -l' | vm | tr '\n' ' ')
check 51 "repaired; a file changed since is left alone" '[[ $R == "SAME NEW 2 "* ]]' "$R"
echo 'rm -rf /mnt/disk3/fltfix /run/fltfix.*' | vm; plan force-sync '{}'

echo "===== 50 the SSD is gone, with an app on it"
vps "if (Test-Path '$C') { Get-VMHardDiskDrive $FR_VM | Where-Object Path -eq '$C' | Remove-VMHardDiskDrive; Remove-Item '$C' }; New-VHD -Path '$C' -SizeBytes 4GB -Dynamic | Out-Null; Add-VMHardDiskDrive -VMName $FR_VM -Path '$C'"
for _ in $(seq 1 25); do sleep 2; ID=$(body GET /api/v1/disks | python3 -c "
import sys,json
print(next((d['id'] for d in json.load(sys.stdin) if d['role']=='unassigned' and not d['system'] and 4.2e9 < d['sizeBytes'] < 4.4e9), ''))"); [ -n "$ID" ] && break; done
plan cache-create "{\"devices\":[\"$ID\"],\"filesystem\":\"xfs\"}"; sleep 6; back
call POST /api/v1/apps "$(app_json fltssd "$APP")" >/dev/null; app_wait fltssd running; echo 'sleep 2; sync' | vm
vps "Stop-VM $FR_VM -TurnOff -Force; Get-VMHardDiskDrive $FR_VM | Where-Object Path -eq '$C' | Remove-VMHardDiskDrive; Start-VM $FR_VM"; back; sleep 8
R=$(echo 'findmnt /mnt/cache >/dev/null && echo MOUNTED; ls /mnt/cache/appdata /mnt/cache/system/docker /mnt/cache/domains 2>/dev/null | wc -l; systemctl is-active docker; find /mnt/cache | head -5' | vm | tr '\n' ' '); P=$(problems); A=$(body GET /api/v1/system | grep -o '"configWarnings":[^]]*')
check 50 "nothing written to RAM, the app waits" '[[ $R == "0 inactive "* ]]' "$R"; check 50 "told" '[[ $P == *"SSD 풀의 디스크를 찾을 수 없습니다"* ]]' "$P $A"
vps "Stop-VM $FR_VM -Force; Add-VMHardDiskDrive -VMName $FR_VM -Path '$C'; Start-VM $FR_VM"; back
app_wait fltssd running; R=$(echo 'wc -l < /mnt/cache/appdata/fltssd/d/runs' | vm); check 50 "the SSD is back: the app too, with its data" '[ "$R" -ge 2 ]' "$R"
call DELETE '/api/v1/apps/fltssd?data=1' >/dev/null; sleep 5; plan cache-remove '{}'; sleep 6; back
vps "Get-VMHardDiskDrive $FR_VM | Where-Object Path -eq '$C' | Remove-VMHardDiskDrive; Remove-Item '$C'"
call DELETE /api/v1/share-users/flttest >/dev/null
echo done
