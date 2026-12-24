#!/usr/bin/env bash
# Package a built slot (dist/slot from make-usb-image.sh) as a signed update:
#   <out>/<serial>/{vmlinuz,initrd.img,rootfs.squashfs}
#   <out>/index.json + index.json.sig     (ed25519 over index.json)
# usage: scripts/make-release.sh <slot-dir> <out-dir> <signing.key> [notes]
# BASE_URL (optional): the files' address, e.g. a GitHub release
# (https://github.com/<owner>/<repo>/releases/download/<tag>); the index then
# names them there instead of next to itself.
# FRSIGN (optional): an frsign built before, instead of "go run".
set -euo pipefail
SLOT=$1
OUT=$2
KEY=$3
NOTES=${4:-}
ROOT=$(cd "$(dirname "$0")/.." && pwd)
VERSION=$(cat "$SLOT/VERSION")
SERIAL=$(cat "$SLOT/SERIAL")
mkdir -p "$OUT/$SERIAL"
cp "$SLOT/vmlinuz" "$SLOT/initrd.img" "$SLOT/rootfs.squashfs" "$OUT/$SERIAL/"
file_json() { # <name>
	printf '"%s":{"url":"%s/%s","sha256":"%s","size":%s}' "$1" "${BASE_URL:-$SERIAL}" "$1" \
		"$(sha256sum "$OUT/$SERIAL/$1" | cut -d' ' -f1)" "$(stat -c %s "$OUT/$SERIAL/$1")"
}
cat > "$OUT/index.json" <<JSON
{"releases":[{"version":"$VERSION","serial":$SERIAL,"date":"$(date -u +%Y-%m-%dT%H:%M:%SZ)","notes":"$NOTES","security":false,"files":{$(file_json vmlinuz),$(file_json initrd.img),$(file_json rootfs.squashfs)}}]}
JSON
if [ -n "${FRSIGN:-}" ]; then
	"$FRSIGN" sign "$KEY" "$OUT/index.json"
else
	(cd "$ROOT" && "${GO:-$(command -v go || echo "$HOME/.local/go/bin/go")}" run ./cmd/frsign sign "$KEY" "$OUT/index.json")
fi
echo "release $VERSION (serial $SERIAL) in $OUT"
