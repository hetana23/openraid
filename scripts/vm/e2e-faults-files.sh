#!/usr/bin/env bash
# VM test, faults A: who made a file and who can change or delete it
# (docs/ko/fault-tests.md 1–19). Needs a running array and the current image.
set -u
cd "$(dirname "$0")/../.."
source scripts/vm/faultlib.sh
trap 'rm -rf "$TMP"' EXIT
fault_start
call POST /api/v1/shares '{"name":"flt","access":"private","users":["flttest"],"recycle":true,"recycleDays":30}' | cut -c1-60; echo
call POST /api/v1/shares '{"name":"fltapp","folder":"appdata","access":"private","users":["flttest"]}' | cut -c1-160; echo
F=/mnt/user/flt

# Docker runs only when there is an app.
call POST /api/v1/apps "$(app_json fltkeep $'    image: alpine:3\n    command: sleep 1d\n    init: true')" >/dev/null; app_wait fltkeep running
echo "===== files made in different ways, deleted from Windows"
vm <<E
cd $F && rm -rf ./* ; docker image inspect alpine:3 >/dev/null 2>&1 || docker pull -q alpine:3
mk() { mkdir -p "\$1/sub"; echo a > "\$1/f"; echo b > "\$1/sub/g"; }
docker run --rm -v $F:/m alpine:3 sh -c 'mkdir -p /m/n2/sub; echo a >/m/n2/f; echo b >/m/n2/sub/g'
docker run --rm -u 65534:100 -v $F:/m alpine:3 sh -c 'mkdir -p /m/n4/sub; echo a >/m/n4/f; echo b >/m/n4/sub/g'
docker run --rm -e PUID=65534 -v $F:/m alpine:3 sh -c 'mkdir -p /m/n11; echo a >/m/n11/f'
for n in n10 n10b; do mk \$n; chown -R nobody:users \$n; chmod 444 \$n/f; chmod 555 \$n/sub; done
mk n12; chown -R 1000:1000 n12; chmod -R go-w n12
mkdir -p '@eaDir' n17/@eaDir; echo x >n17/@eaDir/t; echo x > n17/A; echo y > n17/a; echo z > 'n17/what?: x.'; chown -R nobody:users n17; chown root n17/@eaDir
mkdir -p /mnt/user/appdata/fltx; echo conf > /mnt/user/appdata/fltx/app.conf
E
R=$(windel flt n2 n4 n10 n11 n12 n17)
check 2 "root app: stays until fixed (known)" '[[ $(line 1 <<<"$R") == STAYS* ]]' "$(line 1 <<<"$R")"
check 4 "shared-account app" '[ "$(line 2 <<<"$R")" = GONE ]' "$(line 2 <<<"$R")"
check 10 "read-only files of nobody: stay until fixed" '[[ $(line 3 <<<"$R") == STAYS* ]]' "$(line 3 <<<"$R")"
check 12 "files of uid 1000: stay until fixed" '[[ $(line 5 <<<"$R") == STAYS* ]]' "$(line 5 <<<"$R")"
check 17 "folder with @eaDir, A/a and a name Windows cannot write, @eaDir of root: stays until fixed" '[[ $(line 6 <<<"$R") == STAYS* ]]' "$(line 6 <<<"$R")"
R=$(call POST /api/v1/shares/flt/fix-owners '{}'); echo "   fix: $R"
R=$(windel flt n2 n10 n10b n11 n12 n17)
for i in 1:2 2:10 3:10 4:11 5:12 6:17; do
	check "${i#*:}" "after 권한 고치기 ($(echo n2 n10 n10b n11 n12 n17 | cut -d' ' -f${i%:*}))" '[ "$(line ${i%:*} <<<"$R")" = GONE ]' "$(line ${i%:*} <<<"$R")"
done

echo "===== a shared appdata folder"
R=$(win fltapp "try { Add-Content -LiteralPath \$d\\fltx\\app.conf 'new' -ErrorAction Stop; 'EDITED' } catch { 'REFUSED ' + \$_.Exception.Message }")
check 13 "a root app's settings file cannot be edited from Windows (known)" '[[ $R == REFUSED* ]]' "$R"
R=$(call POST /api/v1/shares/fltapp/fix-owners '{}'); echo "   button: $R"

echo "===== long names and the recycle bin"
# 84 Korean letters + .mkv = 256 bytes is too long; 83 = 253 bytes fits.
R=$(win flt "\$n=([string][char]0xAC00*83)+'.mkv'; 1..2 | ForEach-Object { try { Set-Content -LiteralPath (\$d+'\\'+\$n) ('v'+\$_) -ErrorAction Stop; Remove-Item -Force -LiteralPath (\$d+'\\'+\$n) -ErrorAction Stop; 'DELETED' } catch { 'ERR ' + \$_.Exception.Message } }")
B=$(echo "cd $F; ls | wc -l; find '#recycle' -type f -name '*.mkv' | wc -l; cat '#recycle'/*.mkv; find '#recycle' -type f -printf '%f\n' | awk '{print length(\$0)}'" | vm)
check 16 "a 253-byte name deleted twice" '[ "$(grep -c DELETED <<<"$R")" = 2 ]' "$R"
check 16 "the last version is in the recycle bin (the older of two only with a shorter name)" '[ "$(line 2 <<<"$B")" -ge 1 ]' "$B"
echo "cd $F; mkdir -p '#recycle/old/ro'; echo x > '#recycle/old/ro/f'; chmod 400 '#recycle/old/ro/f'; chmod 500 '#recycle/old/ro'" | vm
R=$(call POST /api/v1/shares/flt/empty-recycle '{}'); B=$(echo "find $F/#recycle -mindepth 1 2>/dev/null | wc -l" | vm)
check 18 "empty the bin with root's read-only files in it" '[ "$B" = 0 ]' "$R left $B"

echo "===== links out of the share"
echo "mkdir -p /mnt/user/fltout; echo s > /mnt/user/fltout/s; ln -s /mnt/user/fltout $F/lnk; ln -s /etc/shadow $F/shadow" | vm
R=$(win flt "Test-Path \$d\\lnk\\s; try { Get-Content \$d\\shadow -ErrorAction Stop | Out-Null; 'READ' } catch { 'NO' }")
call POST /api/v1/shares/flt/fix-owners '{}' >/dev/null
B=$(echo "stat -c %U /mnt/user/fltout/s /etc/shadow | tr '\n' ' '" | vm)
check 19 "links do not lead out" '[[ $R != *READ* && $R == *False* && $B == "root root " ]]' "$R $B"

echo "rm -rf /mnt/user/fltout /mnt/user/appdata/fltx $F" | vm
call DELETE "/api/v1/apps/fltkeep?data=1" >/dev/null
for s in flt fltapp; do call DELETE /api/v1/shares/$s >/dev/null; done
call DELETE /api/v1/share-users/flttest >/dev/null
echo done
