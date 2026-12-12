#!/usr/bin/env bash
# release.sh VERSION [OUT]: build Graftdeck for every supported OS/CPU into OUT (default dist/VERSION) with the files
# the installer and `graftdeck update` read:
#   VERSION                      the version
#   graftdeck-<os>-<arch>        the binary (linux/amd64, linux/arm64, darwin/arm64, darwin/amd64)
#   graftdeck-<os>-<arch>.sha256 its SHA-256 ("<hash>  <name>")
#   install.sh, install.ps1      the installers (REPO=OWNER/NAME makes that repository their default source)
#   build-libimobiledevice.sh    the installer helper for Ubuntu's x86sim source builds
#   install-android.sh           the installer helper for the android engine (Cuttlefish, adb; run as root)
#   SHA256SUMS                   all of them
# Publish OUT's files at one address (BASE); install with `install.sh --url BASE`, update with `graftdeck update`.
set -euo pipefail
V=${1:?usage: release.sh VERSION [OUT]}
OUT=${2:-dist/$V}
case "$V" in *[!A-Za-z0-9._-]*) echo "bad version $V" >&2; exit 2 ;; esac
cd "$(dirname "$0")/.."
mkdir -p "$OUT"
sum() { if command -v sha256sum >/dev/null; then sha256sum "$1"; else shasum -a 256 "$1"; fi | awk '{print $1}'; }
: > "$OUT/SHA256SUMS"
for t in linux/amd64 linux/arm64 darwin/arm64 darwin/amd64; do
  os=${t%/*} arch=${t#*/} name="graftdeck-$os-$arch"
  echo "building $name"
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w -X main.version=$V" -o "$OUT/$name" ./cmd/graftdeck
  h=$(sum "$OUT/$name")
  echo "$h  $name" > "$OUT/$name.sha256"
  echo "$h  $name" >> "$OUT/SHA256SUMS"
done
# The installers go with the binaries. REPO=OWNER/NAME (the GitHub repository the release is published in) becomes
# their default source, so `install.sh` and `install.ps1` from a release need no --repo.
REPO=${REPO:-}
if [ -n "$REPO" ] && ! [[ $REPO =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]]; then echo "bad REPO $REPO (OWNER/NAME)" >&2; exit 2; fi
for f in install.sh install.ps1; do
  sed -e "s#GRAFTDECK_REPO:-}#GRAFTDECK_REPO:-$REPO}#" -e "s#\[string\]\$Repo = \"\"#[string]\$Repo = \"$REPO\"#" "scripts/$f" > "$OUT/$f"
  echo "$(sum "$OUT/$f")  $f" >> "$OUT/SHA256SUMS"
done
for f in build-libimobiledevice.sh install-android.sh; do
  cp "scripts/$f" "$OUT/"
  echo "$(sum "$OUT/$f")  $f" >> "$OUT/SHA256SUMS"
done
echo "$V" > "$OUT/VERSION"
echo "done: $OUT"
