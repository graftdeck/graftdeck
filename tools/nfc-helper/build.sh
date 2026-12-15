#!/usr/bin/env bash
set -euo pipefail

export LC_ALL=C
export TZ=UTC

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
src_dir="$script_dir/src/main"
out_apk="$script_dir/build/nfc-helper.apk"
sdk_root="${ANDROID_SDK_ROOT:-${ANDROID_HOME:-}}"
build_tools_ver=""
keystore_path="${NFC_HELPER_KEYSTORE:-}"
key_alias="${NFC_HELPER_KEY_ALIAS:-${KEY_ALIAS:-}}"
source_date_epoch="${SOURCE_DATE_EPOCH:-1704067200}"

usage() {
    cat <<'EOF'
Usage:
  build.sh [options] [SDK_ROOT [KEYSTORE_PATH [KEY_ALIAS]]]

Builds dev.graftdeck.nfchelper (minSdk 28, targetSdk 35) using Android SDK
build-tools only (aapt2, javac, d8, zipalign, apksigner).

Options:
  --sdk <path>           Android SDK root (default: $ANDROID_SDK_ROOT or $ANDROID_HOME)
  --build-tools <ver>    Build-tools version under <sdk>/build-tools (default: latest)
  --keystore <path>      Signing keystore path (optional; throws away temp key if omitted)
  --alias <alias>        Key alias inside --keystore (default: $NFC_HELPER_KEY_ALIAS)
  --out <path>           Output APK path (default: tools/nfc-helper/build/nfc-helper.apk)
  -h, --help             Show this help

Environment variables for signing passwords (required when --keystore is set):
  NFC_HELPER_KEYSTORE_PASS (or KEYSTORE_PASS / KS_PASS)
  NFC_HELPER_KEY_PASS      (or KEY_PASS; defaults to keystore password)
  SOURCE_DATE_EPOCH        Fixed UTC timestamp for deterministic ZIP entries (default: 1704067200)
EOF
}

positional=()
while [[ $# -gt 0 ]]; do
    case "$1" in
        --sdk)
            [[ $# -ge 2 ]] || { echo "Missing value for --sdk" >&2; exit 2; }
            sdk_root=$2
            shift 2
            ;;
        --build-tools)
            [[ $# -ge 2 ]] || { echo "Missing value for --build-tools" >&2; exit 2; }
            build_tools_ver=$2
            shift 2
            ;;
        --keystore)
            [[ $# -ge 2 ]] || { echo "Missing value for --keystore" >&2; exit 2; }
            keystore_path=$2
            shift 2
            ;;
        --alias)
            [[ $# -ge 2 ]] || { echo "Missing value for --alias" >&2; exit 2; }
            key_alias=$2
            shift 2
            ;;
        --out)
            [[ $# -ge 2 ]] || { echo "Missing value for --out" >&2; exit 2; }
            out_apk=$2
            shift 2
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        --)
            shift
            while [[ $# -gt 0 ]]; do
                positional+=("$1")
                shift
            done
            ;;
        -*)
            echo "Unknown option: $1" >&2
            usage >&2
            exit 2
            ;;
        *)
            positional+=("$1")
            shift
            ;;
    esac
done

if [[ ${#positional[@]} -ge 1 ]]; then
    sdk_root=${positional[0]}
fi
if [[ ${#positional[@]} -ge 2 ]]; then
    keystore_path=${positional[1]}
fi
if [[ ${#positional[@]} -ge 3 ]]; then
    key_alias=${positional[2]}
fi
if [[ ${#positional[@]} -gt 3 ]]; then
    echo "Too many positional arguments" >&2
    usage >&2
    exit 2
fi

if [[ -z "$sdk_root" || ! -d "$sdk_root" ]]; then
    echo "Android SDK root not found. Pass --sdk <path> or set ANDROID_SDK_ROOT." >&2
    exit 1
fi

android_jar="$sdk_root/platforms/android-35/android.jar"
if [[ ! -f "$android_jar" ]]; then
    echo "Missing Android 35 platform jar: $android_jar" >&2
    exit 1
fi

if [[ -z "$build_tools_ver" ]]; then
    if [[ ! -d "$sdk_root/build-tools" ]]; then
        echo "Missing build-tools directory under $sdk_root" >&2
        exit 1
    fi
    build_tools_ver=$(find "$sdk_root/build-tools" -mindepth 1 -maxdepth 1 -type d -exec basename {} \; | sort -V | tail -n 1)
    if [[ -z "$build_tools_ver" ]]; then
        echo "No build-tools versions installed under $sdk_root/build-tools" >&2
        exit 1
    fi
fi

build_tools_dir="$sdk_root/build-tools/$build_tools_ver"
if [[ ! -d "$build_tools_dir" ]]; then
    echo "Build-tools directory not found: $build_tools_dir" >&2
    exit 1
fi

find_sdk_tool() {
    local name=$1
    if [[ -x "$build_tools_dir/$name" ]]; then
        printf '%s\n' "$build_tools_dir/$name"
    elif [[ -x "$build_tools_dir/$name.bat" ]]; then
        printf '%s\n' "$build_tools_dir/$name.bat"
    elif [[ -x "$build_tools_dir/$name.exe" ]]; then
        printf '%s\n' "$build_tools_dir/$name.exe"
    else
        echo "Missing $name in $build_tools_dir" >&2
        exit 1
    fi
}

aapt2=$(find_sdk_tool aapt2)
d8=$(find_sdk_tool d8)
zipalign=$(find_sdk_tool zipalign)
apksigner=$(find_sdk_tool apksigner)

if [[ -n "${JAVA_HOME:-}" && -x "$JAVA_HOME/bin/javac" ]]; then
    javac_bin="$JAVA_HOME/bin/javac"
    keytool_bin="$JAVA_HOME/bin/keytool"
else
    javac_bin=$(command -v javac || true)
    keytool_bin=$(command -v keytool || true)
fi

if [[ -z "$javac_bin" || ! -x "$javac_bin" ]]; then
    echo "javac not found. Install JDK 11+ or set JAVA_HOME." >&2
    exit 1
fi

python_bin=$(command -v python3 || true)
if [[ -z "$python_bin" ]]; then
    echo "python3 is required for deterministic APK assembly." >&2
    exit 1
fi

tmp_dir=$(mktemp -d "${TMPDIR:-/tmp}/nfc-helper-build.XXXXXX")
trap 'rm -rf "$tmp_dir"' EXIT

compiled_dir="$tmp_dir/compiled"
gen_dir="$tmp_dir/gen"
classes_dir="$tmp_dir/classes"
dex_dir="$tmp_dir/dex"
mkdir -p "$compiled_dir" "$gen_dir" "$classes_dir" "$dex_dir"

# 1. Compile resources in deterministic order.
flat_files=()
if [[ -d "$src_dir/res" ]]; then
    while IFS= read -r res_file; do
        "$aapt2" compile "$res_file" -o "$compiled_dir"
    done < <(find "$src_dir/res" -type f | LC_ALL=C sort)

    while IFS= read -r flat_file; do
        flat_files+=("$flat_file")
    done < <(find "$compiled_dir" -type f -name '*.flat' | LC_ALL=C sort)
fi

# 2. Link resources and manifest against android-35.
link_args=(
    link
    -I "$android_jar"
    --manifest "$src_dir/AndroidManifest.xml"
    --java "$gen_dir"
    --min-sdk-version 28
    --target-sdk-version 35
    --version-code 1
    --version-name 1.0
    --auto-add-overlay
    -o "$tmp_dir/res.apk"
)
if [[ ${#flat_files[@]} -gt 0 ]]; then
    link_args+=("${flat_files[@]}")
fi
"$aapt2" "${link_args[@]}"

# 3. Compile Java sources in deterministic order.
java_files=()
while IFS= read -r java_file; do
    java_files+=("$java_file")
done < <(find "$src_dir/java" "$gen_dir" -type f -name '*.java' | LC_ALL=C sort)

if [[ ${#java_files[@]} -eq 0 ]]; then
    echo "No Java source files found under $src_dir/java" >&2
    exit 1
fi

"$javac_bin" \
    --release 11 \
    -encoding UTF-8 \
    -Xlint:all,-deprecation \
    -classpath "$android_jar" \
    -d "$classes_dir" \
    "${java_files[@]}"

# 4. Dex compiled classes in deterministic order.
class_files=()
while IFS= read -r class_file; do
    class_files+=("$class_file")
done < <(find "$classes_dir" -type f -name '*.class' | LC_ALL=C sort)

"$d8" \
    --release \
    --min-api 28 \
    --lib "$android_jar" \
    --output "$dex_dir" \
    "${class_files[@]}"

# 5. Repack res.apk + classes*.dex with deterministic order, timestamps, and permissions.
# resources.arsc must remain uncompressed (ZIP_STORED) for targetSdk >= 30.
"$python_bin" - "$tmp_dir/res.apk" "$dex_dir" "$tmp_dir/unsigned.apk" "$source_date_epoch" <<'PY'
import datetime
import glob
import os
import sys
import zipfile

res_apk, dex_dir, out_apk, epoch_str = sys.argv[1:5]
dt = datetime.datetime.fromtimestamp(int(epoch_str), tz=datetime.timezone.utc)
zip_dt = (dt.year, dt.month, dt.day, dt.hour, dt.minute, dt.second)

entries = {}
with zipfile.ZipFile(res_apk, "r") as zin:
    for info in zin.infolist():
        if info.is_dir():
            continue
        compress_type = (
            zipfile.ZIP_STORED
            if info.filename == "resources.arsc" or info.compress_type == zipfile.ZIP_STORED
            else zipfile.ZIP_DEFLATED
        )
        entries[info.filename] = (zin.read(info.filename), compress_type)

for dex_path in sorted(glob.glob(os.path.join(dex_dir, "classes*.dex"))):
    with open(dex_path, "rb") as f:
        entries[os.path.basename(dex_path)] = (f.read(), zipfile.ZIP_DEFLATED)

with zipfile.ZipFile(out_apk, "w") as zout:
    for name in sorted(entries.keys()):
        data, compress_type = entries[name]
        zi = zipfile.ZipInfo(filename=name, date_time=zip_dt)
        zi.compress_type = compress_type
        zi.create_system = 3
        zi.external_attr = 0o100644 << 16
        zi.flag_bits = 0
        zi.extra = b""
        if compress_type == zipfile.ZIP_DEFLATED:
            zout.writestr(zi, data, compress_type=compress_type, compresslevel=9)
        else:
            zout.writestr(zi, data, compress_type=compress_type)
PY

# 6. Zipalign on 4-byte boundary before APK v2/v3 signing.
"$zipalign" -f -p 4 "$tmp_dir/unsigned.apk" "$tmp_dir/aligned.apk"

# 7. Sign with provided keystore or a throwaway keystore in tmp_dir.
if [[ -z "$keystore_path" ]]; then
    if [[ -z "$keytool_bin" || ! -x "$keytool_bin" ]]; then
        echo "keytool not found. Install a JDK or pass an existing --keystore." >&2
        exit 1
    fi
    keystore_path="$tmp_dir/throwaway.p12"
    key_alias="nfc-helper"
    export APKSIGNER_KS_PASS="graftdeck-throwaway"
    export APKSIGNER_KEY_PASS="$APKSIGNER_KS_PASS"
    if ! "$keytool_bin" -genkeypair \
        -keystore "$keystore_path" \
        -storetype PKCS12 \
        -alias "$key_alias" \
        -keyalg RSA \
        -keysize 2048 \
        -validity 10000 \
        -dname "CN=Graftdeck NFC Helper,O=Graftdeck" \
        -storepass:env APKSIGNER_KS_PASS \
        -keypass:env APKSIGNER_KEY_PASS \
        -noprompt >"$tmp_dir/keytool.log" 2>&1; then
        cat "$tmp_dir/keytool.log" >&2
        exit 1
    fi
else
    if [[ ! -f "$keystore_path" ]]; then
        echo "Keystore not found: $keystore_path" >&2
        exit 1
    fi
    if [[ -z "$key_alias" ]]; then
        echo "Missing key alias. Pass --alias <alias> or set NFC_HELPER_KEY_ALIAS." >&2
        exit 2
    fi
    ks_pass="${NFC_HELPER_KEYSTORE_PASS:-${KEYSTORE_PASS:-${KS_PASS:-}}}"
    if [[ -z "$ks_pass" ]]; then
        echo "Missing keystore password in env (NFC_HELPER_KEYSTORE_PASS, KEYSTORE_PASS, or KS_PASS)." >&2
        exit 2
    fi
    key_pass="${NFC_HELPER_KEY_PASS:-${KEY_PASS:-$ks_pass}}"
    export APKSIGNER_KS_PASS="$ks_pass"
    export APKSIGNER_KEY_PASS="$key_pass"
fi

mkdir -p "$(dirname -- "$out_apk")"
"$apksigner" sign \
    --ks "$keystore_path" \
    --ks-key-alias "$key_alias" \
    --ks-pass env:APKSIGNER_KS_PASS \
    --key-pass env:APKSIGNER_KEY_PASS \
    --min-sdk-version 28 \
    --v1-signing-enabled false \
    --v2-signing-enabled true \
    --v3-signing-enabled true \
    --out "$out_apk" \
    "$tmp_dir/aligned.apk"

"$apksigner" verify --min-sdk-version 28 "$out_apk"

# 8. Print output APK path, size, and SHA-256.
abs_out=$(cd -- "$(dirname -- "$out_apk")" && pwd)/$(basename -- "$out_apk")
size_bytes=$(wc -c < "$abs_out" | tr -d '[:space:]')
if command -v sha256sum >/dev/null 2>&1; then
    sha256=$(sha256sum "$abs_out" | awk '{print $1}')
else
    sha256=$(shasum -a 256 "$abs_out" | awk '{print $1}')
fi

printf 'APK: %s\nSize: %s bytes\nSHA-256: %s\n' "$abs_out" "$size_bytes" "$sha256"
