#!/usr/bin/env bash
# build-libimobiledevice.sh [PREFIX]: build libimobiledevice 1.4 and the libraries it needs from their release tarballs
# into PREFIX (default /usr/local), each checked against a pinned SHA-256.
#
# Why: x86sim builds its xtool helper (which makes the Darwin SDK from Xcode.xip, so every source build needs it) against
# the system's libimobiledevice, and xtool needs idevice_events_subscribe from libimobiledevice 1.4. Ubuntu 24.04 ships
# 1.3.0 (seen 12 Dec 2026: "cannot find 'idevice_events_subscribe' in scope"). Nothing is done when pkg-config already
# finds 1.4 or newer.
#
# Needs: a C toolchain (build-essential), pkg-config, libssl-dev, libcurl4-openssl-dev, bzip2, curl; root for /usr/local.
# GRAFTDECK_LIBIMOBILEDEVICE_BASE replaces https://github.com/libimobiledevice (a mirror holding
# NAME/releases/download/VERSION/NAME-VERSION.tar.bz2). JOBS sets make's parallelism (default: half the CPUs).
set -euo pipefail
PREFIX=${1:-/usr/local}
BASE=${GRAFTDECK_LIBIMOBILEDEVICE_BASE:-https://github.com/libimobiledevice}
JOBS=${JOBS:-$(( ($(nproc) + 1) / 2 ))}
export PKG_CONFIG_PATH="$PREFIX/lib/pkgconfig${PKG_CONFIG_PATH:+:$PKG_CONFIG_PATH}"

# name version sha256 (in build order: each needs the ones before it)
LIBS="libplist 2.8.1 2a1792e5820e1657c173735fde75baeebd6dd967d2ac47be1e3891ddc64ebefa
libimobiledevice-glue 1.3.3 920ce01382a32695f49b23292b4979a03f0afd16c58e8755d8b7f41804acc1a9
libusbmuxd 2.1.1 5546f1aba1c3d1812c2b47d976312d00547d1044b84b6a461323c621f396efce
libtatsu 1.1.1 18f471f131c1d55ccc02fa09565d870030c6ce92f737b89fe1b3849941ebb303
libimobiledevice 1.4.0 23cc0077e221c7d991bd0eb02150a0d49199bcca1ddf059edccee9ffd914939d"

say() { printf '==> %s\n' "$*"; }
if pkg-config --atleast-version=1.4 libimobiledevice-1.0 2>/dev/null; then
  say "libimobiledevice $(pkg-config --modversion libimobiledevice-1.0) is there already"
  exit 0
fi
for t in cc make pkg-config curl bzip2; do command -v "$t" >/dev/null || { echo "error: $t is missing (apt install build-essential pkg-config curl bzip2)" >&2; exit 1; }; done
case "$BASE" in https://*) ;; *) echo "error: $BASE: an https:// address is needed" >&2; exit 1 ;; esac

work=$(mktemp -d); trap 'rm -rf "$work"' EXIT
while read -r name version sum; do
  [ -n "$name" ] || continue
  file="$name-$version.tar.bz2"
  say "$name $version"
  curl -q -fsSL --globoff --proto =https --proto-redir =https --connect-timeout 30 --max-time 600 \
    -o "$work/$file" "$BASE/$name/releases/download/$version/$file"
  got=$(sha256sum "$work/$file" | awk '{print $1}')
  [ "$got" = "$sum" ] || { echo "error: checksum mismatch for $file (want $sum, got $got)" >&2; exit 1; }
  tar -xjf "$work/$file" -C "$work"
  ( cd "$work/$name-$version"
    # no Python bindings (cython): nothing here uses them
    ./configure --prefix="$PREFIX" --without-cython >"$work/$name.configure.log" 2>&1 ||
      { tail -20 "$work/$name.configure.log" >&2; exit 1; }
    make -j"$JOBS" >"$work/$name.make.log" 2>&1 || { tail -30 "$work/$name.make.log" >&2; exit 1; }
    make install >"$work/$name.install.log" 2>&1 || { tail -20 "$work/$name.install.log" >&2; exit 1; } )
done <<<"$LIBS"
command -v ldconfig >/dev/null && ldconfig
pkg-config --atleast-version=1.4 libimobiledevice-1.0
say "libimobiledevice $(pkg-config --modversion libimobiledevice-1.0) in $PREFIX"
