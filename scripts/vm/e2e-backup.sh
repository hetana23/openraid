#!/usr/bin/env bash
# VM end-to-end test of the settings backup (docs/ko/design-settings.md §9):
#  1. download: contents (no admin password, no host keys)
#  2. running array: delete the shares, change the schedule, restore — both
#     come back, the disks stay
#  3. new boot USB (settings folder emptied): restore brings the array back
#     without formatting; files are intact
#  4. the same with one disk missing: everything but the array
# Expects a running array; keeps its config.
set -u
cd "$(dirname "$0")/../.."
source scripts/vm/vmlib.sh
source scripts/vm/netlib.sh
TMP=${TMPDIR:-/tmp}
SKIP_BUILD=${SKIP_BUILD:-0}
DL='C:\freeraid-dev\settings-backup.tar.gz'
restore() { # <query>: upload the backup, print the answer
	vps "$(FR_SCHEME=https tlsok)\$c=New-Object Net.WebClient; \$c.Headers.Add('Content-Type','application/gzip'); try { [Text.Encoding]::UTF8.GetString(\$c.UploadData('https://$IP/api/v1/system/config-restore$1','POST',[IO.File]::ReadAllBytes('$DL'))) } catch { \$r=\$_.Exception.InnerException.Response; 'HTTP ' + [int]\$r.StatusCode + ' ' + (New-Object IO.StreamReader(\$r.GetResponseStream())).ReadToEnd() }" | python3 -c "
import sys,json
t=sys.stdin.read()
try: p=json.loads(t)
except Exception: print('  ', t[:300]); sys.exit()
for k in ('restores','keeps','warnings'):
  for x in p[k]: print('  ', k+':', x)"; }
state() { at "$IP" GET /api/v1/array | sed 's/^HTTP 200 //' | python3 -c "import sys,json; a=json.load(sys.stdin); print('   array:', a['state'], a['dataDisks'], 'data', a['parityDisks'], 'parity')"
	at "$IP" GET /api/v1/shares | sed 's/^HTTP 200 //' | python3 -c "import sys,json; print('   shares:', [s['name'] for s in json.load(sys.stdin)])"; }
ok() { if eval "$2"; then echo "   ok: $1"; else echo "   FAIL: $1 ${3:-}"; fi; }
job() { at "$IP" GET /api/v1/backup-jobs/nightly; }
up() { sleep 15; for i in $(seq 1 30); do at "$IP" GET /api/v1/health | grep -q 'HTTP 200' && break; sleep 3; done; sleep 8; }
wipe() { # a fresh boot USB: no settings (the test needs remote access without login and HTTPS)
	con 'mkdir -p /root/keep && rm -rf /root/keep/config && cp -r /boot/config /root/keep/ && systemctl stop openraidd && systemctl stop mnt-user.mount $(systemctl list-units --plain --no-legend "mnt-*.mount" | cut -d" " -f1); find /boot/config -type f -not -path "*/ssh/*" -delete; sed "s/^server:/server:\n  allow_remote_changes: true/" /usr/share/openraid/openraid.yaml > /boot/config/openraid.yaml; systemctl start openraidd; sleep 8; findmnt -rn | grep -c /mnt/' | tail -1; }

echo "===== 0. image"
pull_file /boot/config/openraid.yaml "$TMP/array.yaml"
grep -q 'backend: snapraid' "$TMP/array.yaml" || { echo "FAIL: no array config"; exit 1; }
# The test talks HTTPS, as an installed NAS does; create leaves the VM on HTTP only.
if scripts/vm/tls-on.py "$TMP/array.yaml" | grep -q on; then
	push_file "$TMP/array.yaml" /boot/config/openraid.yaml
	[ "$SKIP_BUILD" = 1 ] && con 'systemctl restart openraidd; sleep 15; echo ok' >/dev/null
fi
if [ "$SKIP_BUILD" != 1 ]; then
	make image-dev >"$TMP/build-bak.log" 2>&1 && make usb-img vhdx >/dev/null 2>&1 || { echo "FAIL: build"; exit 1; }
	vm_update_boot
	push_file "$TMP/array.yaml" /boot/config/openraid.yaml
	con 'systemctl restart openraidd; sleep 15; echo ok' >/dev/null
fi
IP=$(vmip | tr -d '\r')
at "$IP" POST /api/v1/share-users '{"name":"bob","password":"Correct-Horse-9"}' | cut -c1-80; echo
at "$IP" POST /api/v1/shares '{"name":"restoretest","access":"private","users":["bob"]}' | cut -c1-80; echo
at "$IP" DELETE /api/v1/backup-jobs/nightly >/dev/null
at "$IP" POST /api/v1/backup-jobs '{"name":"nightly","source":"restoretest","host":"192.0.2.7","share":"b","user":"bk","password":"Not-In-The-File-7","mode":"mirror","schedule":"0 3 * * *"}' | cut -c1-80; echo
con 'echo precious > /mnt/user/restoretest/file.txt; md5sum /mnt/user/restoretest/file.txt' | tail -1
state

echo "===== 1. download"
vps "$(FR_SCHEME=https tlsok)(New-Object Net.WebClient).DownloadFile('https://$IP/api/v1/system/config-backup','$DL')"
tar -tzf "$FR_WSL_DIR/settings-backup.tar.gz" | sed 's/^/   /'

ok "the backup job is in, its password is not" 'tar -tzf "$FR_WSL_DIR/settings-backup.tar.gz" | grep -qx backup-jobs/nightly.yaml && ! tar -xOzf "$FR_WSL_DIR/settings-backup.tar.gz" | grep -aq Not-In-The-File'

echo "===== 2. running array"
S=$(at "$IP" GET /api/v1/storage/settings | sed 's/^HTTP 200 //')
at "$IP" DELETE /api/v1/shares/restoretest | cut -c1-40; echo
at "$IP" DELETE /api/v1/share-users/bob | cut -c1-40; echo
at "$IP" PUT /api/v1/storage/settings "$(echo "$S" | python3 -c "import sys,json; s=json.load(sys.stdin); s['scrubPercent']=33; print(json.dumps(s))")" | cut -c1-20; echo
state
restore ""
restore "?apply=1" >/dev/null; up; state
at "$IP" GET /api/v1/storage/settings | grep -o '"scrubPercent":[0-9]*'
con 'cat /mnt/user/restoretest/file.txt; cut -d: -f1 /boot/config/samba/smbpasswd; systemctl is-active smbd' | tail -3

R=$(job); ok "an unchanged backup job goes on" '[[ $R == *"\"hasPassword\":true"* && $R != *"\"paused\":true"* ]]' "$R"

echo "===== 3. new boot USB"
echo "  mounts after the wipe: $(wipe)"
state
restore ""
restore "?apply=1" >/dev/null; up; state
con 'cat /mnt/user/restoretest/file.txt; findmnt -rn -o TARGET | grep /mnt/ | sort | tr "\n" " "; echo; grep -c allow_remote /boot/config/openraid.yaml' | tail -3
R=$(job); ok "the backup job is back, paused, without its password" '[[ $R == *"\"paused\":true"* && $R == *"\"hasPassword\":false"* && $R == *"0 3 * * *"* ]]' "$R"
R=$(con 'journalctl -u openraidd _PID=$(systemctl show -p MainPID --value openraidd) -o cat | grep -c "task=backup-nightly" || true' | tail -1); ok "and not scheduled" '[ "$R" = 0 ]' "$R"
at "$IP" PUT /api/v1/backup-jobs/nightly '{"name":"nightly","source":"restoretest","host":"192.0.2.7","share":"b","user":"bk","password":"x","mode":"mirror","schedule":"0 3 * * *"}' | cut -c1-40; echo
R=$(job); ok "saving starts it again" '[[ $R != *"\"paused\":true"* && $R == *"\"hasPassword\":true"* ]]' "$R"

echo "===== 4. new boot USB, one data disk missing"
echo "  mounts after the wipe: $(wipe)"
# The last data disk (create makes 3, older arrays had 4).
gone=$(con 'l=$(lsblk -rno LABEL | grep -E "^FR-DISK[0-9]+$" | sort -V | tail -1); d=$(lsblk -rno PKNAME,LABEL | grep " $l$" | cut -d" " -f1); [ -n "$d" ] && echo 1 > /sys/block/$d/device/delete && sleep 3 && echo "removed $l ($d)"' | tail -1)
echo "  $gone"
case "$gone" in removed*) ;; *) echo "  FAIL: no data disk to remove" ;; esac
sleep 35 # the disk list is cached for 30 s
r=$(restore "")
echo "$r"
echo "$r" | grep -q "restores: 어레이" && echo "  FAIL: it would restore the array with a disk missing" || echo "  ok: the array is left out with a disk missing"

echo "===== cleanup: reboot with the original settings"
con 'rm -rf /boot/config/* && cp -r /root/keep/config/* /boot/config/; sync; echo restored' | tail -1
push_file "$TMP/array.yaml" /boot/config/openraid.yaml
vps "Restart-VM $FR_VM -Force; Start-Sleep 70" >/dev/null
IP=$(vmip | tr -d '\r'); up; state
at "$IP" DELETE /api/v1/backup-jobs/nightly >/dev/null
rm -f "$FR_WSL_DIR/settings-backup.tar.gz"
echo done
