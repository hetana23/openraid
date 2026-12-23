#!/usr/bin/env bash
# VM end-to-end test of updating an install made before the rename to
# OpenRAID (freeRaid: boot USB labelled FREERAID, /boot/config/freeraid.yaml,
# boot entries freeraid-*, apps with x-freeraid) — the real NAS's case:
#  0. the VM runs an old image (booted by an earlier test, console root/freeraid)
#  1. what the old install has
#  2. build the new version, offer it as an update, stage it, reboot into it
#  3. the new version runs on the old stick: same settings file and host
#     name, entries keep their names, the label link, shares and an app with
#     x-freeraid, the old console command name
#  4. a change made by the new version, then a rollback to the old one:
#     it boots and sees that change (one settings file, nothing renamed)
#  5. back to the new version (update again)
# Expects the VM to run an image from before the rename with a running array.
set -u
cd "$(dirname "$0")/../.."
source scripts/vm/vmlib.sh
export FR_SCHEME=https
TMP=${TMPDIR:-/tmp}
VMDIR='C:\freeraid-dev\freeraid-dev'
UPD="$VMDIR\\update.vhdx"
ok() { if eval "$2"; then echo "   ok: $1"; else echo "   FAIL: $1"; fi; }
st() { api /api/v1/system/update | python3 -c "
import sys,json; s=json.load(sys.stdin); r=s['running']; o=s.get('other') or {}
print('   running', r['slot'], r['version'][:28], r['state'], '| other', o.get('slot'), (o.get('version') or '')[:28], o.get('state'), '| staged', s['staged'], '|', s['disabled'] or s['checkError'])"; }
slot() { api /api/v1/system/update | python3 -c "import sys,json; print(json.load(sys.stdin)['running']['slot'])"; }
waitboot() {
	sleep 50
	for i in $(seq 1 40); do [ -n "$(vmip)" ] && api /api/v1/health 2>/dev/null | grep -q ok && return 0; sleep 5; done
	echo "   (API not back)"; return 1
}
state() { # what the install looks like now
	con 'ls /boot/config/ | tr "\n" " "; echo; ls /boot/loader/entries/ | tr "\n" " "; echo; hostname; ls -l /dev/disk/by-label/ | grep -oE "(FREE|OPEN)RAID -> [^ ]*" | tr "\n" " "; echo; findmnt -n -o SOURCE /boot; grep -c "" /boot/config/freeraid.yaml 2>/dev/null; ls /usr/bin/*raid* | tr "\n" " "' | tail -7
}
vm_sync_scripts

echo "===== 0. the VM runs an old image"
vps "if ((Get-VM $FR_VM).State -ne 'Running') { Start-VM $FR_VM; Start-Sleep 60 }" >/dev/null
waitboot >/dev/null
export FR_CON_PW=freeraid
con 'cat /usr/lib/freeraid/release.json; ls /boot/config/freeraid.yaml' | tail -2
grep -q freeraid <(con 'ls /boot/loader/entries/') || { echo "FAIL: the VM does not run an image from before the rename"; exit 1; }
OLD=$(slot)

echo "===== 1. the old install, with an app that uses x-freeraid"
pull_file /boot/config/freeraid.yaml "$TMP/legacy.yaml"
grep -v 'update_url' "$TMP/legacy.yaml" | sed 's/^system:$/system:\n    update_url: file:\/\/\/mnt\/update\/index.json/' > "$TMP/legacy-upd.yaml"
push_file "$TMP/legacy-upd.yaml" /boot/config/freeraid.yaml
con 'systemctl restart freeraidd; sleep 12; echo restarted' | tail -1
apijson /api/v1/apps '{"name":"legacyweb","compose":"services:\n  legacyweb:\n    image: traefik/whoami\n    network_mode: host\n    environment: [WHOAMI_PORT_NUMBER=8030]\n    restart: unless-stopped\nx-freeraid:\n  ports: [8030]\n  webui: http://[IP]:[PORT:8030]/\n","acknowledged":true}' | cut -c1-200; echo
sleep 20
api /api/v1/apps | python3 -c "import sys,json; [print('   app', a['name'], a.get('state'), a.get('webUrl') or a.get('web') or '') for a in json.load(sys.stdin) if a['name']=='legacyweb']"
state

echo "===== 2. the new version as an update"
V2_EPOCH=$(date +%s)
make image-dev SOURCE_DATE_EPOCH=$V2_EPOCH >"$TMP/build-new.log" 2>&1 && make usb-img SOURCE_DATE_EPOCH=$V2_EPOCH >/dev/null 2>&1 && make release-dev SOURCE_DATE_EPOCH=$V2_EPOCH >/dev/null 2>&1 || { echo "FAIL: build"; exit 1; }
echo "   new = $(cat dist/slot/VERSION)-$(cat dist/slot/SERIAL)"
SZ=$(( $(du -sm dist/release | cut -f1) + 64 ))
truncate -s 0 "$TMP/update.img"; truncate -s ${SZ}M "$TMP/update.img"
mkfs.vfat -F 32 -n FRUPDATE "$TMP/update.img" >/dev/null
MTOOLS_SKIP_CHECK=1 mcopy -s -i "$TMP/update.img" dist/release/* ::/
qemu-img convert -f raw -O vhdx -o subformat=dynamic "$TMP/update.img" "$TMP/update.vhdx"
cp "$TMP/update.vhdx" "$FR_WSL_DIR/freeraid-dev/update.vhdx"
vps "Get-VMHardDiskDrive $FR_VM | Where-Object Path -eq '$UPD' | Remove-VMHardDiskDrive; Add-VMHardDiskDrive -VMName $FR_VM -Path '$UPD'; Start-Sleep 8" >/dev/null
con 'udevadm settle; mkdir -p /mnt/update && mount -o ro /dev/disk/by-label/FRUPDATE /mnt/update && ls /mnt/update | tr "\n" " "' | tail -1
apipost /api/v1/system/update/check >/dev/null
apipost /api/v1/system/update/stage >/dev/null; vm_wait_job
st
con 'ls /boot/loader/entries/; grep -h sort-key /boot/loader/entries/*' | tail -3
apipost /api/v1/system/reboot >/dev/null; waitboot

echo "===== 3. the new version on the old stick"
export FR_CON_PW=openraid
NEW=$(slot)
ok "boots the new slot ($OLD -> $NEW)" '[ "$NEW" != "$OLD" ]'
st
con 'cat /usr/lib/openraid/release.json' | tail -1
OUT=$(state); echo "$OUT"
ok "settings stay in freeraid.yaml (no openraid.yaml made)" '! grep -q "openraid.yaml" <<<"$OUT" && grep -q "freeraid.yaml" <<<"$OUT"'
ok "host name stays freeraid" 'grep -qx "freeraid" <<<"$OUT"'
ok "boot entries keep their names" '! grep -q "openraid-" <<<"$OUT"'
ok "label link OPENRAID -> the FREERAID stick" 'grep -q "OPENRAID ->" <<<"$OUT" && grep -q "FREERAID ->" <<<"$OUT"'
UI=$(vps "$(tlsok)try { (New-Object Net.WebClient).DownloadString('$(vmbase)/') } catch { 'ERR ' + \$_.Exception.Message }") # Invoke-WebRequest trips over the certificate callback
ok "web UI loads (settings name the old web folder)" 'grep -q "<title>\|_app/" <<<"$UI"'
api /api/v1/array | python3 -c "import sys,json; a=json.load(sys.stdin); print('   array:', a['state'], a['dataDisks'], 'data', a['parityDisks'], 'parity')"
api /api/v1/shares | python3 -c "import sys,json; print('   shares:', [s['name'] for s in json.load(sys.stdin)])"
api /api/v1/apps | python3 -c "import sys,json; [print('   app', a['name'], a.get('state')) for a in json.load(sys.stdin) if a['name']=='legacyweb']"
con 'nft list ruleset | grep -c "8030"; systemctl is-active openraidd smbd; freeraid status 2>&1 | head -2; openraid status 2>&1 | head -1' | tail -5
echo "   waiting for the boot confirmation..."
sleep 80
con 'ls /boot/loader/entries/ | tr "\n" " "' | tail -1

echo "===== 4. a change in the new version, then back to the old one"
api_put() { vps "$(tlsok)try { \$r=Invoke-WebRequest -UseBasicParsing -Method PUT -Uri '$(vmbase)$1' -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes('$2')); 'HTTP ' + [int]\$r.StatusCode } catch { 'HTTP ' + [int]\$_.Exception.Response.StatusCode + ' ' + \$_.ErrorDetails.Message }"; }
api_put /api/v1/system/settings '{"hostname":"freeraid","timezone":"Asia/Seoul","ntpServers":["time.google.com"]}'
con 'grep -A3 "ntp" /boot/config/freeraid.yaml | head -3; ls /boot/config/openraid.yaml 2>&1 | tail -1' | tail -4
apipost /api/v1/system/update/rollback >/dev/null
apipost /api/v1/system/reboot >/dev/null; waitboot
export FR_CON_PW=freeraid
ok "back on the old slot" '[ "$(slot)" = "$OLD" ]'
st
api /api/v1/system/settings | python3 -c "import sys,json; s=json.load(sys.stdin); print('   old version sees:', s.get('hostname'), s.get('ntpServers'))"
api /api/v1/array | python3 -c "import sys,json; a=json.load(sys.stdin); print('   array:', a['state'])"
con 'ls /boot/loader/entries/ | tr "\n" " "' | tail -1

echo "===== 5. forward again to the new version"
con 'mkdir -p /mnt/update && mount -o ro /dev/disk/by-label/FRUPDATE /mnt/update 2>/dev/null; ls /mnt/update | wc -l' | tail -1
apipost /api/v1/system/update/check >/dev/null
apipost /api/v1/system/update/stage >/dev/null; vm_wait_job
apipost /api/v1/system/reboot >/dev/null; waitboot
export FR_CON_PW=openraid
ok "on the new version again" '[ "$(slot)" = "$NEW" ]'
st
vps "$(tlsok)Invoke-WebRequest -UseBasicParsing -Method DELETE -Uri '$(vmbase)/api/v1/apps/legacyweb' | Out-Null" >/dev/null 2>&1
vps "Get-VMHardDiskDrive $FR_VM | Where-Object Path -eq '$UPD' | Remove-VMHardDiskDrive" >/dev/null
echo done
