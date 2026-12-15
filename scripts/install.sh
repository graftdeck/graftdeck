#!/usr/bin/env bash
# graftdeck installer: one command on Linux (x86-64, arm64) and macOS (Apple Silicon). On Windows, scripts/install.ps1
# sets up WSL2 (Ubuntu) and runs this script inside it.
#
#   bash install.sh [--from FILE | --url BASE | --repo OWNER/NAME [--version latest|vX.Y.Z]] [--prefix DIR] [--home DIR]
#                   [--backend auto|x86sim|xnulinux|none] [--x86sim auto|yes|no] [--x86sim-dir DIR]
#                   [--x86sim-from FILE | --x86sim-url BASE | --x86sim-repo OWNER/NAME [--x86sim-version latest|vX.Y.Z]]
#                   [--listen ADDR] [--device-listen ADDR] [--x86sim-serve-port PORT] [--update-ports]
#                   [--xcode PATH [--rebuild-xcode]]
#                   [--android [emulator|cuttlefish|no]] [--accept-android-sdk-license]
#                   [--pools auto|off|ios=N,android=M] [--ready-timeout-seconds SECONDS]
#                   [--pool-reserve-mib MIB] [--pool-ios-mib MIB] [--pool-android-mib MIB]
#                   [--no-service] [--no-browser] [--no-check] [--dry-run]
#   bash install.sh --wait-ready [--prefix DIR] [--home DIR] [--ready-timeout-seconds SECONDS]
#
# What it does, in order (every step is printed; --dry-run only prints):
#   1. picks the graftdeck binary for this OS/CPU: a local file (--from), BASE/graftdeck-<os>-<arch> (--url), or the
#      same file from a GitHub release (--repo, --version; defaults: GRAFTDECK_REPO, GRAFTDECK_VERSION). A download is
#      installed only when BASE/SHA256SUMS.sig is the Graftdeck release key's signature of BASE/SHA256SUMS
#      (`ssh-keygen -Y verify`, from openssh-client) and SHA256SUMS lists the binary's SHA-256
#   2. installs it to PREFIX (default ~/.local/bin) and creates GRAFTDECK_HOME (default ~/.graftdeck)
#   3. installs x86sim when this host runs it (x86-64 Linux) and none is found (--x86sim auto; yes reinstalls, no
#      skips): the AppImage from x86sim's GitHub releases (--x86sim-repo, default x86sim/x86sim; --x86sim-version,
#      default the tested release in X86SIM_TESTED, or latest), a mirror folder holding SHA256SUMS and the AppImage (--x86sim-url) or a local file
#      (--x86sim-from), checked against SHA256SUMS. It goes to DIR/x86sim.AppImage (--x86sim-dir, default
#      ~/.local/share/graftdeck/x86sim; a version-less name, so x86sim's self-update replaces it in place), linked as
#      PREFIX/x86sim. GRAFTDECK_X86SIM_REPO, _VERSION, _URL and _DIR set the defaults. x86sim's own Setup (it checks
#      the computer, installs Darling and downloads iOS from Apple) is left to the owner: x86sim's page at
#      http://127.0.0.1:7380/ in a browser on this machine (or through SSH port forwarding), or `x86sim aot setup`.
#      xnulinux is not installed (a kernel module, a reboot and a macOS disk made on a Mac): its host checks are shown.
#   4. writes a configuration for the backend this host can run; --android (or GRAFTDECK_ANDROID=1) asks for
#      Google's Android SDK licence, installs the Emulator after consent, and otherwise selects Cuttlefish.
#      In unattended runs the bare --android selects Cuttlefish; --android emulator needs --accept-android-sdk-license.
#      Android installs on this engine host. Both engines need /dev/kvm. --update-ports also updates the three listen settings
#      and x86sim's serve URL in an existing x86sim configuration, saving the old file as .bak.
#   5. prepares the requested Xcode archive (and the XCTest files `x86sim test` needs from it) and the Android image, then
#      starts the device pools and waits for readiness (25 minutes by default).
#      --pools and GRAFTDECK_POOLS choose the pool sizes; --wait-ready repeats the wait for an existing installation.
#   6. runs `graftdeck doctor`, prints the panel's address and, on a first install, opens the setup page in this
#      machine's browser with the setup code filled in (Windows' browser under WSL; not in an SSH session, without
#      a display, or with --no-browser): only the owner's email, password and team are left to type.
#      --no-check leaves the final checks and browser launch to a calling installer.
# The service gets the PATH of the shell that ran the installer (launchd and systemd start services with a bare PATH,
# and a backend's command may be a tool such as limactl or nerdctl).
# Xcode and simulator runtimes are the user's own downloads (see Platforms › iOS in the panel).
# For the Emulator, it can run the Android root helper via sudo to install missing host prerequisites.
set -euo pipefail

FROM="" URL="${GRAFTDECK_BASE_URL:-}" PREFIX="$HOME/.local/bin" HOME_DIR="${GRAFTDECK_HOME:-$HOME/.graftdeck}"
REPO="${GRAFTDECK_REPO:-}" VERSION="${GRAFTDECK_VERSION:-latest}"
X86SIM=auto X86SIM_FROM="" X86SIM_URL="${GRAFTDECK_X86SIM_URL:-}" X86SIM_REPO="${GRAFTDECK_X86SIM_REPO:-x86sim/x86sim}"
# The x86sim release this Graftdeck is pinned to. 0.13.3 (13 Dec 2026) takes upstream fixes Graftdeck had worked around
# (a test plan's StoreKit configuration, dSYM folders in re-signed apps, the scheme's Run configuration, Pods scripts
# under dash) and adds fresher screenshots; Graftdeck's sessions ran on it on a Windows 11 PC on 14 Dec 2026. The
# one-command installer last ran end to end with 0.13.2 (a clean WSL2 distro of the same PC, 13 Dec 2026). x86sim ships often (six releases from
# 10 to 12 Dec 2026), so `latest` can be a version nobody ran Graftdeck with; it stays one flag away.
X86SIM_TESTED=v0.13.3
X86SIM_VERSION="${GRAFTDECK_X86SIM_VERSION:-$X86SIM_TESTED}" X86SIM_DIR="${GRAFTDECK_X86SIM_DIR:-$HOME/.local/share/graftdeck/x86sim}"
# What x86sim's Xcode setup and app builds need from Debian/Ubuntu: Swift's own list for Ubuntu 24.04 (swiftlang/swift-docker
# 6.2/ubuntu/24.04/Dockerfile; its versioned libgcc/libstdc++ -dev packages as build-essential, which every release has) and the narrow curses library its lldb links (without it x86sim aliases the wide one,
# whose symbol versions lldb lacks; seen 12 Dec 2026 on a fresh Ubuntu 24.04 WSL image), and libssl-dev (xtool's CXKit
# includes openssl/pkcs7.h), liblzma-dev (xtool's unxip includes lzma.h: without it a fresh Ubuntu 24.04 WSL image failed
# "'lzma.h' file not found", 12 Dec 2026), and zip, poppler-utils and libheif-examples (x86sim warns "zip / pdftocairo /
# heif-convert is missing" without them), python3-venv and python3-pip (its pymobiledevice3 venv: "ensurepip is not
# available" without them, same day) and the -dev packages a working 24.04 host had (bz2, sqlite3, libusb, uuid). Not Ubuntu's libimobiledevice-dev: its 1.3.0 lacks idevice_events_subscribe, which xtool's
# SwiftyMobileDevice needs, and the build then fails where it would otherwise build its own copy (seen the same day).
# x86sim's asset compiler also converts SVG assets with rsvg-convert (librsvg2-bin) and HEIC assets with heif-convert,
# whose HEVC decoder Ubuntu 24.04 ships apart (libheif-plugin-libde265): without them RevenueCatUI's own Media.xcassets
# failed "rsvg-convert exited 127" and "heif-convert exited 1: ... Unsupported codec" (a Windows 11 test PC, same day).
# xcbuild needs ninja for React Native and Expo CocoaPods workspaces. GRAFTDECK_X86SIM_PACKAGES sets the list.
X86SIM_PACKAGES="${GRAFTDECK_X86SIM_PACKAGES:-binutils git unzip gnupg2 build-essential libcurl4-openssl-dev libedit2 libpython3-dev libsqlite3-0 libxml2-dev libncurses-dev libz3-dev pkg-config tzdata zlib1g-dev libncurses6 libssl-dev liblzma-dev zip poppler-utils libheif-examples libheif-plugin-libde265 librsvg2-bin python3-venv python3-pip libbz2-dev libsqlite3-dev libusb-1.0-0-dev uuid-dev ffmpeg ninja-build}"
BACKEND=auto LISTEN="127.0.0.1:7390" DEVICE_LISTEN="127.0.0.1:7391" X86SIM_SERVE_PORT=7380
SERVICE=1 DRY=0 BROWSER=1 CHECK=1 UPDATE_PORTS=0 ANDROID="${GRAFTDECK_ANDROID:-0}"
ACCEPT_ANDROID_SDK_LICENSE=0 ANDROID_SDK="" ANDROID_IMAGE=""
ANDROID_SDK_TERMS=https://developer.android.com/studio/terms
# Match the Android Emulator default in internal/config/android_emulator.go for the dry-run plan.
ANDROID_DEFAULT_IMAGE='system-images;android-36;google_apis_playstore;x86_64'
POOLS=${GRAFTDECK_POOLS:-} WAIT_ONLY=0 SKIP_IOS_READY=0
XCODE="" REBUILD_XCODE=0 XCODE_STATUS=0 XCTEST="" POOL_PHASE=""
# The Graftdeck release key (internal/release/release.pub, the key `graftdeck update` trusts too). scripts/release.sh
# writes it here in a release's install.sh; a checkout's scripts/install.sh reads the checkout's file (release_key).
RELEASE_KEY=""
# WSL measurements: 3.4 GiB per iPhone; an Android spare 3.1-3.5 GiB on Google's Emulator (13 Dec 2026). An iPhone takes 1.5–1.8 min to erase and return.
POOL_RESERVE_MIB=${GRAFTDECK_POOL_RESERVE_MIB:-6144} POOL_IOS_MIB=${GRAFTDECK_POOL_IOS_MIB:-3584}
POOL_ANDROID_MIB=${GRAFTDECK_POOL_ANDROID_MIB:-3584}
READY_TIMEOUT=${GRAFTDECK_READY_TIMEOUT_SECONDS:-1500}
READY_POLL=${GRAFTDECK_READY_POLL_SECONDS:-5} READY_PROBE=${GRAFTDECK_READY_PROBE_SECONDS:-15}
READY_STALL=${GRAFTDECK_READY_STALL_SECONDS:-600}
while [ $# -gt 0 ]; do
  case "$1" in
    --from) FROM=$2; shift ;;
    --url) URL=$2; shift ;;
    --repo) REPO=$2; shift ;;
    --version) VERSION=$2; shift ;;
    --prefix) PREFIX=$2; shift ;;
    --home) HOME_DIR=$2; shift ;;
    --backend) BACKEND=$2; shift ;;
    --x86sim) X86SIM=$2; shift ;;
    --x86sim-from) X86SIM_FROM=$2; shift ;;
    --x86sim-url) X86SIM_URL=$2; shift ;;
    --x86sim-repo) X86SIM_REPO=$2; shift ;;
    --x86sim-version) X86SIM_VERSION=$2; shift ;;
    --x86sim-dir) X86SIM_DIR=$2; shift ;;
    --listen) LISTEN=$2; shift ;;
    --device-listen) DEVICE_LISTEN=$2; shift ;;
    --x86sim-serve-port) X86SIM_SERVE_PORT=$2; shift ;;
    --update-ports) UPDATE_PORTS=1 ;;
    --android)
      ANDROID=yes
      if [ $# -ge 2 ] && [[ $2 != -* ]]; then ANDROID=$2; shift; fi ;;
    --accept-android-sdk-license) ACCEPT_ANDROID_SDK_LICENSE=1 ;;
    --xcode) [ $# -ge 2 ] && [ -n "$2" ] || { echo "--xcode requires a path" >&2; exit 2; }; XCODE=$2; shift ;;
    --rebuild-xcode) REBUILD_XCODE=1 ;;
    --xcode-status) XCODE_STATUS=1 ;; # Shared status probe for the Windows installer.
    --xctest-platform) [ $# -ge 2 ] || { echo "--xctest-platform requires missing or always" >&2; exit 2; }
      XCTEST=$2; shift ;; # The Windows installer's XCTest step after its own Xcode steps.
    --pause-pools|--defer-pools|--start-pools) POOL_PHASE=${1#--} ;; # Windows calls each phase around setup.
    --pools|--pool-reserve-mib|--pool-ios-mib|--pool-android-mib|--ready-timeout-seconds)
      [ $# -ge 2 ] || { echo "$1 requires a value" >&2; exit 2; }
      case "$1" in
        --pools) [ -n "$2" ] || { echo "--pools requires a value" >&2; exit 2; }; POOLS=$2 ;;
        --pool-reserve-mib) POOL_RESERVE_MIB=$2 ;;
        --pool-ios-mib) POOL_IOS_MIB=$2 ;;
        --pool-android-mib) POOL_ANDROID_MIB=$2 ;;
        --ready-timeout-seconds) READY_TIMEOUT=$2 ;;
      esac
      shift ;;
    --wait-ready) WAIT_ONLY=1 ;;
    --skip-ios-ready) SKIP_IOS_READY=1 ;; # The Windows installer supports -IOS none.
    --no-service) SERVICE=0 ;;
    --no-browser) BROWSER=0 ;;
    --no-check) CHECK=0 ;;
    --dry-run) DRY=1 ;;
    -h|--help) awk 'NR > 1 && /^#/ { sub(/^# ?/, ""); print; next } NR > 1 { exit }' "$0"; exit 0 ;;
    *) echo "unknown option $1 (--help)" >&2; exit 2 ;;
  esac
  shift
done

say() { printf '\033[1m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[33mwarning:\033[0m %s\n' "$*" >&2; }
die() { printf '\033[31merror:\033[0m %s\n' "$*" >&2; exit 1; }
run() { if [ "$DRY" = 1 ]; then printf '    [dry-run] %s\n' "$*"; else "$@"; fi; }
sha256_of() { if command -v sha256sum >/dev/null; then sha256sum "$1"; else shasum -a 256 "$1"; fi | awk '{print $1}'; }
json_str() { printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g'; }
sd_env() { printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g; s/%/%%/g'; }   # inside "..." of a systemd Environment=
sd_exec() { sd_env "$1" | sed 's/\$/$$/g'; }                               # inside "..." of ExecStart= (no $VAR expansion)
xml_str() { printf '%s' "$1" | sed 's/&/\&amp;/g; s/</\&lt;/g; s/>/\&gt;/g'; }

[[ $POOLS == '' || $POOLS == auto || $POOLS == off || $POOLS =~ ^ios=(0|[1-9][0-9]{0,8}),android=(0|[1-9][0-9]?)$ ]] ||
  die "--pools requires auto, off or ios=N,android=M"
for n in "$POOL_RESERVE_MIB" "$READY_TIMEOUT"; do
  [[ $n =~ ^(0|[1-9][0-9]{0,8})$ ]] || die "the pool reserve and readiness timeout must be nonnegative integers"
done
for n in "$POOL_IOS_MIB" "$POOL_ANDROID_MIB" "$READY_POLL" "$READY_PROBE" "$READY_STALL"; do
  [[ $n =~ ^[1-9][0-9]{0,8}$ ]] || die "per-device memory in MiB and readiness intervals in seconds must be positive integers"
done
case "$ANDROID" in
  1) ANDROID=yes ;;
  0) ANDROID=no ;;
  yes|ask|emulator|cuttlefish|no) ;;
  *) die "--android (or GRAFTDECK_ANDROID) requires emulator, cuttlefish, no, yes or ask" ;;
esac
case "$XCTEST" in ''|missing|always) ;; *) die "--xctest-platform requires missing or always" ;; esac

BIN="$PREFIX/graftdeck" CFG="$HOME_DIR/graftdeck.json"
graftdeck() { GRAFTDECK_HOME="$HOME_DIR" GRAFTDECK_CONFIG="$CFG" "$BIN" "$@"; }

# Keep the Windows and Linux readiness decisions on the engine host, under the same Linux user as the service.
install_devices() {
  GRAFTDECK_HOME="$HOME_DIR" GRAFTDECK_CONFIG="$CFG" python3 - "$BIN" "$1" "$READY_TIMEOUT" \
    "$READY_POLL" "$READY_PROBE" "$READY_STALL" "$SKIP_IOS_READY" "$XCODE" "$REBUILD_XCODE" <<'PY'
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import re
from selectors import DefaultSelector, EVENT_READ
import shlex
import signal
import stat
import subprocess
import sys
from tempfile import NamedTemporaryFile
import time

binary, mode, seconds, poll, probe, stall, skip_ios, archive, rebuild = sys.argv[1:]
seconds, poll, probe, stall = map(int, (seconds, poll, probe, stall))
deadline = time.monotonic() + (seconds if mode == "wait" else probe)

def capture(argv, limit, stdin=None):
    until = min(deadline, time.monotonic() + probe)
    if until <= time.monotonic():
        return None
    # Bound output even if the engine floods stdout or a child holds the pipe open after the command exits.
    try:
        with subprocess.Popen(argv, stdin=subprocess.PIPE if stdin else subprocess.DEVNULL,
                              stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, start_new_session=True) as proc:
            try:
                if stdin:
                    proc.stdin.write(stdin)
                    proc.stdin.close()
                data = bytearray()
                with DefaultSelector() as selector:
                    selector.register(proc.stdout, EVENT_READ)
                    while len(data) <= limit:
                        remaining = until - time.monotonic()
                        if remaining <= 0 or not selector.select(remaining):
                            return None
                        chunk = os.read(proc.stdout.fileno(), min(65536, limit + 1 - len(data)))
                        if not chunk:
                            return bytes(data) if proc.wait(timeout=max(0, until - time.monotonic())) == 0 else None
                        data.extend(chunk)
                return None
            except subprocess.TimeoutExpired:
                return None
            finally:
                # The group can still have children even when its leader has exited.
                try:
                    if proc.returncode is None:
                        os.killpg(proc.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
    except OSError:
        return None

def decode(data):
    try:
        obj = json.loads(data or b'')
        return obj if isinstance(obj, dict) else {}
    except (ValueError, RecursionError):
        return {}

def duration(value):
    # Effective config durations were validated by Graftdeck, which uses Go duration units.
    units = {'h': 3600, 'm': 60, 's': 1, 'ms': .001, 'us': .000001, 'µs': .000001,
             'μs': .000001, 'ns': .000000001}
    return sum(float(n) * units[unit] for n, unit in re.findall(r'(\d*\.?\d+)([a-zµμ]+)', value))

if mode == "wait" and not seconds:
    print("Readiness wait skipped. Follow device preparation in the panel.", flush=True)
    sys.exit(0)

# Graftdeck's own CLI supplies validated defaults, expanded paths and environment overrides.
config_limit = 1 << 20
cfg = decode(capture([binary, 'config'], config_limit))
if not cfg.get('backend'):
    sys.exit("Could not read the effective Graftdeck configuration.")
backend = cfg['backend']
enabled = backend['enabled']
android = backend['android']
ios = backend['x86sim']
scrcpy = android['scrcpy']

if mode in ('xcode-status', 'xcode', 'xctest-missing', 'xctest-always'):
    version_pattern = r'[0-9]+(?:\.[0-9]+)*'
    statuses = r'(ok|missing|update|check|fail|warn)'
    # Only plain versioned archive names identify the same release shown by xcresulttool.
    expected = re.fullmatch(r'Xcode_(' + version_pattern + r')\.xip', Path(archive).name, re.IGNORECASE)

    def xcode_status():
        global deadline
        deadline = time.monotonic() + probe
        data = capture(ios['command'] + ['dev', 'status'], ios['pool']['output_bytes']) or b''
        report = data.decode('utf-8', 'replace')

        def rows(label):
            return re.findall(r'^' + statuses + r'[ \t]+' + re.escape(label) +
                              r'(?=[ \t]|$)[ \t]*(.*)$', report, re.MULTILINE)

        def ok(label):
            return [state for state, _ in rows(label)] == ['ok']

        result_tool = rows("Apple's xcresulttool (from Xcode.xip, in a phone)")
        version = None
        if len(result_tool) == 1 and result_tool[0][0] == 'ok':
            version = re.match(r'Xcode (' + version_pattern + r') \([0-9A-Za-z]+\)(?=[: \t]|$)',
                               result_tool[0][1].rstrip())
        parts = rows("Apple's simulator parts")
        apple_parts = [state for state, _ in parts] == ['ok'] if parts else bool(version) or None
        complete = bool(version) and bool(apple_parts) and all(ok(name) for name in ('iOS SDK', 'Swift Build', 'XcodeGen'))
        installed = version[1] if version else ''
        requested = expected[1] if expected else ''
        return dict(version=installed, archiveVersion=requested, appleParts=apple_parts, complete=complete,
                    matchesArchive=complete and requested == installed)

    def xctest_platform(refresh):
        # x86sim test takes XCTest's frameworks from its own sdks/ folder first, then from a Darwin SDK, which x86sim
        # 0.12.9 looks for under ~/.config/swiftpm only, while x86sim dev setup sdk registers it where SwiftPM keeps it,
        # ~/.swiftpm on a stock Ubuntu (x86sim's xctest/targets.rs find_platform and dev/mod.rs swiftpm_dir). Every XCTest
        # run on a Windows 11 test PC (12 Dec 2026) ended "x86sim test: no XCTest frameworks for iPhoneSimulator".
        # 0.13.2 also looks in the registered SDK. `x86sim test fetch-platform` copies the files into sdks/, which every
        # version reads first; so after a new SDK the copy is renewed, or tests would load an older Xcode's XCTest.
        fetch = ios['command'] + ['test', 'fetch-platform', 'ios']
        bounded = ['timeout', f'--kill-after={probe}s', '600s'] + fetch
        # Without a hint, fetch-platform succeeds only when x86sim finds the files by itself (then nothing is copied).
        if not refresh and subprocess.run(bounded, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode == 0:
            print("XCTest platform files are in place.", flush=True)
            return True
        # Where SwiftPM, and so x86sim dev setup sdk, keeps the SDK: $XDG_CONFIG_HOME/swiftpm, ~/.swiftpm or ~/.config/swiftpm.
        config_home = os.environ.get('XDG_CONFIG_HOME')
        roots = ([Path(config_home) / 'swiftpm'] if config_home else []) + [Path.home() / '.swiftpm', Path.home() / '.config/swiftpm']
        platforms = next((p for p in (root / 'swift-sdks/darwin.artifactbundle/Developer/Platforms' for root in roots)
                          if (p / 'iPhoneSimulator.platform/Developer/Library/Frameworks/XCTest.framework').is_dir()), None)
        command = ' '.join(map(shlex.quote, fetch))
        if platforms:
            print("Copying XCTest platform files for iPhoneSimulator from the Xcode SDK.", flush=True)
            env = dict(os.environ, X86SIM_XCTEST_PLATFORMS=str(platforms))
            if subprocess.run(bounded, stdout=subprocess.DEVNULL, env=env).returncode == 0:
                print("XCTest platform files are set up.", flush=True)
                return True
            command = f'X86SIM_XCTEST_PLATFORMS={shlex.quote(str(platforms))} {command}'
        else:
            command = f'X86SIM_XCTEST_PLATFORMS=<the Xcode SDK>/Developer/Platforms {command}'
        print(f"warning: XCTest platform files are not set up, so app tests cannot run yet. Run: {command}",
              file=sys.stderr, flush=True)
        return False

    if mode.startswith('xctest-'):
        sys.exit(0 if xctest_platform(mode == 'xctest-always') else 1)

    status = xcode_status()
    if mode == 'xcode-status':
        print(json.dumps(status))
        sys.exit(0)
    if status['matchesArchive'] and rebuild == '0':
        print(f"Xcode {status['version']} is already set up", flush=True)
        xctest_platform(False)
        sys.exit(0)

    limit = duration(cfg['session']['timeouts']['build'])
    for step in (['sdk', '--xip', str(Path(archive).absolute())], ['swiftbuild'], ['xcodegen']):
        print(f"Setting up Xcode ({step[0]}).", flush=True)
        command = ['timeout', f'--kill-after={probe}s', f'{limit}s'] + ios['command'] + ['dev', 'setup'] + step
        if subprocess.run(command).returncode:
            sys.exit("Xcode setup failed. Check Platforms › iOS in the panel.")
    status = xcode_status()
    if not status['complete'] or (expected and not status['matchesArchive']):
        sys.exit("Could not confirm Xcode setup. Check Platforms › iOS in the panel.")
    print(f"Xcode {status['version']} is set up.", flush=True)
    xctest_platform(True)
    sys.exit(0)

def scrcpy_file():
    path = Path(scrcpy['server'].replace('{version}', scrcpy['version'])).expanduser()
    return Path(cfg['paths']['home']) / 'android' / path

def verified(path):
    try:
        with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), 'rb') as server:
            if not stat.S_ISREG(os.fstat(server.fileno()).st_mode):
                return False
            data = server.read(scrcpy['server_max_bytes'] + 1)
        return (0 < len(data) <= scrcpy['server_max_bytes']
                and hashlib.sha256(data).hexdigest() == scrcpy['sha256'].lower())
    except OSError:
        return False

if mode == 'scrcpy':
    if 'android' not in enabled:
        sys.exit(0)
    if scrcpy['enabled'] == 'off':
        print("scrcpy server disabled in Graftdeck settings.")
        sys.exit(0)
    path = scrcpy_file()
    if not verified(path):
        # Fetch this independently of the image so existing Android devices can stay running.
        timeout = duration(scrcpy['download_timeout'])
        deadline = time.monotonic() + timeout
        probe = timeout
        limit = scrcpy['server_max_bytes']
        url = scrcpy['url'].replace('{version}', scrcpy['version'])
        data = capture(['curl', '-q', '-fsSL', '--globoff', '--proto', '=https', '--proto-redir', '=https',
                        '--max-time', str(timeout), '--max-filesize', str(limit), '--', url], limit)
        if not data or hashlib.sha256(data).hexdigest() != scrcpy['sha256'].lower():
            sys.exit("scrcpy server download failed or did not match the configured SHA-256.")
        path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        with NamedTemporaryFile(dir=path.parent, delete=False) as staged:
            try:
                staged.write(data)
                staged.close()
                os.replace(staged.name, path)
            finally:
                Path(staged.name).unlink(missing_ok=True)
    print("scrcpy server verified.")
    sys.exit(0)

listen = cfg['panel']['listen']
host, port = listen.rsplit(':', 1)
host = {'': '127.0.0.1', 'localhost': '127.0.0.1', '0.0.0.0': '127.0.0.1', '[::]': '[::1]'}.get(host, host)
try:
    loopback = ipaddress.ip_address(host.strip('[]')).is_loopback
except ValueError:
    loopback = False
if not loopback or not re.fullmatch(r'[0-9]{1,5}', port):
    sys.exit("Readiness needs a loopback or wildcard panel listener for the local setup key.")
url = f'http://{host}:{port}'

def panel(path, method='GET'):
    try:
        with os.fdopen(os.open(cfg['panel']['token_file'], os.O_RDONLY | os.O_NONBLOCK), 'rb') as f:
            if not stat.S_ISREG(os.fstat(f.fileno()).st_mode):
                return {}
            token = f.read(257).strip()
    except OSError:
        return {}
    if not re.fullmatch(rb'[!-~]{1,256}', token):
        return {}
    left = min(probe, deadline - time.monotonic())
    if left <= 0:
        return {}
    # No proxy, redirects or inherited curl settings. Keep the setup key out of arguments and messages.
    return decode(capture(['curl', '-q', '--noproxy', '*', '-fs', '--globoff', '--proto', '=http', '--max-time', str(left),
                           '--max-filesize', str(config_limit), '-H', '@-', '-H', f'Origin: {url}',
                           '-X', method, url + path], config_limit, b'Authorization: Bearer ' + token + b'\n'))

def overview(engine):
    return panel('/api/engines/' + engine + '/overview')

def pause(until):
    time.sleep(max(0, min(poll, until - time.monotonic())))

if mode == 'image':
    # Let the service fetch as the engine user; the panel keeps the job visible if the installer stops waiting.
    deadline = time.monotonic() + duration(android['fetch_timeout'])
    progress = time.monotonic() + stall
    job_id, last = '', None
    while time.monotonic() < min(deadline, progress):
        if not job_id:
            health = overview('android').get('health', {})
            image = health.get('facts', {}).get('Android image', '') if isinstance(health.get('facts'), dict) else ''
            if isinstance(image, str) and image.startswith('/'):
                print("Android image already installed.")
                sys.exit(0)
            if image and not health.get('checking'):
                job = panel('/api/engines/android/image/fetch', 'POST')
                candidate = job.get('id')
                if not isinstance(candidate, str) or not re.fullmatch(r'j[0-9]{1,20}-[0-9]{1,20}', candidate):
                    sys.exit("Could not start the Android image download. Check Platforms › Android in the panel.")
                job_id = candidate
                print("Downloading the Android image. Follow it in Platforms › Android.", flush=True)
        else:
            job = panel('/api/jobs/' + job_id)
            if job.get('state') == 'done':
                print("Android image ready.")
                sys.exit(0)
            if job.get('state') == 'failed':
                sys.exit("Android image download failed. Check Platforms › Android in the panel.")
            lines = job.get('log')
            if isinstance(lines, list) and lines and lines[-1] != last:
                last = lines[-1]
                progress = time.monotonic() + stall
        pause(min(deadline, progress))
    sys.exit("Android image preparation is still pending. Check Platforms › Android in the panel.")

want_ios = (ios['pool']['size'] or cfg['session']['warm_pool']) if 'x86sim' in enabled else 0
want_android = android['pool']['size'] if 'android' in enabled else 0
check_aot = 'x86sim' in enabled and skip_ios == '0'
aot_route = '/api/engines/x86sim/pretranslation'
start_requested = False
run_seen = run_done = False
late_missing = 0
last = None
progress = time.monotonic() + stall
pending = "waiting for engine status"
ios_ready = 0
print(f"Waiting up to {seconds}s for device readiness.", flush=True)
while time.monotonic() < min(deadline, progress):
    parts = []
    if check_aot:
        state = panel(aot_route)
        device = state.get('device')
        counts = capture(ios['command'] + ['aot', 'status', '--device', device], ios['pool']['output_bytes']) if isinstance(device, str) and device else None
        chunks = re.search(rb'\b([0-9]{1,9}) chunks: ([0-9]{1,9}) up to date, ([0-9]{1,9}) stale, ([0-9]{1,9}) missing\b', counts or b'')
        complete = False
        if chunks:
            total, current, stale, missing = map(int, chunks.groups())
            # Every chunk there is prepared; stale ones are x86sim refreshing chunks its running phones grew (they work,
            # and x86sim updates them by itself). With the pool's phones up, x86sim 0.13.2 kept 108-109 of 1730 stale
            # for good and the wait ran into its deadline although both phones were ready (a Windows 11 PC, 13 Dec 2026).
            # Missing ones after a run this wait saw finish are libraries the phones first loaded after the run had
            # planned its chunks: x86sim 0.13.3 finished 235/235 and then listed one more library, a 0.1 MB watch-face
            # bundle the booted phones had loaded, as missing until the deadline (translated as it runs; the same PC,
            # 14 Dec 2026). A run that was never seen running proves nothing, so missing chunks still count before one.
            complete = total > 0 and current + stale + missing == total and (missing == 0 or run_done)
            late_missing = missing if complete else 0
        if not complete:
            if state.get('state') in ('running', 'paused'):
                run_seen = True
            elif run_seen and state.get('state') == 'idle':
                run_done = True
            if not start_requested and device and state.get('state') == 'idle' and state.get('actions') == ['start']:
                # Graftdeck starts x86sim's own "aot update" and checks again for an active run before launching it.
                start_requested = bool(panel(aot_route + '/start', 'POST'))
            message = state.get('message') or state.get('error')
            detail = f'{current}/{total} chunks, {stale} stale, {missing} missing' if chunks else (
                message if isinstance(message, str) and message else 'waiting for runtime or chunk counts')
            if state.get('state') in ('running', 'paused'):
                detail += ' (' + state['state'] + ')'
            done, planned = state.get('chunks_done'), state.get('chunks_total')
            if state.get('state') == 'running' and type(done) is int and type(planned) is int and 0 <= done <= planned <= 999999999 and planned:
                detail += f', current run {done}/{planned}'
            parts.append('iOS pre-translation ' + detail)
    ready, in_use = [], 0
    for engine, name, target in [('x86sim', 'iPhone', want_ios), ('android', 'Android device', want_android)]:
        pool = overview(engine).get('pool') if target else None
        pool = pool if isinstance(pool, dict) else {}
        count, size, leased = pool.get('ready'), pool.get('size'), pool.get('leased', 0)
        if type(count) is not int or not 0 <= count <= 999999999 or type(size) is not int or size != target:
            count = 0
        if type(leased) is not int or not 0 <= leased <= 999999999:
            leased = 0
        # A pool device an open session holds is there, in use: a rerun or an update with sessions open waited for it
        # until "Readiness wait made no progress" (the Windows test PC, 14 Dec 2026: iPhone pool 1/2 ready, 1 leased).
        if count + leased < target:
            detail = f'{name} pool {count}/{target} ready' + (f' ({leased} in use)' if leased else '')
            note = pool.get('note')
            if isinstance(note, str) and note:
                detail += ' (' + ' '.join(note.split()) + ')'
            parts.append(detail)
        ready.append(count)
        in_use += min(leased, max(0, target - count))
    ios_ready = ready[0]
    if 'android' in enabled and scrcpy['enabled'] != 'off' and not verified(scrcpy_file()):
        parts.append('verified scrcpy server pending')
    if not parts:
        if late_missing:
            print(f"iOS pre-translation finished; {late_missing} library chunk(s) the phones loaded since then are translated as they run.", flush=True)
        print(f"Ready: {ready[0]} iPhone(s) and {ready[1]} Android device(s) waiting" +
              (f", {in_use} more in use by open sessions." if in_use else "."), flush=True)
        sys.exit(0)
    pending = ', '.join(parts)
    if pending != last:
        print("Preparing: " + pending, flush=True)
        last = pending
        progress = time.monotonic() + stall
    pause(min(deadline, progress))

reason = "timed out" if time.monotonic() >= deadline else "made no progress"
print(f"Readiness wait {reason}. Still preparing: {pending}. Follow progress in the panel under Engines.", flush=True)
if want_ios:
    if ios_ready:
        print(f"iPhone pool {ios_ready}/{want_ios} ready.", flush=True)
    print(f"For iPhone pool details, check pool.state in {Path(cfg['paths']['logs']) / 'graftdeck.jsonl'}.", flush=True)
PY
}

# Downloads: HTTPS, or plain HTTP to this machine only (a local mirror); redirects only to HTTPS.
url_ok() {
  local octet='(0|[1-9][0-9]?|1[0-9]{2}|2[0-4][0-9]|25[0-5])'
  local loopback="^http://(localhost|127\\.$octet\\.$octet\\.$octet|\\[::1\\])(:[0-9]+)?(/|$)"
  [[ $1 =~ $loopback ]] && { echo '=http,https'; return; }
  [[ $1 == https://* ]] && { echo '=https'; return; }
  return 1
}
fetch() { # fetch URL OUT
  local proto; proto=$(url_ok "$1") || die "$1: downloads need HTTPS (or plain HTTP on this machine)"
  run curl -q -fsSL --globoff --proto "$proto" --proto-redir =https -o "$2" "$1"
}
repo_ok() { [[ $1 =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]]; }
release_key() {
  if [ -n "$RELEASE_KEY" ]; then echo "$RELEASE_KEY"; return; fi
  local f; f="$(dirname "${BASH_SOURCE[0]}")/../internal/release/release.pub"
  [ -f "${BASH_SOURCE[0]}" ] && [ -f "$f" ] && awk 'NR == 1 { print $1, $2 }' "$f"
}
# check_signature SUMS SIG: SIG is the release key's signature of SUMS in the namespace release@graftdeck, the way
# scripts/release.sh signs (ssh-keygen -Y verify came with OpenSSH 8.1: openssh-portable commit 2a9c9f7272).
check_signature() {
  local key; key=$(release_key) || true
  [ -n "$key" ] || die "this install.sh has no release key to check downloads with: use the install.sh of a release, or scripts/install.sh in a checkout"
  printf 'graftdeck namespaces="release@graftdeck" %s\n' "$key" > "$TMP/allowed_signers"
  ssh-keygen -Y verify -f "$TMP/allowed_signers" -I graftdeck -n release@graftdeck -s "$2" < "$1" >/dev/null ||
    die "$URL/SHA256SUMS.sig is not the Graftdeck release key's signature of $URL/SHA256SUMS: nothing installed"
}
version_ok() { [[ $1 == latest || $1 =~ ^[A-Za-z0-9][A-Za-z0-9._+-]*$ ]]; }
release_base() { # release_base OWNER/NAME VERSION: where a GitHub release's files download from
  if [ "$2" = latest ]; then echo "https://github.com/$1/releases/latest/download"; else echo "https://github.com/$1/releases/download/$2"; fi
}
[ -z "$REPO" ] || repo_ok "$REPO" || die "--repo $REPO: OWNER/NAME"
version_ok "$VERSION" || die "--version $VERSION: latest or a release tag"
repo_ok "$X86SIM_REPO" || die "--x86sim-repo $X86SIM_REPO: OWNER/NAME"
version_ok "$X86SIM_VERSION" || die "--x86sim-version $X86SIM_VERSION: latest or a release tag"
case "$X86SIM" in auto|yes|no) ;; *) die "--x86sim $X86SIM: auto, yes or no" ;; esac
[[ $X86SIM_SERVE_PORT =~ ^[1-9][0-9]{0,4}$ && $X86SIM_SERVE_PORT -le 65535 ]] || die "--x86sim-serve-port requires a port from 1 to 65535"
X86SIM_LISTEN="127.0.0.1:$X86SIM_SERVE_PORT"
[ -z "$URL" ] || url_ok "$URL" >/dev/null || die "--url requires HTTPS or loopback HTTP"
[ -z "$X86SIM_URL" ] || url_ok "$X86SIM_URL" >/dev/null || die "--x86sim-url requires HTTPS or loopback HTTP"

# 1. platform
OS=$(uname -s | tr '[:upper:]' '[:lower:]'); ARCH=$(uname -m)
case "$ARCH" in x86_64|amd64) ARCH=amd64 ;; aarch64|arm64) ARCH=arm64 ;; *) die "unsupported CPU $ARCH" ;; esac
case "$OS" in linux|darwin) ;; *) die "unsupported OS $OS (Windows: use scripts/install.ps1)" ;; esac
WSL=0; grep -qi microsoft /proc/version 2>/dev/null && WSL=1
if [ "$X86SIM" = no ]; then SKIP_IOS_READY=1; fi
if [ "$XCODE_STATUS" = 1 ]; then
  run install_devices xcode-status
  exit
fi
if [ -n "$XCTEST" ]; then
  run install_devices "xctest-$XCTEST"
  exit
fi

# A log of every direct run, named first: an SSH session that ends takes the output with it. It holds the first-visit
# setup code, so only this user may read it. None for a dry run (it changes nothing) or for the steps the Windows
# installer calls (its transcript records them).
INSTALL_LOG="" TEE_PID=""
finish() {
  [ -z "${TMP:-}" ] || rm -rf "$TMP"
  if [ -n "$TEE_PID" ]; then
    exec >&- 2>&-
    # bash 3.2 (macOS) cannot wait for a process substitution: give tee up to 5 s for its last lines
    for _ in $(seq 1 50); do kill -0 "$TEE_PID" 2>/dev/null || break; sleep 0.1; done
  fi
}
trap finish EXIT
if [ "$DRY" = 0 ] && [ "$WAIT_ONLY" = 0 ] && [ -z "$POOL_PHASE" ]; then
  INSTALL_LOG="${XDG_STATE_HOME:-$HOME/.local/state}/graftdeck/install-$(date +%Y%m%d-%H%M%S).log"
  if mkdir -p "$(dirname "$INSTALL_LOG")" 2>/dev/null && (umask 077 && : >> "$INSTALL_LOG") 2>/dev/null; then
    exec > >(tee -a "$INSTALL_LOG") 2>&1
    TEE_PID=${!:-}
    say "log: $INSTALL_LOG"
  else
    warn "cannot write the log $INSTALL_LOG; this run keeps none"
    INSTALL_LOG=""
  fi
fi
say "platform: $OS/$ARCH$([ $WSL = 1 ] && echo ' (WSL2)')"
[ "$REBUILD_XCODE" = 0 ] || [ -n "$XCODE" ] || die "--rebuild-xcode requires --xcode PATH"
if [ -n "$XCODE" ]; then
  [ "$OS/$ARCH" = linux/amd64 ] && [ "$X86SIM" != no ] || die "--xcode requires x86sim on x86-64 Linux"
  [[ $XCODE == *.[xX][iI][pP] && -f $XCODE ]] || die "--xcode requires an existing .xip file"
fi

UNIT="$HOME/.config/systemd/user/graftdeck.service"
POOL_HOLD="${UNIT}.d/99-graftdeck-installer-pools.conf"
pause_pools() {
  if [ "$DRY" = 0 ]; then
    mkdir -p "$(dirname "$POOL_HOLD")"
    # Use the service's environment so saved sizes survive interrupted setup, including legacy warm_pool.
    cat > "$POOL_HOLD" <<'EOF'
[Service]
Environment=GRAFTDECK_BACKEND_X86SIM_POOL_SIZE=0
Environment=GRAFTDECK_BACKEND_ANDROID_POOL_SIZE=0
Environment=GRAFTDECK_SESSION_WARM_POOL=0
EOF
  fi
  run systemctl --user daemon-reload
  if [ -f "$UNIT" ]; then run systemctl --user stop graftdeck.service; fi
}
resume_pools() {
  if [ -f "$POOL_HOLD" ]; then
    run rm -f -- "$POOL_HOLD"
    run systemctl --user daemon-reload
  fi
}
if [ "$POOL_PHASE" = pause-pools ]; then
  pause_pools
  exit
fi
if [ "$WAIT_ONLY" = 1 ]; then
  [ "$OS/$ARCH" = linux/amd64 ] || die "--wait-ready runs on the x86-64 Linux engine host"
  run install_devices wait || warn "Could not check readiness. Follow progress in the panel under Engines."
  exit 0
fi

# Consent is resolved before downloads or changes to the installed binary and configuration.
ANDROID_INTERACTIVE=0
if [ "$DRY" = 0 ] && [ -t 0 ] && [ -z "${CI:-}${SSH_CONNECTION:-}${SSH_TTY:-}" ]; then
  ANDROID_INTERACTIVE=1
fi
if [ "$ANDROID" = ask ]; then
  ANDROID=no
  if [ "$ANDROID_INTERACTIVE" = 1 ]; then
    read -r -p 'Install Android on this engine host? [y/N] ' answer || answer=""
    case "$answer" in [yY]|[yY][eE][sS]) ANDROID=yes ;; esac
  fi
fi
if [ "$ANDROID" = yes ] || [ "$ANDROID" = emulator ]; then
  if [ "$ANDROID" = emulator ] && [ "$ACCEPT_ANDROID_SDK_LICENSE" = 1 ]; then
    say "Android SDK License Agreement accepted via --accept-android-sdk-license ($ANDROID_SDK_TERMS)."
    ANDROID=emulator
  elif [ "$ANDROID_INTERACTIVE" = 1 ]; then
    say "Android SDK License Agreement. Google grants limited use of the SDK to develop for compatible Android devices. It restricts redistribution and requires compliance with applicable law."
    say "Full agreement: $ANDROID_SDK_TERMS"
    read -r -p "Accept Google's Android SDK licence and install the Emulator? [y/N] " answer || answer=""
    case "$answer" in
      [yY]|[yY][eE][sS]) ACCEPT_ANDROID_SDK_LICENSE=1; ANDROID=emulator ;;
      *) say "Android SDK licence declined."; ANDROID=cuttlefish ;;
    esac
  elif [ "$ANDROID" = emulator ]; then
    die "--android emulator requires --accept-android-sdk-license when running without a prompt. Review $ANDROID_SDK_TERMS"
  else
    say "No Android SDK licence prompt in this run. Selecting Cuttlefish. To install the Emulator unattended, use --android emulator --accept-android-sdk-license after reviewing $ANDROID_SDK_TERMS."
    ANDROID=cuttlefish
  fi
fi

# which backend this host can run (x86sim: x86-64 Linux; xnulinux: arm64 Linux with pointer authentication)
detect_backend() {
  if [ "$OS" = linux ] && [ "$ARCH" = amd64 ]; then echo x86sim; return; fi
  if [ "$OS" = linux ] && [ "$ARCH" = arm64 ]; then
    if grep -qw paca /proc/cpuinfo 2>/dev/null && [ "$(getconf PAGESIZE)" = 4096 ]; then echo xnulinux; else echo none; fi; return
  fi
  echo none
}
[ "$BACKEND" = auto ] && BACKEND=$(detect_backend)
say "backend: $BACKEND"
case "$BACKEND" in
  x86sim|xnulinux) ;;
  none) warn "this host runs neither backend directly. On a Mac: run the backends in Linux VMs (docs/INSTALL.md, 'macOS'); elsewhere x86-64 Linux is the simplest host" ;;
  *) die "--backend $BACKEND: auto, x86sim, xnulinux or none" ;;
esac

# xnulinux is not installed here: it needs a kernel module, a reboot for its memory carve-out and a macOS system disk
# made on a Mac. Show what this host has for it, then where the steps are.
xnulinux_checks() {
  local ok=1 mem
  if [ "$OS/$ARCH" != linux/arm64 ]; then warn "xnulinux runs on arm64 Linux; this host is $OS/$ARCH"; ok=0; fi
  grep -qw paca /proc/cpuinfo 2>/dev/null || { warn "xnulinux: no pointer authentication (paca) on this CPU"; ok=0; }
  [ "$(getconf PAGESIZE 2>/dev/null)" = 4096 ] || { warn "xnulinux: the page size is not 4K"; ok=0; }
  mem=$(awk '/^MemTotal:/ {print int($2 / 1048576)}' /proc/meminfo 2>/dev/null || echo 0)
  [ "${mem:-0}" -ge 15 ] || { warn "xnulinux: ${mem:-0} GB of memory; at least 16 GB (24 GB with a simulator and a build)"; ok=0; }
  [ $ok = 1 ] && say "xnulinux: this host has what it needs (PAC, 4K pages, ${mem} GB)"
  say "xnulinux is set up by hand (kernel module, reboot, a macOS disk made on a Mac): docs/INSTALL.md, 'xnulinux'"
  vmapple_checks
}

# xnulinux's vmapple mode (backend.xnulinux.host_mode "vmapple") boots macOS under KVM with vmapple-cli instead of the
# kernel module: any page size, but pointer authentication (paca and pacg), /dev/kvm read/write and a CPU with a 16 KiB
# stage 1 granule, which only `vmapple-cli probe` can tell (vmapple-cli's Documents/Research/host-compatibility.md).
# GRAFTDECK_PROC_ROOT and GRAFTDECK_KVM stand in for /proc and /dev/kvm in tests.
vmapple_checks() {
  local cpuinfo="${GRAFTDECK_PROC_ROOT:-/proc}/cpuinfo" kvm="${GRAFTDECK_KVM:-/dev/kvm}" cli
  if [ "$OS/$ARCH" != linux/arm64 ] || ! grep -qw paca "$cpuinfo" 2>/dev/null || ! grep -qw pacg "$cpuinfo" 2>/dev/null ||
    ! { [ -r "$kvm" ] && [ -w "$kvm" ]; }; then
    say "vmapple: not on this host (it needs arm64 Linux with pointer authentication and read/write $kvm)"
    return 0
  fi
  cli=$(command -v vmapple-cli 2>/dev/null || :)
  [ -n "$cli" ] || { [ -x "$HOME/.local/bin/vmapple-cli" ] && cli="$HOME/.local/bin/vmapple-cli"; } || :
  if [ -z "$cli" ]; then
    say "vmapple: PAC and $kvm are ready; install vmapple-cli and run 'vmapple-cli probe' to check the 16 KiB granule: docs/INSTALL.md, 'vmapple'"
  elif "$cli" probe >/dev/null 2>&1; then
    say "vmapple: this host can run it (PAC, $kvm, and vmapple-cli probe passed: 16 KiB granule, VMApple hypercalls, PSCI 1.1)"
  else
    warn "vmapple: vmapple-cli probe failed on this host; run '$cli probe' to see which check"
  fi
}
[ "$BACKEND" = xnulinux ] && xnulinux_checks

android_helper() {
  local source=${BASH_SOURCE[0]:-}
  if [ -f "$source" ]; then
    printf '%s/install-android.sh\n' "$(cd "$(dirname "$source")" && pwd)"
  fi
}

emulator_prerequisites() {
  local helper expected release=${URL:-} user
  local -a root=()
  [ -c /dev/kvm ] || die "Android needs /dev/kvm on the engine host. Enable hardware virtualization (nested virtualization under WSL2 or a VM)."
  if [ -x /usr/lib/jvm/java-17-openjdk-amd64/bin/java ]; then
    export JAVA_HOME=/usr/lib/jvm/java-17-openjdk-amd64
  elif [ -x /usr/lib/jvm/java-21-openjdk-amd64/bin/java ]; then
    export JAVA_HOME=/usr/lib/jvm/java-21-openjdk-amd64
  fi
  if [ -r /dev/kvm ] && [ -w /dev/kvm ] && command -v curl >/dev/null && command -v unzip >/dev/null &&
    command -v flock >/dev/null && command -v pasta >/dev/null &&
    "${JAVA_HOME:+$JAVA_HOME/bin/}java" -version 2>&1 | awk -F'"' '/version "/ { split($2, v, /[.]/); found = v[1]+0 >= 17 } END { exit !found }'; then
    return
  fi
  user=$(id -un)
  if [ "$(id -u)" != 0 ]; then
    root=(sudo)
    [ "$ANDROID_INTERACTIVE" = 1 ] || root+=(-n)
  fi
  helper=$(android_helper)
  if [ ! -f "$helper" ]; then
    [ -n "$release" ] || { [ -z "$REPO" ] || release=$(release_base "$REPO" "$VERSION"); }
    [ -n "$release" ] || die "Put install-android.sh beside install.sh to install the Emulator's host prerequisites."
    if [ ! -f "$TMP/SHA256SUMS" ]; then
      fetch "$release/SHA256SUMS" "$TMP/SHA256SUMS"
      fetch "$release/SHA256SUMS.sig" "$TMP/SHA256SUMS.sig"
      check_signature "$TMP/SHA256SUMS" "$TMP/SHA256SUMS.sig"
    fi
    helper="$TMP/install-android.sh"
    expected=$(awk '$2 == "install-android.sh" || $2 == "*install-android.sh" { print $1; exit }' "$TMP/SHA256SUMS")
    [ -n "$expected" ] || die "$release/SHA256SUMS does not list install-android.sh"
    fetch "$release/install-android.sh" "$helper"
    [ "$(sha256_of "$helper")" = "$expected" ] || die "Checksum mismatch for $release/install-android.sh"
  fi
  say "Installing the Emulator's host prerequisites (including Java 17)."
  "${root[@]}" timeout --kill-after=15s 1800s bash "$helper" "$user" --emulator ||
    die "The Android root helper failed. Run sudo bash install-android.sh $user --emulator on the engine host, then rerun the installer."
  [ -r /dev/kvm ] && [ -w /dev/kvm ] ||
    die "$user needs read/write /dev/kvm. Log out and back in (on WSL, run wsl --shutdown) so the shell and user service pick up the kvm group, then rerun the installer."
  if [ -x /usr/lib/jvm/java-17-openjdk-amd64/bin/java ]; then
    export JAVA_HOME=/usr/lib/jvm/java-17-openjdk-amd64
  else
    export JAVA_HOME=/usr/lib/jvm/java-21-openjdk-amd64
  fi
}

# android_cli SDKMANAGER: true when this sdkmanager is Google's Android CLI (command-line tools 24.0 and later), whose
# --version prints "1.1.17205650 (Android CLI)". Version 22.0 prints its own number and only warns "Use Android CLI".
android_cli() {
  local out
  out=$(LC_ALL=C timeout --kill-after=10s 120s "$1" --version 2>&1 </dev/null) || true
  case "$out" in *"(Android CLI)"* | *"Android CLI will be used instead"*) return 0 ;; esac
  return 1
}

install_emulator_sdk() (
  # Google's Linux command-line tools 22.0 and published SHA-256 (developer.android.com/studio).
  local archive=commandlinetools-linux-15859902_latest.zip
  local checksum=4e4c464f145a7512b57d088ac6c278c03c9eea610886b35a5e0804e74eedf583
  local tools="$ANDROID_SDK/cmdline-tools" sdkmanager staged="" dest image_dir
  sdkmanager="$tools/latest/bin/sdkmanager"
  image_dir="$ANDROID_SDK/${ANDROID_IMAGE//;//}"
  mkdir -p "$tools"
  exec 9>"$ANDROID_SDK/.graftdeck-install.lock"
  flock -w 60 9 || die "Another installer is using $ANDROID_SDK. Try again after it finishes."
  dest="$tools/latest"
  if [ -x "$sdkmanager" ] && android_cli "$sdkmanager"; then
    # Google's command-line tools 24.0 hand sdkmanager to the Android CLI, which installs packages and records their
    # licences as accepted without showing them or asking (seen on the test PC, Android CLI 1.1.17205650). Put the
    # pinned 22.0, which shows each licence and asks, beside them; Graftdeck's engine also prefers tools that ask.
    say "$ANDROID_SDK's command-line tools are Google's Android CLI, which accepts licences without asking. Adding command-line tools 22.0 beside them."
    dest="$tools/22.0" sdkmanager="$tools/22.0/bin/sdkmanager"
    ! { [ -x "$sdkmanager" ] && android_cli "$sdkmanager"; } ||
      die "$tools/22.0 holds the Android CLI too. Move it away and rerun the installer."
  fi
  if [ ! -x "$sdkmanager" ]; then
    [ ! -e "$dest" ] && [ ! -L "$dest" ] ||
      die "The existing $dest has no executable sdkmanager. Repair it and rerun the installer."
    staged=$(mktemp -d "$tools/.graftdeck.XXXXXX")
    trap 'rm -rf -- "$staged"' EXIT
    say "Downloading Google's Android SDK command-line tools."
    curl -q -fL --proto =https --proto-redir =https --connect-timeout 30 --max-time 600 \
      -o "$staged/$archive" "https://dl.google.com/android/repository/$archive"
    [ "$(sha256_of "$staged/$archive")" = "$checksum" ] || die "Checksum mismatch for Google's $archive"
    unzip -q "$staged/$archive" -d "$staged"
    [ -x "$staged/cmdline-tools/bin/sdkmanager" ] || die "Could not find sdkmanager in Google's command-line tools archive"
    mv "$staged/cmdline-tools" "$dest"
  fi
  # The consent covers Google's Android SDK licence (android-sdk-license) only. sdkmanager --licenses would accept every
  # pending licence (Google TV, XR, preview, MIPS images...), so ask an empty SDK root which licences these packages
  # need, answering no, and accept only those. Licences accepted earlier in this SDK are the user's own.
  local packages=(emulator platform-tools "$ANDROID_IMAGE") probe check asked licence other="" pending="" manual
  manual="$sdkmanager --sdk_root=$ANDROID_SDK --install emulator platform-tools '$ANDROID_IMAGE'"
  say "Checking which licences Android Emulator, platform-tools and $ANDROID_IMAGE ask for."
  probe=$(mktemp -d)
  # sdkmanager closes its input when it has all its answers. Keep sdkmanager's status, even if yes gets SIGPIPE.
  if ! check=$( (set +o pipefail; yes n | timeout --kill-after=15s 600s "$sdkmanager" --sdk_root="$probe" \
    --install "${packages[@]}") 2>&1); then
    rm -rf -- "$probe"
    printf '%s\n' "$check" | tail -n 40 >&2
    die "sdkmanager could not list the licences of the Android packages. See its output above."
  fi
  rm -rf -- "$probe"
  asked=$(printf '%s\n' "$check" | grep -o 'License [A-Za-z0-9._-]*:' | sed 's/^License //; s/:$//' | sort -u || true)
  [ -n "$asked" ] || die "sdkmanager named no licence for the Android packages. Run $manual yourself to see why."
  for licence in $asked; do
    [ ! -f "$ANDROID_SDK/licenses/$licence" ] || continue
    [ "$licence" = android-sdk-license ] || other="$other $licence"
    pending="$pending $licence"
  done
  [ -z "$other" ] ||
    die "These Android packages also ask for licences that the installer's question did not cover:$other. Review and accept them yourself with $manual, then rerun the installer."
  [ -z "$pending" ] || say "Accepting Google's Android SDK licence (android-sdk-license) for these packages."
  say "Installing Android Emulator, platform-tools and $ANDROID_IMAGE."
  (set +o pipefail; yes | timeout --kill-after=15s 1800s "$sdkmanager" --sdk_root="$ANDROID_SDK" --install "${packages[@]}") ||
    die "sdkmanager package installation failed. See its output above."
  [ -x "$ANDROID_SDK/emulator/emulator" ] && [ -x "$ANDROID_SDK/platform-tools/adb" ] &&
    [ -s "$image_dir/system.img" ] && [ -s "$image_dir/ramdisk.img" ] ||
    die "sdkmanager did not install the Emulator, adb and system image in $ANDROID_SDK. See its output above."
)

prepare_emulator() {
  local settings
  [ "$ACCEPT_ANDROID_SDK_LICENSE" = 1 ] || die "Android SDK licence consent is required ($ANDROID_SDK_TERMS)."
  if [ "$DRY" = 1 ]; then
    say "[dry-run] Install Java 17 and Android Emulator host prerequisites if needed, and check /dev/kvm."
    say "[dry-run] Install Google's Android SDK command-line tools, then install emulator, platform-tools and $ANDROID_DEFAULT_IMAGE, accepting only Google's Android SDK licence that these packages ask for."
    say "[dry-run] Set backend.android.engine=emulator and configure the ready-device pool in $CFG."
    return
  fi
  emulator_prerequisites
  settings=$(graftdeck config | python3 -c '
import json, os, sys
a = json.load(sys.stdin)["backend"]["android"]
e = a["emulator"]
print(os.path.expanduser(e["sdk_root"] or a["sdk_dir"] or os.environ.get("ANDROID_SDK_ROOT")
                         or os.environ.get("ANDROID_HOME") or "~/Android/Sdk"))
print(e["system_image"])
') || die "Could not read the Android Emulator settings from $CFG"
  ANDROID_SDK=${settings%$'\n'*}
  ANDROID_IMAGE=${settings##*$'\n'}
  install_emulator_sdk
}

configure_install() {
  if [ "$1" = base ] && [ "$ANDROID" = no ] && [ "$UPDATE_PORTS" = 0 ]; then return 0; fi
  if [ "$OS/$ARCH" = linux/amd64 ] || [ -n "$POOLS" ] || [ "$UPDATE_PORTS" = 1 ]; then
    size_ios=0 size_android=0
    if [ "$OS/$ARCH" = linux/amd64 ]; then
      size_android=1
      if [ "$SKIP_IOS_READY" = 0 ] && { [ "$BACKEND" = x86sim ] || [ "$KEPT" = 1 ]; }; then size_ios=1; fi
    fi
    if [ "$DRY" = 1 ]; then
      [ "$1" = base ] || say "[dry-run] pools: ${POOLS:-auto}; size from engine-host MemTotal in auto mode. Readiness timeout: ${READY_TIMEOUT}s"
    elif [ "$ANDROID" != no ] || [ "$size_ios" = 1 ] || [ "$KEPT" = 1 ] || [ -n "$POOLS" ] || [ "$UPDATE_PORTS" = 1 ]; then
      GRAFTDECK_HOME="$HOME_DIR" python3 - "$1" "$CFG" "$BIN" "$ANDROID" "$ANDROID_SDK" "$size_ios" "$size_android" "$POOLS" \
        "$POOL_RESERVE_MIB" "$POOL_IOS_MIB" "$POOL_ANDROID_MIB" "$KEPT" "$UPDATE_PORTS" \
        "$LISTEN" "$DEVICE_LISTEN" "$X86SIM_LISTEN" <<'PY'
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
from tempfile import NamedTemporaryFile

phase, file, binary, android_engine, sdk, local_ios, local_android, mode, reserve, ios_mib, android_mib, kept, ports, listen, device, serve = sys.argv[1:]
path = Path(file).resolve()
lines = path.read_text(encoding='utf-8').splitlines()
comments = [line for line in lines if line.lstrip().startswith('//')]
cfg = json.loads('\n'.join(line for line in lines if not line.lstrip().startswith('//')))
before = json.dumps(cfg, sort_keys=True)
backend = cfg.setdefault('backend', {})
update_ports = phase != 'pools' and kept == '1' and ports == '1'
if update_ports:
    cfg.setdefault('panel', {}).update(listen=listen, device_listen=device)
    backend.setdefault('x86sim', {}).setdefault('serve', {}).update(listen=serve, url='http://' + serve)
enabled = backend.get('enabled') or [backend.get('kind', 'x86sim')]
if phase == 'base' and android_engine != 'no':
    android = backend.setdefault('android', {})
    if android_engine == 'emulator':
        # Let auto sizing restore a spare after switching from a drained engine.
        if ('android' not in enabled or android.get('engine') != 'emulator') and android.get('pool', {}).get('size') == 0:
            android['pool'].pop('size')
        android.setdefault('emulator', {})['sdk_root'] = sdk
    android['engine'] = android_engine
    if 'android' not in enabled:
        enabled = backend['enabled'] = enabled + ['android']
ios_on = local_ios == '1' and 'x86sim' in enabled
android_on = local_android == '1' and 'android' in enabled
session = cfg.get('session', {})

def configured(engine):
    return backend.get(engine, {}).get('pool', {}).get('size')

if phase == 'pools':
    memory = 0
    if mode == 'off':
        ios, android = 0, 0
    elif mode.startswith('ios='):
        ios, android = (int(part.split('=')[1]) for part in mode.split(','))
        if (ios and 'x86sim' not in enabled) or (android and 'android' not in enabled):
            sys.exit("Enable the engine before setting a positive pool size.")
    else:
        if ios_on or android_on:
            try:
                with open(os.environ.get('GRAFTDECK_POOL_MEMINFO_PATH', '/proc/meminfo'), encoding='ascii') as f:
                    for line in f:
                        parts = line.split()
                        if len(parts) == 3 and parts[0] == 'MemTotal:' and parts[2] == 'kB':
                            memory = int(parts[1]) // 1024
                            break
            except (OSError, ValueError):
                pass
        budget = memory - int(reserve)
        ios_cost, android_cost = int(ios_mib), int(android_mib)
        # Honour saved sizes on an ordinary reinstall and budget for them before adding a new pool.
        saved_ios = (configured('x86sim') or session.get('warm_pool', 0)) if ios_on and not mode else None
        if not mode and ios_on and saved_ios == 0 and configured('x86sim') is None:
            saved_ios = None
        saved_android = configured('android') if android_on and not mode else None
        if saved_ios is not None:
            budget -= saved_ios * ios_cost
        if saved_android is not None:
            budget -= saved_android * android_cost
        choose_ios = ios_on and saved_ios is None
        choose_android = android_on and saved_android is None
        if choose_ios and choose_android:
            choices = [(2, 1), (1, 1), (1, 0)]
        elif choose_ios:
            choices = [(2, 0), (1, 0)]
        elif choose_android:
            choices = [(0, 1)]
        else:
            choices = []
        ios, android = next(((n, m) for n, m in choices if n * ios_cost + m * android_cost <= budget), (0, 0))
        if saved_ios is not None:
            ios = saved_ios
        if saved_android is not None:
            android = saved_android

    # The legacy fallback would turn an explicitly disabled iOS pool back on.
    if mode and session.get('warm_pool', 0):
        session['warm_pool'] = 0
    for engine, size, local in [('x86sim', ios, ios_on), ('android', android, android_on)]:
        if mode == 'off' or mode.startswith('ios=') or local:
            if engine == 'x86sim' and not mode and configured(engine) is None and session.get('warm_pool', 0):
                continue
            backend.setdefault(engine, {}).setdefault('pool', {})['size'] = size

if update_ports or before != json.dumps(cfg, sort_keys=True):
    with NamedTemporaryFile(mode='w', encoding='utf-8', dir=path.parent, delete=False) as f:
        staged = Path(f.name)
        try:
            if not update_ports:
                f.write(''.join(line + '\n' for line in comments))
            json.dump(cfg, f, indent=2, ensure_ascii=False)
            f.write('\n')
            f.close()
            # In particular, Android's requested pool may not exceed the configured instance limit.
            check = subprocess.run([binary, '-config', str(staged), 'config'], stdout=subprocess.DEVNULL, timeout=30)
            if check.returncode:
                sys.exit("Graftdeck rejected the installer configuration.")
            # The port update saved the original configuration before starting the panel.
            if kept == '1' and (phase == 'base' or ports == '0'):
                shutil.copy2(path, str(path) + '.bak')
            os.replace(staged, path)
        finally:
            staged.unlink(missing_ok=True)

if phase == 'pools' and (ios_on or android_on or mode):
    source = f'auto, MemTotal {memory} MiB' if mode in ('', 'auto') else mode
    print(f"Device pools ({source}): {ios} iPhone(s), {android} Android device(s).")
    print("Change backend.x86sim.pool.size and backend.android.pool.size in the panel's Settings, then restart Graftdeck.")
PY
    fi
  fi
}

start_pools() {
  configure_install pools
  resume_pools
  run systemctl --user restart graftdeck.service
}

if [ "$POOL_PHASE" = start-pools ]; then
  [ -f "$CFG" ] || die "No installed configuration at $CFG"
  KEPT=1
  start_pools
  run install_devices wait || warn "Could not check readiness. Follow progress in the panel under Engines."
  exit 0
fi

# 2. binary
TMP=$(mktemp -d) # removed by finish
UPDATE_URL=$URL
if [ -z "$FROM" ] && [ -z "$URL" ] && [ -n "$REPO" ]; then
  URL=$(release_base "$REPO" "$VERSION")
  UPDATE_URL=$(release_base "$REPO" latest)
fi
if [ -n "$FROM" ]; then
  [ -f "$FROM" ] || die "--from $FROM: no such file"
  SRC=$FROM
elif [ -n "$URL" ]; then
  NAME="graftdeck-$OS-$ARCH"
  [ "$DRY" = 1 ] || command -v ssh-keygen >/dev/null ||
    die "checking the release's signature needs ssh-keygen: install openssh-client (Debian, Ubuntu: sudo apt-get install openssh-client; Fedora: sudo dnf install openssh-clients), or install a binary you checked yourself with --from FILE"
  say "checking $URL/SHA256SUMS"
  fetch "$URL/SHA256SUMS" "$TMP/SHA256SUMS"
  fetch "$URL/SHA256SUMS.sig" "$TMP/SHA256SUMS.sig" ||
    die "could not download $URL/SHA256SUMS.sig (curl says why above), so the download cannot be proven to be a Graftdeck release: nothing installed. Releases v0.9.0-rc.1 to v0.9.0-rc.7 were published before releases were signed and have none: install a signed release (--version vX.Y.Z, or that release's own install.sh), or a binary you checked yourself with --from FILE"
  [ "$DRY" = 1 ] || check_signature "$TMP/SHA256SUMS" "$TMP/SHA256SUMS.sig"
  say "downloading $URL/$NAME"
  fetch "$URL/$NAME" "$TMP/$NAME"
  if [ "$DRY" = 0 ]; then
    want=$(awk -v n="$NAME" '{ f = $2; sub(/^\*/, "", f) } f == n { print $1; exit }' "$TMP/SHA256SUMS")
    [ -n "$want" ] || die "$URL/SHA256SUMS does not list $NAME: nothing installed"
    got=$(sha256_of "$TMP/$NAME")
    [ "$want" = "$got" ] || die "checksum mismatch for $NAME (SHA256SUMS has $want, the download $got): nothing installed"
  fi
  SRC="$TMP/$NAME"
else
  die "no binary: pass --from FILE (a build of graftdeck for $OS/$ARCH), --url BASE (where graftdeck-$OS-$ARCH, SHA256SUMS and SHA256SUMS.sig are) or --repo OWNER/NAME (its GitHub releases)"
fi
say "installing $BIN"
run mkdir -p "$PREFIX" "$HOME_DIR"
# through a temporary name: install(1) removes the old file first, and a copy that then failed left no graftdeck
# at all, so the next run could not read its own settings (a Windows 11 test PC, 12 Dec 2026)
run install -m 0755 "$SRC" "$BIN.part"
run mv -f "$BIN.part" "$BIN"
add_login_path() (
  local profile="$HOME/.profile"
  # Bash reads only the first of these files on login. Keep the user's existing profile.
  if [ -f "$HOME/.bash_profile" ]; then profile="$HOME/.bash_profile"
  elif [ -f "$HOME/.bash_login" ]; then profile="$HOME/.bash_login"; fi
  if [ -f "$profile" ] && grep -Fqx '# Graftdeck login PATH' "$profile"; then return; fi
  umask 077
  cat >> "$profile" <<'EOF'

# Graftdeck login PATH
case ":$PATH:" in
  *":$HOME/.local/bin:"*) ;;
  *) export PATH="$HOME/.local/bin:$PATH" ;;
esac
EOF
)
if [ "$OS" = linux ] && [ "$PREFIX" = "$HOME/.local/bin" ]; then
  run add_login_path || warn "Could not add $PREFIX to your login shell PATH"
else
  case ":$PATH:" in *":$PREFIX:"*) ;; *) warn "$PREFIX is not on PATH; add it to your shell profile" ;; esac
fi

# 3. x86sim. X86SIM_CMD names the installed AppImage for the configuration.
X86SIM_CMD=""
x86sim_checks() { # what x86sim's own Setup checks first; warnings only, its Setup has the last word
  local v mem free flags
  v=$(getconf GNU_LIBC_VERSION 2>/dev/null | awk '{print $2}' || true)
  if [ -n "$v" ] && [ "$(printf '%s\n2.39\n' "$v" | sort -V | head -1)" != 2.39 ]; then
    warn "x86sim needs glibc 2.39 or newer (Ubuntu 24.04, Debian 13, Fedora 39 or later); this system has $v"
  fi
  flags=$(grep -m1 '^flags' /proc/cpuinfo 2>/dev/null || true)
  for f in sse4_1 popcnt cx16; do [[ " $flags " == *" $f "* ]] || warn "x86sim: this CPU has no $f"; done
  mem=$(awk '/^MemTotal:/ {print int($2 / 1048576)}' /proc/meminfo 2>/dev/null || echo 0)
  [ "${mem:-0}" -ge 7 ] || warn "x86sim: ${mem:-0} GB of memory; 8 GB minimum, 16 GB recommended"
  free=$(df -Pk "$HOME" 2>/dev/null | awk 'NR == 2 {print int($4 / 1048576)}' || true)
  [ "${free:-0}" -ge 45 ] || warn "x86sim: ${free:-0} GB free in $HOME; about 45 GB is needed while iOS downloads and unpacks"
  for p in curl openssl setsid ip; do command -v "$p" >/dev/null || warn "x86sim needs '$p' (ip is in iproute2, setsid in util-linux)"; done
  if command -v dpkg-query >/dev/null; then
    local missing="" p
    for p in $X86SIM_PACKAGES; do dpkg-query -W -f='${Status}' "$p" 2>/dev/null | grep -q "install ok installed" || missing="$missing $p"; done
    [ -z "$missing" ] || warn "x86sim's Xcode setup and app builds need packages this system lacks; install them with: sudo apt install$missing"
  fi
  # x86sim's xtool needs idevice_events_subscribe from 1.4 for source builds. Ubuntu 24.04 ships 1.3.0.
  if ! pkg-config --atleast-version=1.4 libimobiledevice-1.0 2>/dev/null; then
    warn "building apps from source needs libimobiledevice 1.4 or newer for x86sim's xtool. From the folder with the release helper, run: sudo bash build-libimobiledevice.sh"
  fi
  if [ ! -e /dev/fuse ] || ! { command -v fusermount3 || command -v fusermount; } >/dev/null; then
    warn "no FUSE here: AppImages mount themselves with it. Install fuse3 (e.g. sudo apt install fuse3), or run x86sim with APPIMAGE_EXTRACT_AND_RUN=1"
  fi  # x86sim's pool devices share their identical memory pages through KSM once root turns it on: three idle iPhones
  # used 3,229 MB without it and 2,407 MB with it (a Windows 11 test PC, 13 Dec 2026, where install.ps1 turns it on)
  # (an operator's own graftdeck-ksm.conf, run 0 as Engines says to turn it off, is a choice made: no tip then)
  local ksm=${GRAFTDECK_KSM_DIR:-/sys/kernel/mm/ksm} conf=${GRAFTDECK_KSM_CONF:-/etc/tmpfiles.d/graftdeck-ksm.conf} run=""
  [ -r "$ksm/run" ] && read -r run < "$ksm/run"
  if [ -n "$run" ] && [ "$run" != 1 ] && [ ! -e "$conf" ]; then
    say "pool iPhones can share their identical memory pages (KSM: three idle iPhones used 25 % less memory with it). Leave it off for organizations that do not trust each other; to turn it on at every boot: printf 'w /sys/kernel/mm/ksm/pages_to_scan - - - - 100\\nw /sys/kernel/mm/ksm/run - - - - 1\\n' | sudo tee /etc/tmpfiles.d/graftdeck-ksm.conf >/dev/null && sudo systemd-tmpfiles --create /etc/tmpfiles.d/graftdeck-ksm.conf"
  fi
  # every iPhone's own processes (notifyd, syslogd and more) and each Android device take inotify instances, all counted
  # against one limit per user for the whole kernel (128 by default): on a Windows 11 test PC (15 Dec 2026) two pool
  # iPhones and an Android spare used 91, and at the limit a user manager failed to start ("Too many open files")
  local inotify=${GRAFTDECK_INOTIFY_FILE:-/proc/sys/fs/inotify/max_user_instances} iconf=${GRAFTDECK_INOTIFY_CONF:-/etc/sysctl.d/60-graftdeck-inotify.conf} inst=""
  [ -r "$inotify" ] && read -r inst < "$inotify"
  if [ -n "$inst" ] && [ "$inst" -lt 1024 ] 2>/dev/null && [ ! -e "$iconf" ]; then
    say "pool devices need more inotify instances than this system allows ($inst; two iPhones and an Android device used 91 of 128). To raise the limit at every boot: printf 'fs.inotify.max_user_instances = 1024\\n' | sudo tee /etc/sysctl.d/60-graftdeck-inotify.conf >/dev/null && sudo sysctl -q -p /etc/sysctl.d/60-graftdeck-inotify.conf"
  fi
}
install_x86sim() {
  local app="$X86SIM_DIR/x86sim.AppImage" link="$PREFIX/x86sim" src name want="" got base
  case "$X86SIM" in
    no) return 0 ;;
    auto)
      [ "$BACKEND" = x86sim ] || return 0
      if [ "$OS/$ARCH" != linux/amd64 ]; then
        say "x86sim: it runs on x86-64 Linux, not on this $OS/$ARCH host; install it where it runs (docs/INSTALL.md) and set backend.x86sim.command"
        return 0
      fi
      if [ -x "$app" ]; then say "x86sim: keeping $app (it updates itself)"; X86SIM_CMD=$app; return 0; fi
      if command -v x86sim >/dev/null; then say "x86sim: using $(command -v x86sim)"; return 0; fi ;;
    yes) [ "$OS/$ARCH" = linux/amd64 ] || warn "x86sim runs on x86-64 Linux only; installing it on this $OS/$ARCH host as asked" ;;
  esac
  [ "$OS/$ARCH" = linux/amd64 ] && x86sim_checks
  if [ -n "$X86SIM_FROM" ]; then
    [ -f "$X86SIM_FROM" ] || die "--x86sim-from $X86SIM_FROM: no such file"
    src=$X86SIM_FROM name=$(basename "$X86SIM_FROM")
    if [ -f "$(dirname "$X86SIM_FROM")/SHA256SUMS" ]; then
      want=$(awk -v n="$name" '{ f = $2; sub(/^\*/, "", f) } f == n { print $1 }' "$(dirname "$X86SIM_FROM")/SHA256SUMS")
    fi
    [ -n "$want" ] || warn "x86sim: $name is not checked (no SHA256SUMS next to it lists it)"
  else
    if [ -n "$X86SIM_URL" ]; then base=${X86SIM_URL%/}; else base=$(release_base "$X86SIM_REPO" "$X86SIM_VERSION"); fi
    say "x86sim: reading $base/SHA256SUMS"
    fetch "$base/SHA256SUMS" "$TMP/x86sim-SHA256SUMS"
    if [ "$DRY" = 1 ]; then
      printf '    [dry-run] download the x86sim-<version>-x86_64.AppImage it lists, check it, install %s, link %s\n' "$app" "$link"
      X86SIM_CMD=$app; return 0
    fi
    name=$(awk '{ f = $2; sub(/^\*/, "", f) } f ~ /^x86sim-[0-9A-Za-z._+-]+-x86_64\.AppImage$/ { print f }' "$TMP/x86sim-SHA256SUMS" | tail -1)
    [ -n "$name" ] || die "x86sim: $base/SHA256SUMS lists no x86sim-<version>-x86_64.AppImage"
    want=$(awk -v n="$name" '{ f = $2; sub(/^\*/, "", f) } f == n { print $1 }' "$TMP/x86sim-SHA256SUMS" | tail -1)
    say "x86sim: downloading $name (about 280 MB)"
    fetch "$base/$name" "$TMP/$name"
    src="$TMP/$name"
  fi
  if [ -n "$want" ] && [ "$DRY" = 0 ]; then
    got=$(sha256_of "$src")
    [ "$want" = "$got" ] || die "checksum mismatch for $name (want $want, got $got); nothing was installed"
  fi
  say "x86sim: installing $app"
  run mkdir -p "$X86SIM_DIR"
  run install -m 0755 "$src" "$app.part"
  run mv -f "$app.part" "$app"
  if [ -L "$link" ] || [ ! -e "$link" ]; then
    run ln -sfn "$app" "$link"
  else
    warn "$link exists and is not a link: left as it is; the configuration names $app"
  fi
  X86SIM_CMD=$app
}
install_x86sim

# 4. configuration (the panel's Settings page edits it afterwards)
KEPT=0
if [ -f "$CFG" ]; then
  KEPT=1
  if [ "$UPDATE_PORTS" = 1 ]; then
    say "setting the listen addresses in $CFG"
  else
    say "keeping the existing configuration $CFG"
  fi
  if [ -n "$X86SIM_CMD" ] && ! grep -qF "$X86SIM_CMD" "$CFG"; then
    case ":$PATH:" in *":$PREFIX:"*) ;; *) warn "the kept configuration does not name $X86SIM_CMD: set backend.x86sim.command to it (panel > Settings) unless x86sim is on the service's PATH" ;; esac
  fi
else
  say "writing $CFG"
  KIND=$BACKEND; [ "$KIND" = none ] && KIND=x86sim
  if [ "$KIND" = x86sim ]; then
    # Graftdeck starts x86sim serve (live screens, device tools, agent audit) on loopback and relays it to the panel
    # command runs x86sim directly; shell_bin is what Boot and Build run through the shell: both name the AppImage
    CMD=""; [ -n "$X86SIM_CMD" ] && CMD="\"command\": [\"$(json_str "$X86SIM_CMD")\"], \"shell_bin\": \"$(json_str "$X86SIM_CMD")\", "
    BE="\"kind\": \"x86sim\", \"enabled\": [\"x86sim\"], \"x86sim\": { $CMD\"serve\": { \"url\": \"http://$X86SIM_LISTEN\", \"listen\": \"$X86SIM_LISTEN\" } }"
    PANEL="\"listen\": \"$LISTEN\", \"device_listen\": \"$DEVICE_LISTEN\""
  else
    BE="\"kind\": \"$KIND\", \"enabled\": [\"$KIND\"]"
    PANEL="\"listen\": \"$LISTEN\""
  fi
  UPD=""; [ -n "$UPDATE_URL" ] && UPD=",
  \"update\": { \"url\": \"$(json_str "$UPDATE_URL")\" }"
  if [ "$DRY" = 0 ]; then
    cat > "$CFG" <<EOF
// graftdeck configuration: only the keys that differ from the built-in defaults (panel > Settings shows them all).
{
  "backend": { $BE },
  "panel": { $PANEL }$UPD
}
EOF
    chmod 600 "$CFG"
  else
    echo "    [dry-run] backend: $BE"
    echo "    [dry-run] panel: $PANEL"
  fi
fi

# The environment every graftdeck command needs to find this installation (empty for the default home).
ENVP=""
if [ "$HOME_DIR" != "$HOME/.graftdeck" ] || [ "$CFG" != "$HOME_DIR/graftdeck.json" ]; then
  ENVP="GRAFTDECK_HOME=$(printf '%q' "$HOME_DIR") GRAFTDECK_CONFIG=$(printf '%q' "$CFG") "
fi
START="${ENVP}$(printf '%q' "$BIN") serve"

# 4b. Android is provisioned on the engine host before enabling the selected engine.
CUTTLEFISH_LOCAL=0
if [ "$ANDROID" != no ]; then
  [ "$OS/$ARCH" = linux/amd64 ] || die "--android: the default Android images run on x86-64 Linux (this is $OS/$ARCH)"
  say "Installing Android ($ANDROID) on this engine host$([ "$WSL" = 1 ] && echo ' inside WSL on the Windows PC'). The browser connects to its devices."
fi
if [ "$ANDROID" = emulator ]; then
  prepare_emulator
elif [ "$ANDROID" = cuttlefish ]; then
  say "You can switch to Google's Emulator later in Engines › Android in the panel or by rerunning the installer."
  missing=""
  for t in cvd adb; do command -v "$t" >/dev/null 2>&1 || missing="$missing $t"; done
  { [ -r /dev/kvm ] && [ -w /dev/kvm ]; } || missing="$missing /dev/kvm-access"
  say "The Cuttlefish image comes from Google (ci.android.com). Using it means agreeing to the Google Terms of Service (https://policies.google.com/terms)."
  if [ "$DRY" = 1 ]; then
    say "[dry-run] Check cvd, adb and /dev/kvm, then fetch the Cuttlefish image when the service starts."
    say "[dry-run] Set backend.android.engine=cuttlefish and configure the ready-device pool in $CFG."
  elif [ -n "$missing" ]; then
    helper=$(android_helper)
    if [ ! -f "$helper" ]; then
      helper=install-android.sh
      [ -n "$REPO" ] && helper="<(curl -fsSL https://github.com/$REPO/releases/latest/download/install-android.sh)"
    fi
    warn "android engine: missing$missing; as root, then log in again (WSL: wsl --shutdown): sudo bash $helper $(id -un)"
  else
    CUTTLEFISH_LOCAL=1
    say "android engine: cvd, adb and /dev/kvm are ready"
  fi
elif [ "$DRY" = 1 ]; then
  say "[dry-run] Skip Android installation."
fi

configure_install base

# 5. service
SERVICE_STARTED=0
PREPARE_PANEL=0
if [ "$POOL_PHASE" = defer-pools ] || { [ "$CHECK" = 1 ] && [ "$CUTTLEFISH_LOCAL" = 1 ]; } || [ -n "$XCODE" ]; then
  PREPARE_PANEL=1
fi
if [ "$SERVICE" = 1 ] && [ "$OS" = darwin ]; then
  case "$HOME_DIR" in "$HOME/Documents"*|"$HOME/Desktop"*|"$HOME/Downloads"*)
    warn "$HOME_DIR is in a folder macOS protects: the service waits on a permission dialog the first time (and after each new graftdeck build) until someone answers it. A home such as ~/.graftdeck avoids it" ;;
  esac
fi
if [ "$SERVICE" = 1 ]; then
  if [ "$OS" = linux ]; then
    say "user service $UNIT"
    if [ "$DRY" = 0 ]; then
      mkdir -p "$(dirname "$UNIT")"
      # Builds run as the service's children with its open-file limit: under the user manager's default soft 1024 a large
      # app's build on a Windows 11 test PC (12 Dec 2026) crashed Xcode's build service with "Too many open files (24)".
      # systemd lowers the value to the user manager's hard limit where that is lower (setrlimit_closest).
      cat > "$UNIT" <<EOF
[Unit]
Description=graftdeck control panel, device relay and MCP endpoint
After=network-online.target

[Service]
Environment="GRAFTDECK_HOME=$(sd_env "$HOME_DIR")"
Environment="GRAFTDECK_CONFIG=$(sd_env "$CFG")"
Environment="PATH=$(sd_env "$PATH")"
ExecStart="$(sd_exec "$BIN")" serve
Restart=on-failure
RestartSec=3
LimitNOFILE=1048576

[Install]
WantedBy=default.target
EOF
    fi
    if command -v systemctl >/dev/null && systemctl --user show-environment >/dev/null 2>&1; then
      run systemctl --user daemon-reload
      run systemctl --user enable graftdeck.service
      if [ "$PREPARE_PANEL" = 1 ]; then
        # Windows already paused the installed service before configuring its ports and packages.
        if [ "$POOL_PHASE" != defer-pools ] || [ ! -f "$POOL_HOLD" ]; then pause_pools; fi
        run systemctl --user start graftdeck.service
      fi
      SERVICE_STARTED=1
      loginctl show-user "$USER" 2>/dev/null | grep -q 'Linger=yes' || warn "to keep graftdeck running after you log out: sudo loginctl enable-linger $USER"
    else
      warn "no systemd user manager here$([ $WSL = 1 ] && echo ' (WSL: set [boot] systemd=true in /etc/wsl.conf and restart WSL)'); start graftdeck with: $START"
    fi
  else
    PL="$HOME/Library/LaunchAgents/dev.graftdeck.serve.plist"
    say "LaunchAgent $PL"
    if [ "$DRY" = 0 ]; then
      mkdir -p "$(dirname "$PL")" "$HOME_DIR/logs"
      cat > "$PL" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>dev.graftdeck.serve</string>
  <key>ProgramArguments</key><array><string>$(xml_str "$BIN")</string><string>serve</string></array>
  <key>EnvironmentVariables</key><dict><key>GRAFTDECK_HOME</key><string>$(xml_str "$HOME_DIR")</string><key>GRAFTDECK_CONFIG</key><string>$(xml_str "$CFG")</string>
    <key>PATH</key><string>$(xml_str "$PATH")</string></dict>
  <key>RunAtLoad</key><true/><key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>$(xml_str "$HOME_DIR/logs/serve.out")</string><key>StandardErrorPath</key><string>$(xml_str "$HOME_DIR/logs/serve.out")</string>
</dict></plist>
EOF
    fi
    configure_install pools
    run launchctl bootout "gui/$(id -u)/dev.graftdeck.serve" 2>/dev/null || true
    run launchctl bootstrap "gui/$(id -u)" "$PL"
  fi
fi

if [ "$ANDROID" != no ] || { [ "$OS/$ARCH" = linux/amd64 ] && [ "$KEPT" = 1 ]; }; then
  run install_devices scrcpy || warn "scrcpy is still pending. Retry with graftdeck android-image fetch or in the panel."
fi

if [ -n "$XCODE" ]; then
  run install_devices xcode || warn "Check the Xcode toolchain in the panel under Platforms › iOS."
fi
# XcodeGen finds its default build settings (SettingPresets) next to its binary, where x86sim's Linux build of it leaves
# none: an app from a project.yml without PRODUCT_NAME then builds with no name and fails (a Windows 11 test PC, 13 Dec
# 2026). This line fetches them for the installed version, checked against the checksum Graftdeck knows for it, and does
# nothing when they are there or XcodeGen is not installed: on every run, so a rerun repairs an earlier setup. Engines names the same line as the fix and install.ps1
# runs it too (internal/backend/x86sim_serve.go, xcodegenPresetsFix).
# shellcheck disable=SC2016 # the line is run by sh -c and shown as a command to paste: it must expand there, not here
XCODEGEN_PRESETS='( IFS=; set -f; r=${XDG_DATA_HOME:-$HOME/.local/share}/omarchy-apple-dev/xcodegen; v=$(readlink $r/current); v=${v#xcodegen-}; d=$r/xcodegen-$v; case $(printf %s ${v:-x} | tr -d 0-9.) in ?*) exit 0;; esac; [ -x $d/xcodegen ] && [ ! -f $d/SettingPresets/base.yml ] && [ ! -f $d/XcodeGen_XcodeGenKit.bundle/SettingPresets/base.yml ] || exit 0; case $v in 2.49.0) h=bba12aa09bb01d0a2e47741124071b7ec166a55a936c2aa56398f85f5fb7012d;; *) h=;; esac; h=${GRAFTDECK_XCODEGEN_PRESETS_SHA256:-$h}; case $h in ?*) ;; *) echo Graftdeck has no checksum for the default build settings of XcodeGen $v: update Graftdeck >&2; exit 1;; esac; t=$(mktemp -d $d/.SettingPresets.XXXXXX) || exit 1; curl -q -fsSL --proto =https --max-time 300 -o $t/src.tar.gz https://codeload.github.com/yonaskolb/XcodeGen/tar.gz/refs/tags/$v && tar -xzf $t/src.tar.gz -C $t XcodeGen-$v/SettingPresets && [ -f $t/XcodeGen-$v/SettingPresets/base.yml ] && { c=$(cd $t/XcodeGen-$v/SettingPresets && find . ! -type f ! -type d | grep -q . && echo links; find . -type f -exec sha256sum {} + | LC_ALL=C sort -k2 | sha256sum); [ ${c%% *} = $h ] || { echo The default build settings of XcodeGen $v do not match their checksum >&2; false; }; } && { [ ! -e $d/SettingPresets ] || mv $d/SettingPresets $t/old; } && mv $t/XcodeGen-$v/SettingPresets $d/SettingPresets && echo Added the default build settings of XcodeGen $v to $d/SettingPresets; s=$?; rm -rf $t; exit $s )'
if [ "$OS/$ARCH" = linux/amd64 ] && [ "$X86SIM" != no ]; then
  run sh -c "$XCODEGEN_PRESETS" ||
    warn "XcodeGen has no default build settings, so an app from a project.yml without PRODUCT_NAME builds with no name and fails. To fetch them, run: $XCODEGEN_PRESETS"
fi
PREPARATION_PENDING=0
if [ "$DRY" = 0 ] && [ "$CHECK" = 1 ] && [ "$SERVICE_STARTED" = 1 ] && [ "$CUTTLEFISH_LOCAL" = 1 ]; then
  if ! install_devices image; then
    PREPARATION_PENDING=1
    warn "Device pools remain paused. Rerun the installer after the Android image is ready."
  fi
fi
if [ "$POOL_PHASE" != defer-pools ] && [ "$PREPARATION_PENDING" = 0 ] && { [ "$OS" != darwin ] || [ "$SERVICE" = 0 ]; }; then
  if [ "$SERVICE_STARTED" = 1 ]; then start_pools; else configure_install pools; fi
fi

# 6. check and tell
if [ "$DRY" = 0 ] && [ "$CHECK" = 1 ]; then
  if [ "$PREPARATION_PENDING" = 0 ] && [ "$SERVICE_STARTED" = 1 ] && [ "$OS/$ARCH" = linux/amd64 ]; then
    if [ "$BACKEND" = x86sim ] || [ "$ANDROID" != no ] || [ "$KEPT" = 1 ]; then
      install_devices wait || warn "Could not check readiness. Follow progress in the panel under Engines."
    fi
  fi
  say "graftdeck doctor"
  graftdeck doctor || warn "doctor found problems (above); check Engines and Platforms in the panel"
  # the address the service really uses (a kept configuration may differ from this run's --listen)
  EFF=$(graftdeck config 2>/dev/null || true)
  ADDR=$(python3 -c 'import json, sys; print(json.load(sys.stdin)["panel"]["listen"])' <<<"$EFF" 2>/dev/null || true)
  [ -n "$ADDR" ] && LISTEN=$ADDR
  X86SIM_ADDR=$(python3 -c 'import json, sys; print(json.load(sys.stdin)["backend"]["x86sim"]["serve"]["listen"])' <<<"$EFF" 2>/dev/null || true)
  X86SIM_ADDR=${X86SIM_ADDR:-$X86SIM_LISTEN}
  X86SIM_LOCAL_PORT=${X86SIM_ADDR##*:}
  UP=0
  for _ in $(seq 1 20); do curl -q --noproxy '*' -fs --max-time 2 "http://$LISTEN/healthz" >/dev/null 2>&1 && { UP=1; break; }; sleep 0.5; done
  CODE=""
  if curl -q --noproxy '*' -fs --max-time 3 "http://$LISTEN/api/auth/state" |
      python3 -c 'import json, sys; sys.exit(json.load(sys.stdin).get("setup_needed") is not True)' 2>/dev/null; then
    CODE=$(cat "$HOME_DIR/panel.token" 2>/dev/null || true)
  fi
  echo
  if [ $UP = 1 ]; then
    say "Graftdeck is installed and its panel answers"
  else
    say "Graftdeck is installed, but its panel does not answer yet at http://$LISTEN/"
    if [ "$SERVICE" = 0 ]; then echo "    start it with: $START"
    elif [ "$OS" = linux ]; then echo "    why: systemctl --user status graftdeck; journalctl --user -u graftdeck -n 50   (or start it by hand: $START)"
    else echo "    why: tail -50 $(printf '%q' "$HOME_DIR/logs/serve.out")"; fi
  fi
  echo "    panel:  http://$LISTEN/"
  # the setup page reads the code from its address and hides the field (web/js/auth.js), so a browser on this machine
  # needs nobody to copy it; the code still guards the owner account against anyone else who reaches the panel first
  host=${LISTEN%:*} port=${LISTEN##*:}
  case "$host" in 0.0.0.0|"[::]"|"") host=127.0.0.1 ;; esac
  SETUP_URL="http://$host:$port/?setup=$CODE#/setup"
  OPENED=0
  if [ -n "$CODE" ] && [ "$BROWSER" = 1 ] && [ -z "${SSH_CONNECTION:-}${SSH_TTY:-}" ]; then
    if [ $WSL = 1 ] && command -v explorer.exe >/dev/null; then explorer.exe "$SETUP_URL" >/dev/null 2>&1; OPENED=1  # explorer.exe exits 1 even when it opened it
    elif [ "$OS" = darwin ] && command -v open >/dev/null; then open "$SETUP_URL" >/dev/null 2>&1 && OPENED=1
    elif [ -n "${DISPLAY:-}${WAYLAND_DISPLAY:-}" ] && command -v xdg-open >/dev/null; then xdg-open "$SETUP_URL" >/dev/null 2>&1 && OPENED=1
    fi
  fi
  if [ "$OPENED" = 1 ]; then
    echo "    first visit: your browser shows the setup page with the setup code filled in: choose the owner's email,"
    echo "                 password and team (the code is also in $HOME_DIR/panel.token)"
  elif [ -n "$CODE" ]; then
    echo "    first visit: create the owner account with the setup code: $CODE"
    echo "                 (or open $SETUP_URL on this machine)"
  else
    echo "    setup code file: $HOME_DIR/panel.token"
  fi
  if [ -n "$X86SIM_CMD" ]; then
    echo "    engine: x86sim at $X86SIM_CMD. Check x86sim's Setup for any remaining steps. Setup checks this computer, installs Darling"
    echo "            (it may ask for your password once) and downloads iOS from Apple (about 8 GB). Open x86sim's page at"
    echo "            http://127.0.0.1:$X86SIM_LOCAL_PORT/ in a browser on this machine (another computer:"
    echo "            ssh -L $X86SIM_LOCAL_PORT:127.0.0.1:$X86SIM_LOCAL_PORT <this machine> first), or in a terminal here: x86sim aot setup check,"
    echo "            then x86sim aot setup install-darling. Apple's terms allow its simulators and SDKs only on"
    echo "            Apple-branded computers: README, 'Apple's software and terms'."
  fi
  echo "    agents: on the panel's AI agents page (one command per client; MCP clients can also sign in through the browser)"
  echo "    others: open the panel's address from their machine (a private network such as NetBird or Tailscale, or a"
  echo "            reverse proxy with TLS: set panel.public_url) and join with an invitation from the Team page"
  echo "    later:  ${ENVP}graftdeck update (newest release)"
  echo "            ${ENVP}graftdeck backup"
  echo "            ${ENVP}graftdeck users reset EMAIL (forgotten password)"
  echo "    config: $CFG"
  [ -z "$INSTALL_LOG" ] || echo "    log:    $INSTALL_LOG"
fi
