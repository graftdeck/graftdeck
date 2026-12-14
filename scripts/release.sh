#!/usr/bin/env bash
# release.sh VERSION [OUT]: build Graftdeck for every supported OS/CPU into OUT (default dist/VERSION) with the files
# the installer and `graftdeck update` read:
#   VERSION                      the version
#   graftdeck-<os>-<arch>        the binary (linux/amd64, linux/arm64, darwin/arm64, darwin/amd64)
#   graftdeck-<os>-<arch>.sha256 its SHA-256 ("<hash>  <name>"), which installers and binaries of releases made before
#                                signing (v0.9.0-rc.7 and earlier) check
#   install.sh, install.ps1      the installers, with the release key (REPO=OWNER/NAME makes that repository their
#                                default source)
#   build-libimobiledevice.sh    the installer helper for Ubuntu's x86sim source builds
#   install-android.sh           the installer helper for the android engine (Cuttlefish, adb; run as root)
#   SHA256SUMS                   all of them, VERSION too
#   SHA256SUMS.sig               with RELEASE_SIGNING_KEY=FILE (an ed25519 private key): SHA256SUMS signed with it
#                                (`ssh-keygen -Y sign`, namespace release@graftdeck), checked against the release key
# The release key is internal/release/release.pub: `graftdeck update` embeds it and the installers get it here, so
# both install nothing that key did not sign.
# Publish OUT's files at one address (BASE); install with `install.sh --url BASE`, update with `graftdeck update`.
set -euo pipefail
V=${1:?usage: release.sh VERSION [OUT]}
OUT=${2:-dist/$V}
case "$V" in *[!A-Za-z0-9._-]*) echo "bad version $V" >&2; exit 2 ;; esac
SIGNING_KEY=${RELEASE_SIGNING_KEY:-}
if [ -n "$SIGNING_KEY" ]; then
  [ -f "$SIGNING_KEY" ] || { echo "RELEASE_SIGNING_KEY $SIGNING_KEY: no such file" >&2; exit 2; }
  SIGNING_KEY="$(cd "$(dirname "$SIGNING_KEY")" && pwd)/$(basename "$SIGNING_KEY")"
fi
cd "$(dirname "$0")/.."
KEY=$(awk 'NR == 1 { print $1, $2 }' internal/release/release.pub)
[[ $KEY =~ ^ssh-ed25519\ [A-Za-z0-9+/]+=*$ ]] || { echo "internal/release/release.pub is not an ssh-ed25519 public key" >&2; exit 2; }
mkdir -p "$OUT"
sum() { if command -v sha256sum >/dev/null; then sha256sum "$1"; else shasum -a 256 "$1"; fi | awk '{print $1}'; }
: > "$OUT/SHA256SUMS"
rm -f "$OUT/SHA256SUMS.sig"
# RELEASE_SKIP_BUILD=1 leaves the binaries out (the tests of the installer files use it).
targets="linux/amd64 linux/arm64 darwin/arm64 darwin/amd64"
[ -z "${RELEASE_SKIP_BUILD:-}" ] || targets=""
for t in $targets; do
  os=${t%/*} arch=${t#*/} name="graftdeck-$os-$arch"
  echo "building $name"
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w -X main.version=$V" -o "$OUT/$name" ./cmd/graftdeck
  h=$(sum "$OUT/$name")
  echo "$h  $name" > "$OUT/$name.sha256"
  echo "$h  $name" >> "$OUT/SHA256SUMS"
done
# The installers go with the binaries, each with the release key it checks SHA256SUMS.sig with. REPO=OWNER/NAME (the
# GitHub repository the release is published in) becomes their default source, and the release's own version their
# default version, so `install.sh` and `install.ps1` from a release install that release and need no --repo or
# --version (a release candidate too, which `latest` skips).
REPO=${REPO:-}
if [ -n "$REPO" ] && ! [[ $REPO =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]]; then echo "bad REPO $REPO (OWNER/NAME)" >&2; exit 2; fi
VTAG=v${V#v}
for f in install.sh install.ps1; do
  stamp=(-e "s#^RELEASE_KEY=\"\"#RELEASE_KEY=\"$KEY\"#" -e "s#^\\\$releaseKey = ''#\$releaseKey = '$KEY'#")
  if [ -n "$REPO" ]; then
    stamp+=(-e "s#GRAFTDECK_REPO:-}#GRAFTDECK_REPO:-$REPO}#" -e "s#\[string\]\$Repo = \"\"#[string]\$Repo = \"$REPO\"#"
      -e "s#GRAFTDECK_VERSION:-latest}#GRAFTDECK_VERSION:-$VTAG}#" -e "s#\[string\]\$Version = \"latest\"#[string]\$Version = \"$VTAG\"#")
  fi
  sed "${stamp[@]}" "scripts/$f" > "$OUT/$f"
  grep -qF "$KEY" "$OUT/$f" || { echo "the release key was not written into $f" >&2; exit 1; }
  echo "$(sum "$OUT/$f")  $f" >> "$OUT/SHA256SUMS"
done
for f in build-libimobiledevice.sh install-android.sh; do
  cp "scripts/$f" "$OUT/"
  echo "$(sum "$OUT/$f")  $f" >> "$OUT/SHA256SUMS"
done
# VERSION is listed too: `graftdeck update` decides from it whether a release is newer, so it must be signed like the
# binary, or a mirror could offer an old signed release as a newer one.
echo "$V" > "$OUT/VERSION"
echo "$(sum "$OUT/VERSION")  VERSION" >> "$OUT/SHA256SUMS"
if [ -n "$SIGNING_KEY" ]; then
  ssh-keygen -Y sign -q -f "$SIGNING_KEY" -n release@graftdeck "$OUT/SHA256SUMS"
  # Checked at once with the key the installers and `graftdeck update` trust: a release signed with any other key (the
  # wrong secret, or release.pub not replaced) fails here instead of on every machine that installs it.
  signers=$(mktemp)
  trap 'rm -f "$signers"' EXIT
  printf 'graftdeck namespaces="release@graftdeck" %s\n' "$KEY" > "$signers"
  if ! ssh-keygen -Y verify -f "$signers" -I graftdeck -n release@graftdeck -s "$OUT/SHA256SUMS.sig" < "$OUT/SHA256SUMS" >/dev/null; then
    rm -f "$OUT/SHA256SUMS.sig"
    echo "RELEASE_SIGNING_KEY is not the release key in internal/release/release.pub: SHA256SUMS is not signed" >&2
    exit 1
  fi
fi
echo "done: $OUT"
