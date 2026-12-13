#!/bin/sh
# Builds, type-checks and packs @graftdeck/agent-device-provider the way agent-device builds its own
# provider plugins (@agent-device/revyl): inside agent-device's repository, at the commit named in
# AGENT_DEVICE_REF, where agent-device's internal packages resolve and get bundled into dist. The
# NoMac plugin (github.com/NoMac-app/agent-device-plugin, scripts/build.sh) builds out of tree the
# same way.
#
#   scripts/build.sh              the tarball lands in this folder: graftdeck-agent-device-provider-<version>.tgz
#   WORK=/tmp/x scripts/build.sh  builds in that folder (default: a new temporary one, outside this repository)
#
# It downloads agent-device and its dependencies (pnpm install), so run it on a machine where that is
# allowed. The plain `npm test` in this folder needs neither.
set -eu
here=$(cd "$(dirname "$0")/.." && pwd)
ref=$(tr -d '[:space:]' < "$here/AGENT_DEVICE_REF")
if [ -n "${WORK:-}" ]; then
  case "$WORK" in /*) work=$WORK ;; *) work=$PWD/$WORK ;; esac
  case "$work/" in "$here"/*) echo "WORK must be outside $here" >&2; exit 1 ;; esac
  rm -rf "$work"
  mkdir -p "$work"
else
  work=$(mktemp -d "${TMPDIR:-/tmp}/graftdeck-agent-device-build.XXXXXX")
fi
git -C "$work" init --quiet
git -C "$work" remote add origin https://github.com/callstack/agent-device.git
git -C "$work" fetch --quiet --depth 1 origin "$ref"
git -C "$work" checkout --quiet FETCH_HEAD
package="$work/packages/provider-graftdeck"
mkdir -p "$package"
cp -R "$here/src" "$here/package.json" "$here/tsconfig.json" "$here/tsdown.config.ts" "$here/README.md" "$package/"
# Graftdeck's own licence: without it pnpm pack falls back to agent-device's (NoMac's build.sh notes the same).
cp "$here/../../LICENSE" "$package/LICENSE"
mkdir -p "$package/test"
cp "$here/test/package-smoke.mjs" "$package/test/"

cd "$work"
# The pnpm agent-device pins (package.json packageManager), on PATH for the steps below.
pnpm_version=$(node -p "require('./package.json').packageManager.replace(/^pnpm@/, '')")
npm install --silent --no-audit --no-fund --prefix "$work/.tools" "pnpm@$pnpm_version"
PATH="$work/.tools/node_modules/.bin:$PATH"
export PATH
pnpm install --no-frozen-lockfile
pnpm exec tsc -b packages/provider-graftdeck
(cd "$package" && pnpm build)
# agent-device's packed-install smoke for provider plugins (its CONTRIBUTING.md, "before releasing").
pnpm check:provider-plugin packages/provider-graftdeck
# The tests use only node:test and a local stand-in for Graftdeck, so they run from this folder too.
(cd "$here" && node --test test/*.test.ts)
version=$(node -p "require('$package/package.json').version")
(cd "$package" && pnpm pack --out "$here/graftdeck-agent-device-provider-$version.tgz")
echo "Packed $here/graftdeck-agent-device-provider-$version.tgz, built against agent-device $ref."
