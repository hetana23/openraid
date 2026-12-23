# Helpers for the fault tests (scripts/vm/e2e-faults-*.sh, docs/ko/fault-tests.md):
# situations made on purpose in the test VM. Source it from the repository root.
#   vm <<'E' ... E        run a script as root in the VM over SSH (much faster
#                         than the serial console, and byte-exact)
#   call GET /api/v1/...  the API, "HTTP <code> <body>"
#   win <share> <powershell using X:>
#   check <no> <what> <condition> [seen]   one line of dist/vm-logs/faults.tsv
source scripts/vm/vmlib.sh
source scripts/vm/netlib.sh
export FR_SCHEME=https
TMP=$(mktemp -d)
FAULTS=$FR_REPO/dist/vm-logs/faults.tsv
FR_KEY='C:\freeraid-dev\sshtest\id_ed25519'
PW="Flt-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n')"
mkdir -p "$(dirname "$FAULTS")"

call() { at "$IP" "$@"; }
body() { call "$@" | sed 's/^HTTP [0-9]* //'; }
vm() {
	(cd "$FR_WSL_DIR" && ssh.exe -i "$FR_KEY" -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=NUL -o LogLevel=ERROR -o ConnectTimeout=8 "root@$IP" 'tr -d "\r" | bash -s') | tr -d '\r'
}
# q: JSON for call's single-quoted PowerShell string.
q() { sed "s/'/''/g"; }
check() {
	local r=ok
	eval "$3" || r=FAIL
	echo "   $r: [$1] $2${4:+ — $(echo "$4" | tr '\n\t' '  ' | cut -c1-300)}"
	printf '%s\t%s\t%s\t%s\n' "$1" "$r" "$2" "$(echo "${4:-}" | tr '\n\t' '  ' | cut -c1-300)" >>"$FAULTS"
}
# win: drive letters differ per share, so calls can run at the same time.
win() { # <share> <powershell; $d is the drive>
	local l
	case $1 in flt) l=X ;; fltapp) l=Y ;; *) l=W ;; esac
	vps "\$d='$l:'; net use \$d /delete /y 2>\$null | Out-Null; \$o = net use \$d \\\\$IP\\$1 /user:flttest $PW 2>&1; if (\$LASTEXITCODE -ne 0) { 'MAP FAILED: ' + (\$o -join ' ') } else { $2; net use \$d /delete /y | Out-Null }"
}
# windel <share> <path>...: "GONE" or "STAYS <reason>" for each, in order.
windel() {
	local s=$1 p list=""; shift
	for p in "$@"; do list+="'$p',"; done
	win "$s" "foreach (\$p in @(${list%,})) { \$e=''; try { Remove-Item -Recurse -Force -LiteralPath (\$d+'\\'+\$p) -ErrorAction Stop } catch { \$e=\$_.Exception.Message }; if (Test-Path -LiteralPath (\$d+'\\'+\$p)) { 'STAYS ' + \$e } else { 'GONE' } }"
}
line() { sed -n "$1p"; }
app_wait() { # <name> <state>
	for _ in $(seq 1 30); do
		body GET /api/v1/apps | python3 -c "import sys,json; sys.exit(0 if any(a['name']=='$1' and a['state']=='$2' and not a.get('op') for a in json.load(sys.stdin)) else 1)" && return
		sleep 2
	done
	echo "   ($1 is not $2)"; return 1
}
app_json() { # <name> <service yaml, indented by 4>
	python3 -c "import json,sys; print(json.dumps({'name':sys.argv[1],'acknowledged':True,'compose':'services:\n  '+sys.argv[1]+':\n'+sys.argv[2]+'\n'}))" "$1" "$2" | q
}
fault_start() {
	IP=$(vmip)
	local pub
	vps "if (!(Test-Path '$FR_KEY')) { New-Item -ItemType Directory -Force (Split-Path '$FR_KEY') | Out-Null; ssh-keygen.exe -q -t ed25519 -N '\"\"' -C openraid-e2e -f '$FR_KEY' }"
	pub=$(vps "Get-Content '$FR_KEY.pub'")
	call PUT /api/v1/system/ssh "{\"enabled\":true,\"authorizedKeys\":\"$pub\"}" >/dev/null
	for _ in 1 2 3 4 5; do [ "$(echo 'echo up' | vm)" = up ] && break; sleep 2; done
	[ "$(echo 'echo up' | vm)" = up ] || { echo "FAIL: no SSH to the VM"; exit 1; }
	[ -n "${NO_USER:-}" ] && return # so two tests can run side by side
	call DELETE /api/v1/share-users/flttest >/dev/null
	call POST /api/v1/share-users "{\"name\":\"flttest\",\"password\":\"$PW\"}" >/dev/null
}
