#!/usr/bin/env bash
# VM test, faults A (NFS, a VM's folder, open files) and D: reaching the
# shares (docs/ko/fault-tests.md 1, 3, 5–9, 14, 15, 38–42, 44). Needs a running
# array and dist/iso/alpine-virt-*.iso.
set -u
cd "$(dirname "$0")/../.."
source scripts/vm/faultlib.sh
trap 'rm -rf "$TMP"' EXIT
fault_start
F=/mnt/user/flt
call POST /api/v1/shares "{\"name\":\"flt\",\"access\":\"private\",\"users\":[\"flttest\"],\"nfsMode\":\"rw\",\"nfsHosts\":[\"$IP\"]}" | cut -c1-200
ISO=$(ls dist/iso/alpine-virt-*.iso | head -1); cp "$ISO" "$FR_WSL_DIR/alpine.iso"
vps "$(FR_SCHEME=https tlsok)\$c=New-Object Net.WebClient; \$c.UploadFile('https://$IP/api/v1/isos/flt.iso','PUT','$FR_WIN_DIR\\alpine.iso') | Out-Null"
vm <<E
rm -rf $F/*; docker image inspect alpine:3 >/dev/null 2>&1
base64 -d > /root/k.py <<'K'
$(base64 scripts/vm/guestkeys.py)
K
E
call POST /api/v1/vms '{"name":"fltvm","os":"linux","cpus":1,"memoryMB":512,"diskGB":1,"iso":"flt.iso","shares":["flt"]}' | cut -c1-80
call POST /api/v1/vms/fltvm/start | cut -c1-200
T1=$SECONDS

echo "===== SMB, NFS and an app's own account"
win flt "New-Item -ItemType Directory \$d\\smb\\sub | Out-Null; 'a','b','c' | ForEach-Object { Set-Content \$d\\smb\\\$_ x }; Set-ItemProperty \$d\\smb\\c IsReadOnly \$true"
R=$(vm <<E
mkdir -p /tmp/nfs; mount -t nfs -o soft,timeo=50 $IP:$F /tmp/nfs 2>&1 || mount -t nfs4 -o soft,timeo=50 $IP:/flt /tmp/nfs 2>&1
cd /tmp/nfs && echo more >> smb/a && mv smb/b smb/b2 && echo NFS-EDITS; mkdir -p n6/sub; echo x > n6/sub/f; stat -c %U:%G $F/n6/sub/f
cd /; umount /tmp/nfs
mkdir -p $F/n3; chown nobody:users $F/n3; setpriv --reuid 65534 --regid 100 --clear-groups sh -c "umask 022; mkdir $F/n3/sub; echo x > $F/n3/sub/f; echo y >> $F/smb/a && echo APP-EDITS"
E
); check 9 "NFS changes what Windows made" '[[ $R == *NFS-EDITS* ]]' "$R"; check 7 "an app with PUID changes what Windows made" '[[ $R == *APP-EDITS* ]]' "$R"

echo "===== 15 41 42 files in use"
echo "cd $F; mkdir -p busy big; touch busy/rec.ts; chown -R nobody:users busy big; (exec 5>>busy/rec.ts; for i in \$(seq 1 60); do echo \$i >&5; sleep 0.5; done) >/dev/null 2>&1 &" | vm
sleep 1; R=$(windel flt busy smb n3 n6)
for i in 1:15:"folder an app writes in" 2:1:"Windows's own, with a read-only file" 3:3:"PUID app" 4:6:"NFS"; do IFS=: read -r l no w <<<"$i"; check "$no" "delete: $w" '[ "$(line $l <<<"$R")" = GONE ]' "$(line "$l" <<<"$R")"; done
R=$(win flt "\$a=[IO.File]::Open(\$d+'\\big\\doc','Create','ReadWrite','None'); try { [IO.File]::Open('\\\\127.0.0.1\\none','Open') } catch {}; \$j=Start-Job { param(\$p) try { \$x=[IO.File]::Open(\$p,'Open','ReadWrite','ReadWrite'); 'BOTH' } catch { 'LOCKED' } } -Arg '\\\\$IP\\flt\\big\\doc'; Wait-Job \$j | Out-Null; Receive-Job \$j; \$a.Close()")
check 42 "a file open elsewhere is locked" '[[ $R == *LOCKED* ]]' "$R"
R=$(win flt "\$b=New-Object byte[] 4194304; (New-Object Random 5).NextBytes(\$b); \$f=[IO.File]::Create(\$d+'\\big\\copy'); \$err=''; for(\$i=0;\$i -lt 100;\$i++){ if(\$i -eq 20){ ssh.exe -n -i '$FR_KEY' -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=NUL -o LogLevel=ERROR root@$IP 'systemctl restart smbd; systemctl is-active smbd' }; try { \$f.Write(\$b,0,\$b.Length) } catch { \$err=\$_.Exception.Message; break } }; try { \$f.Close() } catch {}; if(\$err){'BROKE ' + \$err}else{'DONE '+(Get-Item \$d\\big\\copy).Length}")
check 41 "smbd restarts during a copy: error or whole" '[[ $R == *active* && ( $R == *BROKE* || $R == *"DONE 419430400"* ) ]]' "$R"
R=$(win flt "Set-Content \$d\\big\\after ok; Get-Content \$d\\big\\after"); check 41 "Windows connects again by itself" '[ "$R" = ok ]' "$R"

echo "===== 40 the password changes"
OLD=$PW; PW="$PW-2"; call PUT /api/v1/share-users/flttest/password "{\"password\":\"$PW\"}" >/dev/null
R=$(win flt "'NEW OK'"); N=$PW; PW=$OLD; R2=$(win flt "'OLD OK'"); PW=$N
check 40 "new password works, the old one does not" '[[ $R == "NEW OK" && $R2 == "MAP FAILED"* ]]' "$R / ${R2/MAP FAILED/refused}"

echo "===== 44 no DNS"
R=$(vm <<'E'
cp -L /etc/resolv.conf /tmp/resolv.keep; mount --bind /dev/null /etc/resolv.conf 2>&1
E
); R=$(call POST /api/v1/apps/check-updates '{}'; win flt "'SMB OK'"; call GET /api/v1/array | cut -c1-30); echo 'umount /etc/resolv.conf' | vm
check 44 "shares and the page keep working" '[[ $R == *"SMB OK"* && $R == *started* ]]' "$R"

echo "===== a VM and the share"
while [ $((SECONDS - T1)) -lt 45 ]; do sleep 1; done
k() { echo "python3 /root/k.py fltvm type '$1'" | vm; }
k 'root\n'; sleep 3; k 'modprobe virtiofs; mount -t virtiofs flt /mnt && mkdir -p /mnt/n5/sub && echo x > /mnt/n5/sub/f; echo vm >> /mnt/big/after\n'; sleep 5
R=$(echo "stat -c %U:%G $F/n5/sub/f; tail -1 $F/big/after" | vm); echo "   made by the VM: $R"
check 8 "a VM changes what Windows made" '[[ $R == *vm* ]]' "$R"
D=$(windel flt n5); check 5 "delete what a VM made" '[ "$D" = GONE ]' "$D"
echo 'kill -9 $(pidof qemu-system-x86_64)' | vm; sleep 4
R=$(body GET /api/v1/vms | python3 -c "import sys,json; [print(v['state'], v.get('error') or '') for v in json.load(sys.stdin) if v['name']=='fltvm']")
check 39 "QEMU dies: the VM shows as off" '[[ $R == stopped* ]]' "$R"
R=$(call POST /api/v1/vms/fltvm/start); check 39 "and starts again" '[[ $R == "HTTP 20"* ]]' "$R"
call POST '/api/v1/vms/fltvm/stop?force=1' >/dev/null; sleep 3
echo 'find /mnt -name flt.iso -delete' | vm
R=$(call POST /api/v1/vms/fltvm/start); check 38 "the ISO is gone: told in plain words" '[[ $R == *ISO* || $R == *iso* ]]' "$R"
call POST '/api/v1/vms/fltvm/stop?force=1' >/dev/null
call POST /api/v1/vms '{"name":"fltbig","os":"linux","cpus":1,"memoryMB":65536,"diskGB":1}' >/dev/null
R=$(call POST /api/v1/vms/fltbig/start); check 38 "too little memory" '[[ $R == *메모리* ]]' "$R"
sleep 2; for v in fltvm fltbig; do call DELETE "/api/v1/vms/$v?disk=1" | cut -c1-80; done
call DELETE /api/v1/isos/flt.iso >/dev/null; call DELETE /api/v1/shares/flt >/dev/null; call DELETE /api/v1/share-users/flttest >/dev/null
echo "rm -rf $F" | vm; rm -f "$FR_WSL_DIR/alpine.iso"
echo done
