#!/usr/bin/env bash
set -euo pipefail

if [[ $# -ne 1 ]]; then
    echo "Usage: bash run.sh ADB_SERIAL" >&2
    exit 2
fi

cd -- "$(dirname -- "${BASH_SOURCE[0]}")"
export ANDROID_SERIAL=$1
if [[ $(adb -s "$ANDROID_SERIAL" get-state) != device ]]; then
    echo "Connect $ANDROID_SERIAL with adb connect before running the test." >&2
    exit 1
fi
if [[ ! -x node_modules/.bin/detox ]]; then
    echo "Run npm install with Node 22 before starting Detox." >&2
    exit 1
fi

abi=$(adb -s "$ANDROID_SERIAL" shell getprop ro.product.cpu.abi | tr -d '\r')
case "$abi" in
    arm64-v8a|armeabi-v7a|x86_64|x86) ;;
    *) echo "Unsupported Android ABI: $abi" >&2; exit 1 ;;
esac
export ORG_GRADLE_PROJECT_reactNativeArchitectures=$abi

node_modules/.bin/detox build --configuration android.attached
exec node_modules/.bin/detox test --configuration android.attached
