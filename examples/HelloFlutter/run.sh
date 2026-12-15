#!/usr/bin/env bash
set -euo pipefail

if [[ $# -lt 1 || $# -gt 2 || ( $# -eq 2 && $2 != patrol ) ]]; then
    echo "Usage: bash run.sh ADB_SERIAL [patrol]" >&2
    exit 2
fi

cd -- "$(dirname -- "${BASH_SOURCE[0]}")"
serial=$1
if [[ $(adb -s "$serial" get-state) != device ]]; then
    echo "Connect $serial with adb connect before running the test." >&2
    exit 1
fi

if [[ ${2:-} == patrol ]]; then
    exec patrol test --device "$serial" --target patrol_test/counter_test.dart
fi

exec flutter test integration_test -d "$serial"
