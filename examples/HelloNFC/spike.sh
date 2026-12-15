#!/usr/bin/env bash
set -euo pipefail

if [[ $# -ne 1 ]]; then
    echo "Usage: $0 <adb-serial>" >&2
    exit 2
fi

example_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
hello_apk="$example_dir/android/app/build/outputs/apk/debug/app-debug.apk"
helper_apk="$example_dir/../../tools/nfc-helper/build/nfc-helper.apk"
hello_package=dev.graftdeck.hellonfc
hello_activity="$hello_package/.MainActivity"
helper=dev.graftdeck.nfchelper/.Present
dump_path="/data/local/tmp/graftdeck-nfc-$$.xml"
serial=$1

for apk in "$hello_apk" "$helper_apk"; do
    if [[ ! -f "$apk" ]]; then
        echo "Missing APK $apk. Build HelloNFC and tools/nfc-helper first (see README.md)." >&2
        exit 1
    fi
done

adb_device() {
    python3 -c '
import subprocess
import sys

try:
    sys.exit(subprocess.run(sys.argv[1:], timeout=45).returncode)
except (OSError, subprocess.TimeoutExpired) as error:
    sys.exit(str(error))
' adb -s "$serial" "$@"
}

encode_tag_b64() {
    python3 -c '
import base64
import json
import sys

req_id, uid, text, url = sys.argv[1:5]
payload = {
    "id": req_id,
    "uid": uid,
    "tech": ["NfcA", "IsoDep", "Ndef"],
    "ndef": [
        {"kind": "text", "text": text, "lang": "en"},
        {"kind": "uri", "uri": url},
    ],
    "writable": True,
    "max_size": 2048,
}
raw = json.dumps(payload, separators=(",", ":")).encode("utf-8")
print(base64.urlsafe_b64encode(raw).decode("ascii").rstrip("="))
' "$@"
}

adb_device install -r "$hello_apk"
adb_device install -r "$helper_apk"
log_since=$(adb_device shell 'date "+%m-%d %H:%M:%S.000"' | tr -d '\r')

print_logs() {
    local status=$?
    printf '\nGraftdeckNFC log\n'
    adb_device shell "logcat -d -v raw -T '$log_since' -s GraftdeckNFC:I" || status=1
    exit "$status"
}
trap print_logs EXIT

check_dump() {
    python3 -c '
import sys
import xml.etree.ElementTree as ET

uid, text, url, delivery = sys.argv[1:5]
fields = {
    node.get("resource-id").split(":id/", 1)[1]: node.get("text").partition("\n")[2]
    for node in ET.parse(sys.stdin).iter("node")
    if (node.get("resource-id") or "").startswith("dev.graftdeck.hellonfc:id/")
}
records = f"T: (en) {text}\nU: {url}"
expected = {
    "status": f"Intent received ({delivery})",
    "action": "android.nfc.action.NDEF_DISCOVERED",
    "uid": uid,
    "tech": "\n".join(f"android.nfc.tech.{tech}" for tech in ("NfcA", "IsoDep", "Ndef")),
    "ndef": records,
    "read_result": "java.lang.IllegalStateException: Call connect() first!",
}
errors = [f"{field}: expected {value!r}, got {fields.get(field)!r}"
          for field, value in expected.items() if fields.get(field) != value]
sys.exit("\n".join(errors) if errors else 0)
' "$@"
}

present_and_dump() {
    local req_id=$1 delivery=$2 uid=$3 sample_text=$4 url=$5
    local tag_b64 current_dump dump='' error='No UI hierarchy captured'
    tag_b64=$(encode_tag_b64 "$req_id" "$uid" "$sample_text" "$url")
    printf '\nPresenting UID %s (%s), expecting %s\n' "$uid" "$req_id" "$delivery"
    adb_device shell "am start -W -n $helper --es target $hello_package --es tag $tag_b64"

    for attempt in 1 2 3 4 5; do
        if current_dump=$(adb_device shell "trap 'rm -f $dump_path' EXIT; rm -f '$dump_path' && uiautomator dump '$dump_path' >/dev/null && cat '$dump_path'"); then
            dump=$current_dump
            if error=$(check_dump "$uid" "$sample_text" "$url" "$delivery" <<< "$dump" 2>&1); then
                printf '%s\n' "$dump"
                return 0
            fi
        fi
        if [[ $attempt -lt 5 ]]; then
            sleep 1
        fi
    done
    printf '%s\n' "$dump"
    printf 'HelloNFC UI check failed (%s)\n%s\n' "$delivery" "$error" >&2
    return 1
}

adb_device shell am start -W -a android.intent.action.MAIN -c android.intent.category.LAUNCHER -n "$hello_activity"
present_and_dump warm-1 onNewIntent 04A1B2C3D4E5F6 'Graftdeck NFC warm' 'https://example.com/nfc/warm'
adb_device shell am force-stop "$hello_package"
present_and_dump cold-1 onCreate 04112233445566 'Graftdeck NFC cold' 'https://example.com/nfc/cold'
