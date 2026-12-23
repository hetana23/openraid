#!/usr/bin/env bash
# VM end-to-end test of: notifications (event log; a channel that cannot be
# reached reports the error),
# real network info, A/B update (check → stage → reboot → confirm →
# rollback), automatic fallback from a broken slot, and boot USB removal.
#
# Builds two dev images: v1 is booted, v2 is signed as an update and put on
# a small FAT disk ("FRUPDATE") attached to the VM. Keeps the array config.
set -u
cd "$(dirname "$0")/../.."
source scripts/vm/vmlib.sh
export FR_SCHEME=https # installed config has tls_listen: plain HTTP redirects
TMP=${TMPDIR:-/tmp}
SKIP_BUILD=${SKIP_BUILD:-0} # 1: v1 is already booted (v2 is always built)
VMDIR='C:\freeraid-dev\freeraid-dev'
UPD="$VMDIR\\update.vhdx"
ok() { echo "  $*"; }
st() { api /api/v1/system/update | python3 -c "
import sys,json; s=json.load(sys.stdin); r=s['running']; o=s.get('other') or {}
print('  running', r['slot'], r['version'][:24], r['state'], '| other', o.get('slot'), (o.get('version') or '')[:24], o.get('state'), o.get('triesLeft'), '| staged', s['staged'], '| avail', (s.get('available') or {}).get('version','-')[:24], '|', s['disabled'] or s['checkError'])"; }
expect() { # <slot>: the NAS must be running from it
	local now; now=$(api /api/v1/system/update | python3 -c "import sys,json; print(json.load(sys.stdin)['running']['slot'])")
	[ "$now" = "$1" ] && ok "runs from slot $1, as expected" || echo "  FAIL: runs from slot $now, expected $1"
}
waitboot() { # wait for the API after a reboot
	sleep 50
	for i in $(seq 1 40); do [ -n "$(vmip)" ] && api /api/v1/health 2>/dev/null | grep -q ok && return 0; sleep 5; done
	echo "  (API not back)"; return 1
}

echo "===== 0. build and boot v1"
pull_file "$(echo /boot/config/openraid.yaml)" "$TMP/array.yaml" 2>/dev/null; grep -q "backend: snapraid" "$TMP/array.yaml" || pull_file /boot/config/freeraid.yaml "$TMP/array.yaml" # a VM from before the rename
grep -q 'backend: snapraid' "$TMP/array.yaml" || { echo "FAIL: could not read the array config"; exit 1; }
grep -v 'update_url' "$TMP/array.yaml" | sed 's/^system:$/system:\n    update_url: file:\/\/\/mnt\/update\/index.json/' > "$TMP/array-upd.yaml"
if [ "$SKIP_BUILD" != 1 ]; then
	make image-dev >"$TMP/build-v1.log" 2>&1 && make usb-img vhdx >/dev/null 2>&1 || { echo "FAIL: build v1"; exit 1; }
	V1=$(cat dist/slot/VERSION)-$(cat dist/slot/SERIAL)
	vm_update_boot
else
	V1="(booted)"
fi
push_file "$TMP/array-upd.yaml" /boot/config/openraid.yaml
con 'systemctl restart openraidd; sleep 10; cat /boot/loader/entries/*.conf | grep -E "^(version|options)"; cat /boot/loader/loader.conf | grep -v "^#"' | tail -4
ok "v1 = $V1"

echo "===== 1. notifications and network"
echo "  test through an unreachable channel (must report the delivery error):"
apijson /api/v1/notifications/test '{"name":"nowhere","type":"discord","enabled":true,"discord":{"webhook":"https://127.0.0.1:9/hook"}}' | cut -c1-140; echo
api /api/v1/network | python3 -c "import sys,json; [print('  nic', n['name'], n['up'], n['speedMbps'], n.get('addrs'), round(n['rxBytesPerSec'])) for n in json.load(sys.stdin)]"

echo "===== 2. build v2 and put it on an update disk"
# A clean tree pins the serial to the commit time (reproducible builds), so v2
# from the same commit would equal v1 and no update would be offered: stamp v2
# with the current time so it is always newer.
V2_EPOCH=$(date +%s)
make image-dev SOURCE_DATE_EPOCH=$V2_EPOCH >"$TMP/build-v2.log" 2>&1 && make usb-img SOURCE_DATE_EPOCH=$V2_EPOCH >/dev/null 2>&1 && make release-dev SOURCE_DATE_EPOCH=$V2_EPOCH >/dev/null 2>&1 || { echo "FAIL: build v2"; exit 1; }
[ "$(cat dist/slot/SERIAL)" = "$V2_EPOCH" ] || { echo "  FAIL: v2 serial $(cat dist/slot/SERIAL), expected $V2_EPOCH"; exit 1; }
V2=$(cat dist/slot/VERSION)-$(cat dist/slot/SERIAL)
ok "v2 = $V2"
SZ=$(( $(du -sm dist/release | cut -f1) + 64 ))
truncate -s 0 "$TMP/update.img"; truncate -s ${SZ}M "$TMP/update.img"
mkfs.vfat -F 32 -n FRUPDATE "$TMP/update.img" >/dev/null
MTOOLS_SKIP_CHECK=1 mcopy -s -i "$TMP/update.img" dist/release/* ::/
qemu-img convert -f raw -O vhdx -o subformat=dynamic "$TMP/update.img" "$TMP/update.vhdx"
cp "$TMP/update.vhdx" "$FR_WSL_DIR/freeraid-dev/update.vhdx"
vps "Get-VMHardDiskDrive $FR_VM | Where-Object Path -eq '$UPD' | Remove-VMHardDiskDrive; Add-VMHardDiskDrive -VMName $FR_VM -Path '$UPD'; Start-Sleep 8" >/dev/null
con 'udevadm settle; mkdir -p /mnt/update && mount -o ro /dev/disk/by-label/FRUPDATE /mnt/update && ls /mnt/update' | tail -2

echo "===== 3. check, stage, reboot into v2, confirm"
apipost /api/v1/system/update/check >/dev/null
st
api /api/v1/system/update | python3 -c "import sys,json; a=json.load(sys.stdin).get('available'); print('  update offered:', a['version'][:24] if a else 'NONE (v2 is not newer)')"
echo "  power cut while the update is written:"
# One PowerShell call, so the cut comes within the few seconds of writing.
vps "$(tlsok)\$c=New-Object Net.WebClient; \$c.Headers.Add('Content-Type','application/json'); [void]\$c.UploadString('$(vmbase)/api/v1/system/update/stage','{}'); Start-Sleep -Milliseconds 1200; Stop-VM $FR_VM -TurnOff -Force; Start-VM $FR_VM; Start-Sleep 20" >/dev/null; waitboot
expect a
con 'ls /boot/images | tr "\n" " " | sed "s/^/left behind: /"' | grep "left behind" | tail -1 # b.new: it was cut while writing
con 'mkdir -p /mnt/update; mount -o ro /dev/disk/by-label/FRUPDATE /mnt/update; ls /boot/loader/entries/ | grep -c .' | tail -1
apipost /api/v1/system/update/check >/dev/null
apipost /api/v1/system/update/stage >/dev/null; vm_wait_job
st
con 'ls /boot/loader/entries/; ls /boot/images/'
apipost /api/v1/system/reboot >/dev/null; waitboot
con 'cat /proc/cmdline | grep -o "live-media-path=[^ ]*"; ls /boot/loader/entries/' | tail -2
st
expect b
echo "  waiting for the boot confirmation (1 min after the array starts)..."
sleep 80
con 'ls /boot/loader/entries/' | tail -1
st

echo "===== 4. manual rollback to v1"
apipost /api/v1/system/update/rollback >/dev/null
con 'ls /boot/loader/entries/' | tail -1
apipost /api/v1/system/reboot >/dev/null; waitboot
con 'cat /proc/cmdline | grep -o "live-media-path=[^ ]*"' | tail -1
st
expect a

echo "===== 5. a broken slot falls back on its own"
echo "  break slot B (truncate its squashfs) and make it the next boot with 3 tries"
con 'cd /boot/loader/entries && for f in openraid-b*.conf; do mv "$f" openraid-b+3.conf; done; truncate -s 1M /boot/images/b/rootfs.squashfs; sync; ls' | tail -1
vps "Restart-VM $FR_VM -Force" >/dev/null
echo "  waiting for three failed boots (panic=30) and the fallback to A..."
sleep 240; waitboot
con 'cat /proc/cmdline | grep -o "live-media-path=[^ ]*"; ls /boot/loader/entries/' | tail -2
st
expect a

echo "===== 6. boot USB pulled out (device removed in the VM)"
con 'echo 1 > /sys/block/$(lsblk -no PKNAME /dev/disk/by-label/OPENRAID)/device/delete; sleep 3; ls /dev/disk/by-label/ | grep -c OPENRAID' | tail -1
sleep 5
api /api/v1/system | python3 -c "import sys,json; print('  warnings:', json.load(sys.stdin).get('configWarnings'))"
echo "  (waiting for the problem watcher)"; sleep 130
api /api/v1/notifications | python3 -c "import sys,json; n=[e for e in json.load(sys.stdin) if '부팅 USB' in e['message']]; print('  notification recorded:', bool(n), (n[0]['title'] + ' — ' + n[0]['message'][:60]) if n else '')"
echo "  bring it back"
con 'for h in /sys/class/scsi_host/host*/scan; do echo "- - -" > $h; done; sleep 5; ls /dev/disk/by-label/ | grep OPENRAID' | tail -1
api /api/v1/system >/dev/null # the warning check remounts /boot
sleep 3
con 'findmnt -n -o SOURCE,TARGET /boot || echo "  FAIL: /boot not mounted again"; ls /boot/config | head -3' | tail -4

echo "===== cleanup: detach the update disk"
vps "Get-VMHardDiskDrive $FR_VM | Where-Object Path -eq '$UPD' | Remove-VMHardDiskDrive" >/dev/null
echo done
