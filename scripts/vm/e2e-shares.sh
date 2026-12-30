#!/usr/bin/env bash
# VM end-to-end test of SMB shares, accessed from the Windows host:
# user + private share via the API, `net use` with the right and a wrong
# password, a public share, array stop/start, and a reboot (users and
# passwords must come back from the boot USB). Expects a running snapraid
# array; keeps its config across the boot-disk update.
set -u
cd "$(dirname "$0")/../.."
source scripts/vm/vmlib.sh
export FR_SCHEME=https
TMP=${TMPDIR:-/tmp}
PW='Correct-Horse-9'
api_call() { # <method> <path> [json]: print "HTTP <code> <body>"
	vps "$(tlsok)try { \$r=Invoke-WebRequest -UseBasicParsing -Method $1 -Uri '$(vmbase)$2' -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes('${3:-}')); 'HTTP ' + [int]\$r.StatusCode + ' ' + \$r.Content } catch { 'HTTP ' + [int]\$_.Exception.Response.StatusCode + ' ' + \$_.ErrorDetails.Message }"
}
smb() { # <share> <user|-> <password|-> <powershell using X:>: map the share, run, unmap
	local cred=""
	[ "$2" != "-" ] && cred="/user:$2 $3"
	vps "net use X: /delete /y 2>\$null | Out-Null; \$o = net use X: \\\\$(vmip)\\$1 $cred 2>&1; if (\$LASTEXITCODE -ne 0) { 'not mapped: ' + (\$o -join ' ') } else { 'mapped'; $4; net use X: /delete /y | Out-Null }"
}

echo "===== 0. new image, same array config"
pull_file /boot/config/openraid.yaml "$TMP/array.yaml"
grep -q 'backend: snapraid' "$TMP/array.yaml" || { echo "FAIL: could not read the array config"; exit 1; }
vm_update_boot
push_file "$TMP/array.yaml" /boot/config/openraid.yaml
con 'systemctl restart openraidd; sleep 12; echo ok' >/dev/null
con 'systemctl is-active smbd wsdd2 avahi-daemon | tr "\n" " "; echo "(all inactive: no shares yet)"'

echo "===== 1. user and private share (over folders that already exist, owned by root)"
for x in shares/photos shares/media share-users/alice; do api_call DELETE /api/v1/$x >/dev/null; done
con 'mkdir -p /mnt/user/photos /mnt/user/media && chown root:root /mnt/user/photos /mnt/user/media && chmod 755 /mnt/user/photos /mnt/user/media && echo old > /mnt/user/photos/old.txt && chown root:root /mnt/user/photos/old.txt; ls -ld /mnt/user/photos' | tail -1
api_call POST /api/v1/share-users "{\"name\":\"alice\",\"password\":\"$PW\"}"; echo
api_call POST /api/v1/share-users '{"name":"root","password":"whatever123"}'; echo
api_call POST /api/v1/shares '{"name":"photos","comment":"가족 사진","access":"private","users":["alice"]}'; echo
api_call POST /api/v1/shares '{"name":"media","access":"public-read","users":["alice"]}'; echo
sleep 2 # permissions of existing folders are fixed in the background
api /api/v1/shares | python3 -c "import sys,json; [print('  ', s['name'], s['access'], s['users'], s['exists']) for s in json.load(sys.stdin)]"
api /api/v1/share-users
echo
con 'systemctl is-active smbd wsdd2 avahi-daemon | tr "\n" " "; echo; ls -ld /mnt/user/photos; ls -l /mnt/user/photos/old.txt; id alice; grep -c alice /boot/config/samba/smbpasswd; testparm -s 2>/dev/null | grep -A9 "^\[photos\]"'

echo "===== 2. from Windows"
echo "  right password, write a file:"
smb photos alice "$PW" "Set-Content X:\\hello.txt 'hi from windows' ; (Get-ChildItem X:\\).Name"
con 'ls -l /mnt/user/photos/; cat /mnt/user/photos/hello.txt'
echo "  wrong password:"
smb photos alice 'wrong-password' "'should not get here'"
echo "  public-read share without a password (Windows usually blocks guest access):"
smb media - - "(Get-ChildItem X:\\ | Measure-Object).Count"
echo "  public-read share as alice, write:"
smb media alice "$PW" "Set-Content X:\\note.txt 'alice was here'; 'write ok'"

echo "===== 3. array stop stops SMB; start brings it back"
plan=$(apijson /api/v1/storage/plans '{"op":"stop"}'); id=$(echo "$plan" | json_get id)
echo "$plan" | python3 -c "import sys,json; [print('   step:', s['title']) for s in json.load(sys.stdin)['steps']]"
apijson "/api/v1/storage/plans/$id/apply" '{}' >/dev/null; vm_wait_job
con 'systemctl is-active smbd | head -1'
api /api/v1/shares | python3 -c "import sys,json; [print('  ', s['name'], 'exists=', s['exists']) for s in json.load(sys.stdin)]"
plan=$(apijson /api/v1/storage/plans '{"op":"start"}'); id=$(echo "$plan" | json_get id)
apijson "/api/v1/storage/plans/$id/apply" '{}' >/dev/null; vm_wait_job
sleep 3
con 'systemctl is-active smbd | head -1'

echo "===== 4. reboot: accounts and passwords come back from the USB"
vps "Restart-VM $FR_VM -Force; Start-Sleep 70" >/dev/null
con 'id alice; systemctl is-active smbd'
smb photos alice "$PW" "Get-Content X:\\hello.txt"

echo "===== 5. password change and delete"
api_call PUT /api/v1/share-users/alice/password '{"password":"New-Password-77"}'; echo
smb photos alice 'New-Password-77' "'new password ok'"
api_call DELETE /api/v1/shares/media; echo
con 'ls /mnt/user/media/; testparm -s 2>/dev/null | grep -c "^\[media\]"'
echo done
