#!/usr/bin/env bash
# VM test: a Synology disk with a second disk (docs/ko/design-migration.md §5.1).
#   two  keep using a two-disk SHR: power cut, a disk that fails while writing,
#        the old disk again, a new disk instead
#   one  turn a one-disk SHR into a mirror, restart in the middle of the copy
# Uses imitated disks of its own (scripts/syno/disks.py); replaces the array
# config for the time of the test. Needs the current image in the VM.
#   scripts/vm/e2e-shr-mirror.sh [two] [one]
set -u
cd "$(dirname "$0")/../.."
source scripts/vm/vmlib.sh
source scripts/vm/netlib.sh
export FR_SCHEME=https SYNO_WORK="${SYNO_WORK:-$PWD/dist/syno}"
WIN='C:\freeraid-dev\syno' WSL=/mnt/c/freeraid-dev/syno
mkdir -p dist "$WSL"; T=$(mktemp -d -p dist)
check() { [ "$2" = "$3" ] && echo "  ok: $1" || echo "  FAIL: $1: got '$2', expected '$3'"; }
last() { con "$1" | grep -v '^###' | tail -1 | tr -d '\r'; }
plug() { for n in "$@"; do vps "Add-VMHardDiskDrive -VMName $FR_VM -Path '$WIN\\mir-$n.vhdx'"; done; }
unplug() { for n in "$@"; do vps "Get-VMHardDiskDrive $FR_VM | Where-Object Path -eq '$WIN\\mir-$n.vhdx' | Remove-VMHardDiskDrive"; done; }
waitup() { for i in $(seq 1 60); do IP=$(vmip | tr -d '\r'); at "$IP" GET /api/v1/health 2>/dev/null | grep -q 'HTTP 200' && return; sleep 2; done; echo "  FAIL: web UI not up"; }
# field <python expression on a (the array)>
field() { api /api/v1/array | python3 -c "
import sys,json
a=json.load(sys.stdin); m=(a.get('mirrors') or [{}])[0]
print($1)" 2>/dev/null; }
until_is() { local v; for i in $(seq 1 "${3:-60}"); do v=$(field "$1"); [ "$v" = "$2" ] && break; sleep 2; done; check "$1" "$v" "$2"; }
id_of() { local v; for i in $(seq 1 25); do v=$(api /api/v1/disks | python3 -c "
import sys,json
print(next((d['id'] for d in json.load(sys.stdin) if d['sizeBytes']==$1<<20 and d['state']!='missing'), ''))"); [ -n "$v" ] && break; sleep 2; done; echo "$v"; }
apply() { # op params
	apijson /api/v1/storage/plans "{\"op\":\"$1\",\"params\":$2}" > "$T/p"; local p; p=$(json_get id < "$T/p" 2>/dev/null)
	[ -n "$p" ] || { cat "$T/p"; echo; return 1; }
	apijson "/api/v1/storage/plans/$p/apply" '{"acknowledged":true}' > "$T/j"; }
job() { sleep 3; api /api/v1/jobs | python3 -c "
import sys,json
j=next((j for j in json.load(sys.stdin) if j['kind']=='$1'), None)
print('  job:', j['state'], j.get('error') or '') if j else print('  job: (history moved)')"; }
digest() { last "for s in photo video homes; do python3 /boot/mir-list.py /mnt/disk1/\$s; done | sha256sum | cut -c1-16"; }
reboot_vm() { con 'cat /proc/sys/kernel/random/boot_id > /boot/mir-bid; systemd-run -q --on-active=1 systemctl reboot; echo ok' >/dev/null; sleep 20; waitup; check "really restarted" "$(last 'cmp -s /boot/mir-bid /proc/sys/kernel/random/boot_id && echo no || echo yes')" yes; }
stop_array() { [ "$(field "a['state']")" = stopped ] || { apply stop '{}'; sleep 4; vm_wait_job; }; }
no_array() { stop_array; push_file "$T/host.yaml" /boot/config/openraid.yaml; con 'systemctl restart openraidd; sleep 3; echo ok' >/dev/null; waitup; }
cleanup() {
	no_array; unplug a b spare one new
	push_file "$T/array.yaml" /boot/config/openraid.yaml
	con 'rm -f /boot/mir-*; systemctl restart openraidd; sleep 10; echo ok' >/dev/null; waitup
	until_is "a['state']" started; rm -rf "$T" "$WSL"/mir-*.vhdx; }
disk() { qemu-img convert -f raw -O vhdx -o subformat=dynamic "$SYNO_WORK/disks/$1.raw" "$WSL/mir-$2.vhdx"; }
empty() { rm -f "$WSL/mir-$1.vhdx"; qemu-img create -q -f vhdx -o subformat=dynamic "$WSL/mir-$1.vhdx" "$2M"; }

python3 scripts/syno/disks.py shr-2disk shr-1disk
waitup
pull_file /boot/config/openraid.yaml "$T/array.yaml"
grep -q 'backend: snapraid' "$T/array.yaml" || { echo "FAIL: no array config"; exit 1; }
grep -q 'shr:' "$T/array.yaml" && { echo "FAIL: the config is left over from another test"; exit 1; }
trap cleanup EXIT
python3 - "$T/array.yaml" "$T/host.yaml" <<'PY'
import sys, re
s = open(sys.argv[1]).read()
s = re.sub(r'(?ms)^storage:.*?(?=^\S|\Z)', 'storage:\n  backend: host\n', s)
s = re.sub(r'(?ms)^(shares|share_users):.*?(?=^\S|\Z)', '', s)
open(sys.argv[2], 'w').write(s)
PY
python3 - "$T/list.py" <<'PY'
import re, sys
s = open('scripts/syno/migrate.py').read()
body = re.search(r"LIST = r'''\n(.*?)'''", s, re.S).group(1)
open(sys.argv[1], 'w').write(body + "l=listing(sys.argv[1]); print(len(l), hashlib.sha256('\\n'.join(l).encode()).hexdigest())\n")
PY
no_array
push_file "$T/list.py" /boot/mir-list.py

two() {
	echo "== two disks: keep using them"
	disk shr-2disk/0 a; disk shr-2disk/1 b; empty spare 1600
	plug a; A=$(id_of 1200)
	apply keep-shr "{\"id\":\"$A\"}"; check "one of two disks is refused" "$(grep -c '다른 디스크도 연결' "$T/p" "$T/j" | grep -c ':1')" 1
	plug b; B=$(id_of 1500)
	apply keep-shr "{\"id\":\"$A\"}"; job keep-shr; sleep 6; waitup
	until_is "a['state']" started; until_is "m.get('state')" ok; check "protected" "$(field "a['protected'], a['parityMode'], [p for p in a['problems'] or [] if 'min_free' not in p]")" "True mirror []"
	check "space counted once" "$(field "a['dataDisks'], a['sizeBytes'] < 1300<<20")" "1 True"
	con 'ls /mnt/disk1; mkdir -p /mnt/disk1/photo/openraid; head -c 20000000 /dev/urandom > /mnt/disk1/photo/openraid/new.bin; sync' | grep -v '^###'
	SUM=$(digest); echo "  files: $SUM"
	apijson /api/v1/storage/plans "{\"op\":\"add-disk\",\"params\":{\"id\":\"$B\",\"role\":\"data\"}}" > "$T/r"; check "the second disk cannot be formatted" "$(grep -c '이미 어레이의' "$T/r")" 1
	echo "== power cut while writing"
	con 'systemd-run -q --collect bash -c "while :; do head -c 5000000 /dev/urandom > /mnt/disk1/homes/busy.\$((RANDOM%5)); done"; sleep 2; echo ok' >/dev/null
	vps "Stop-VM $FR_VM -TurnOff -Force; Start-Sleep 1; Start-VM $FR_VM"; waitup
	until_is "a['state']" started; until_is "a['protected']" True
	con 'rm -f /mnt/disk1/homes/busy.*; sync' >/dev/null; check "all files" "$(digest)" "$SUM"; until_is "m.get('state')" ok
	check "both disks are the same" "$(last 'echo check > /sys/block/md201/md/sync_action; sleep 1; mdadm --wait /dev/md201; cat /sys/block/md201/md/mismatch_cnt')" 0
	echo "== the slot's own disk fails while writing"
	con 'systemd-run -q --unit=busy --collect bash -c "while :; do head -c 5000000 /dev/urandom > /mnt/disk1/homes/busy.\$((RANDOM%5)) || touch /run/werr; sleep .2; done"; sleep 1; echo ok' >/dev/null
	unplug a; sleep 5
	check "writing went on" "$(last 'systemctl is-active busy; systemctl stop busy; rm -f /mnt/disk1/homes/busy.*; [ -e /run/werr ] && echo errors || echo fine')" fine
	until_is "a['state'], a['protected'], m.get('state')" "degraded False degraded"; field "a['problems']"
	con 'echo late > /mnt/disk1/photo/openraid/late.txt; sync' >/dev/null; SUM=$(digest)
	reboot_vm; until_is "a['state']" degraded; check "all files with one disk" "$(digest)" "$SUM"
	echo "== the old disk again"
	plug a; reboot_vm; until_is "m.get('rejoin')" "$A"; check "the newer disk wins" "$(digest)" "$SUM"
	apply shr-mirror "{\"slot\":\"disk1\",\"id\":\"$B\"}"; check "the good disk cannot be erased" "$(grep -c '이미 disk1' "$T/p")" 1
	apply shr-mirror "{\"slot\":\"disk1\",\"id\":\"$A\"}"; job shr-mirror; sleep 6; waitup; until_is "m.get('state')" ok; until_is "a['protected']" True
	check "all files" "$(digest)" "$SUM"
	echo "== a new disk instead of the second one"
	unplug a; plug spare; S=$(id_of 1600); until_is "m.get('state')" degraded
	apply shr-mirror "{\"slot\":\"disk1\",\"id\":\"$S\"}"; job shr-mirror; sleep 6; waitup; until_is "m.get('state')" ok
	check "saved" "$(last "grep -c -E '$B|$S' /boot/config/openraid.yaml")" 2
	unplug b; reboot_vm; until_is "a['state']" degraded; check "all files from the new disk alone" "$(digest)" "$SUM"
	no_array; unplug spare
	check "nothing left open" "$(last 'dmsetup ls; grep -c ^md /proc/mdstat')" 0
}

one() {
	echo "== one disk: make it a mirror"
	disk shr-1disk/0 one; empty new 1400; empty spare 1100
	plug one spare; O=$(id_of 1200); L=$(id_of 1100)
	apply keep-shr "{\"id\":\"$O\"}"; job keep-shr; sleep 6; waitup
	until_is "a['state'], a['protected'], m.get('state')" "started False none"
	con 'btrfs subvolume create /mnt/disk1/docker >/dev/null; echo c > /mnt/disk1/docker/c; echo direct > /mnt/disk1/photo/direct.txt; sync' >/dev/null; SUM=$(digest)
	apply shr-mirror "{\"slot\":\"disk1\",\"id\":\"$L\"}"; check "a smaller disk is refused" "$(grep -c '이상이어야' "$T/p")" 1
	unplug spare; plug new; N=$(id_of 1400)
	apply shr-mirror "{\"slot\":\"disk1\",\"id\":\"$N\"}"; job shr-mirror; sleep 8; waitup
	echo "== the copy, restarted in the middle"
	# Again and slowly: the first one may be over already.
	until_is "m.get('state')" ok; check "least copy speed" "$(last 'cut -d" " -f1 /sys/block/md201/md/sync_speed_min')" 50000
	con 'D=$(readlink -f /dev/disk/by-id/'"$N"'-part5); mdadm /dev/md201 --fail $D --remove $D; cd /sys/block/md201/md; echo 3000 > sync_speed_min; echo 6000 > sync_speed_max; mdadm /dev/md201 --add $D' >/dev/null
	until_is "a['state'], a['protected'], m.get('state')" "started False copying"
	con 'echo during > /mnt/disk1/photo/during.txt; sync' >/dev/null; SUM=$(digest)
	# The kernel notes how far it is every 1/16 (or 5 minutes).
	for i in $(seq 1 40); do P=$(field "m['percent']"); [ "${P:-0}" -ge 15 ] && break; sleep 2; done; echo "  copied before the restart: $P %"
	reboot_vm; until_is "m.get('state'), a['protected']" "ok True"
	MB=$(last 'journalctl -b -u openraidd -o cat | grep "mirror copy goes on" | grep -oE "copiedMB[^0-9]*[0-9]+" | grep -oE "[0-9]+$" | head -1')
	check "the copy went on where it was ($MB of 1145 MB)" "$([ "${MB:-0}" -ge 100 ] && echo yes)" yes
	check "both disks are the same" "$(last 'echo check > /sys/block/md201/md/sync_action; sleep 1; mdadm --wait /dev/md201; cat /sys/block/md201/md/mismatch_cnt')" 0
	unplug one; reboot_vm; until_is "a['state']" degraded
	check "all files from the new disk alone" "$(digest)" "$SUM"; check "and the other folders" "$(last 'cat /mnt/disk1/docker/c')" c
	stop_array; check "volume check" "$(last 'mdadm --assemble --run /dev/md201 /dev/disk/by-id/'"$N"'-part5 >/dev/null 2>&1; vgchange -qq -ay vg1000; btrfs check --readonly /dev/vg1000/lv >/dev/null 2>&1 && echo good || echo bad; vgchange -qq -an vg1000; mdadm --stop /dev/md201 >/dev/null 2>&1')" good
	no_array; unplug new
}
for p in ${*:-two one}; do $p; done
echo "== cleanup"
