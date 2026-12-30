#!/usr/bin/env bash
# Run the VM end-to-end tests in order and summarize them.
#   scripts/vm/run-all.sh                 # all, in the order below
#   scripts/vm/run-all.sh shares auth     # only these (names without e2e-)
# Logs go to dist/vm-logs/<name>.log. A test "fails" when its log has a line
# with FAIL (the scripts print what they check; most problems show up there)
# or the script exits non-zero. They DESTROY the test VM's data disks.
set -u
cd "$(dirname "$0")/../.."
# create first: it builds the standard 1 parity + 3 data array the others expect.
# swap-copyin moves the parity to the 10 GB disk that later tests erase: create again after it.
ALL=(create plans import single-disk replace swap-copyin create copyin-vfat copyin-ntfs shr shr-try shr-keep shr-mirror shares auth ssh hardening cache apps apps-vpn docker app-update apps-together docker-ui ghcr settings network network-multi security logins console usb-rewrite backup replica domain bond ups power-schedule power-download catchup logs-wake vms vms-lan vms-devices owners faults-files faults-apps faults-access faults-space faults-disks faults-system faults-services stage3)
TESTS=("$@")
[ ${#TESTS[@]} -eq 0 ] && TESTS=("${ALL[@]}")
mkdir -p dist/vm-logs
export TMPDIR=${TMPDIR:-$(mktemp -d)}
declare -a SUMMARY
status=0
for t in "${TESTS[@]}"; do
	script=scripts/vm/e2e-$t.sh
	[ -x "$script" ] || { echo "no such test: $t" >&2; status=2; continue; }
	log=dist/vm-logs/$t.log
	start=$(date +%s)
	echo ">> $t"
	"$script" >"$log" 2>&1
	rc=$?
	# Not the echoed commands (###) nor systemd's TEMPFAIL on a planned restart.
	# A Python error or "HTTP 0" (no answer) means that nothing was tested.
	fails=$(grep -av '^###' "$log" | grep -av TEMPFAIL | grep -acE 'FAIL|^Traceback|^HTTP 0' || true)
	secs=$(( $(date +%s) - start ))
	if [ $rc -ne 0 ] || [ "$fails" -gt 0 ]; then
		SUMMARY+=("FAIL  $t  (exit $rc, $fails FAIL lines, ${secs}s) — $log")
		status=1
	else
		SUMMARY+=("ok    $t  (${secs}s)")
	fi
done
echo
printf '%s\n' "${SUMMARY[@]}"
exit $status
