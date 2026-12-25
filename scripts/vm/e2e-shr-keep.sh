#!/usr/bin/env bash
# VM test: keep using a one-disk Synology SHR (btrfs) without formatting it.
# DESTROYS the VM's spare 10 GB disk. Needs the current image in the VM.
set -u
cd "$(dirname "$0")/../.."
source scripts/vm/vmlib.sh
source scripts/vm/netlib.sh
export FR_SCHEME=https
mkdir -p dist; T=$(mktemp -d -p dist); trap 'rm -rf "$T"' EXIT
pull_file /boot/config/openraid.yaml "$T/array.yaml"
grep -q 'backend: snapraid' "$T/array.yaml" || { echo "FAIL: no array config"; exit 1; }
grep -q tls_listen "$T/array.yaml" || sed -i 's|^\( *\)listen: .*|&\n\1tls_listen: ":443"|' "$T/array.yaml"
check() { [ "$2" = "$3" ] && echo "  ok: $1" || echo "  FAIL: $1: got '$2', expected '$3'"; }
last() { con "$1" | grep -v '^###' | tail -1; }
waitup() { for i in $(seq 1 40); do IP=$(vmip | tr -d '\r'); at "$IP" GET /api/v1/health 2>/dev/null | grep -q 'HTTP 200' && return; sleep 4; done; echo "  FAIL: web UI not up"; }
state() { at "$IP" GET /api/v1/array | grep -o '"state":"[a-z]*"' | head -1; }
DISK='/dev/$(lsblk -dbno NAME,SIZE | awk "\$2==10737418240{print \$1}")'
echo "== no array"
python3 - "$T/array.yaml" "$T/host.yaml" <<'PY'
import sys, re
s = open(sys.argv[1]).read()
s = re.sub(r'(?ms)^storage:.*?(?=^\S|\Z)', 'storage:\n  backend: host\n', s)
s = re.sub(r'(?ms)^(shares|share_users):.*?(?=^\S|\Z)', '', s)
open(sys.argv[2], 'w').write(s)
PY
apijson /api/v1/storage/plans '{"op":"stop"}' > "$T/p"; P=$(json_get id < "$T/p"); apijson "/api/v1/storage/plans/$P/apply" '{}' | cut -c1-80; sleep 5; vm_wait_job
push_file "$T/host.yaml" /boot/config/openraid.yaml
con 'systemctl restart openraidd; sleep 8; echo ok' >/dev/null; waitup
scripts/vm/e2e-shr-try.sh | grep -E "ok:|FAIL"
con "D=$DISK; echo \$D; (for p in 1 2; do sha256sum < \$D\$p; done; dd if=\${D}5 bs=1M count=1 status=none | sha256sum) | tee /boot/dsm" | grep -v '^###'
echo "== keep it"
ID=$(api /api/v1/disks | python3 -c "
import sys,json
print(next((d['id'] for d in json.load(sys.stdin) if d['sizeBytes']==10737418240), ''))")
apijson /api/v1/storage/plans "{\"op\":\"keep-shr\",\"params\":{\"id\":\"$ID\"}}" > "$T/p"; P=$(json_get id < "$T/p")
json_get confirm < "$T/p"
apijson "/api/v1/storage/plans/$P/apply" '{}' | cut -c1-100
apijson "/api/v1/storage/plans/$P/apply" '{"acknowledged":true}' | cut -c1-80; sleep 8
api /api/v1/jobs | python3 -c "
import sys,json
j=next((j for j in json.load(sys.stdin) if j['kind']=='keep-shr'), {'log': [], 'state': '(history moved)'})
for l in j['log'] or []: print('   ', l)
print('  ', j['state'], j.get('error') or '')"
sleep 15; waitup; check "array" "$(state)" '"state":"started"'
con 'ls /mnt/user; findmnt -no SOURCE,OPTIONS /mnt/disk1' | grep -v '^###'
FILES='find /mnt/user/docs /mnt/user/video -type f ! -name new -exec sha256sum {} + | sort | sha256sum | cut -c1-16'
SUM=$(last "$FILES"); echo "  files: $(last 'find /mnt/user/docs /mnt/user/video -type f | wc -l'), $SUM"
echo "== owned by a DSM user"
con 'sed -i "s/owner: .*/owner: 1026/" /boot/config/openraid.yaml; grep -A1 shr: /boot/config/openraid.yaml; chown -R 1026:100 /mnt/disk1/docs; systemctl stop mnt-user.mount mnt-disk1.mount; systemctl restart openraidd; sleep 15; findmnt -no OPTIONS /mnt/disk1' | grep -v '^###'; waitup
check "the share user owns them" "$(last 'stat -c %u:%g /mnt/user/docs')" 65534:100
# Not through the pool: this volume is smaller than its 4 GB reserve.
con 'ls -ldn /mnt/disk1/docs /mnt/user/docs; echo hi | setpriv --reuid 65534 --regid 100 --clear-groups tee /mnt/disk1/docs/new 2>&1' | grep -v '^###'
con 'mkdir -p /mnt/disk1/system/ov/l /mnt/disk1/system/ov/u /mnt/disk1/system/ov/w /run/ov; echo a > /mnt/disk1/system/ov/l/a; mount -t overlay overlay -o lowerdir=/mnt/disk1/system/ov/l,upperdir=/mnt/disk1/system/ov/u,workdir=/mnt/disk1/system/ov/w /run/ov && echo b >> /run/ov/a && umount /run/ov && echo "  ok: overlay (Docker)" || echo "  FAIL: overlay (Docker)"' | grep -E "ok:|FAIL" | grep -v '^###'
check "stored as the DSM user" "$(last 'umount /mnt/user; systemctl stop mnt-disk1.mount; mkdir -p /run/raw; mount /dev/mapper/openraid-disk1 /run/raw; stat -c %u:%g /run/raw/docs/new; umount /run/raw' )" 1026:100
echo "== restart"
con 'cat /proc/sys/kernel/random/boot_id > /boot/bid; systemd-run -q --on-active=3 systemctl reboot; echo ok' >/dev/null; sleep 60; waitup
check "really restarted" "$(last 'cmp -s /boot/bid /proc/sys/kernel/random/boot_id && echo no || echo yes; rm -f /boot/bid')" yes
sleep 20; check "array after the restart" "$(state)" '"state":"started"'
check "same files" "$(last "$FILES")" "$SUM"
check "file written before" "$(last 'cat /mnt/user/docs/new')" hi
echo "== stop"
apijson /api/v1/storage/plans '{"op":"stop"}' > "$T/p"; P=$(json_get id < "$T/p"); apijson "/api/v1/storage/plans/$P/apply" '{}' >/dev/null; sleep 5; vm_wait_job
check "nothing left open" "$(last 'dmsetup ls; losetup -a | grep -v squashfs')" "No devices found"
# Contents only: the disk may have another name (sdf, sdg) after a restart.
check "DSM system, RAID and LVM data untouched" "$(last "D=$DISK; echo \$D; (for p in 1 2; do sha256sum < \$D\$p; done; dd if=\${D}5 bs=1M count=1 status=none | sha256sum) | tee /dev/stderr | cmp - /boot/dsm && echo same || echo differs")" same
echo "== cleanup"
con "rm -f /boot/dsm; D=$DISK; wipefs -aq \${D}?* \$D; sgdisk -Z \$D >/dev/null; echo ok" >/dev/null
push_file "$T/array.yaml" /boot/config/openraid.yaml
con 'systemctl restart openraidd; sleep 15; echo ok' >/dev/null; waitup; state
echo done
