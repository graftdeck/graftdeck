#!/usr/bin/env bash
# graftdeck installer: one command on Linux (x86-64, arm64) and macOS (Apple Silicon). On Windows, scripts/install.ps1
# sets up WSL2 (Ubuntu) and runs this script inside it.
#
#   bash install.sh [--from FILE | --url BASE | --repo OWNER/NAME [--version latest|vX.Y.Z]] [--prefix DIR] [--home DIR]
#                   [--backend auto|x86sim|xnulinux|none] [--x86sim auto|yes|no] [--x86sim-dir DIR]
#                   [--x86sim-from FILE | --x86sim-url BASE | --x86sim-repo OWNER/NAME [--x86sim-version latest|vX.Y.Z]]
#                   [--listen ADDR] [--device-listen ADDR] [--x86sim-serve-port PORT] [--update-ports]
#                   [--android] [--no-service] [--no-browser] [--no-check] [--dry-run]
#
# What it does, in order (every step is printed; --dry-run only prints):
#   1. picks the graftdeck binary for this OS/CPU: a local file (--from), BASE/graftdeck-<os>-<arch> with its .sha256
#      (--url), or the same files from a GitHub release (--repo, --version; defaults: GRAFTDECK_REPO, GRAFTDECK_VERSION)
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
#   4. writes a configuration for the backend this host can run; --android (or GRAFTDECK_ANDROID=1) also enables the
#      android engine (Cuttlefish), in a kept configuration too, and checks what it needs: cvd, adb and /dev/kvm,
#      which scripts/install-android.sh installs as root (the exact command is printed when something is missing). --update-ports also updates the three listen settings
#      and x86sim's serve URL in an existing x86sim configuration, saving the old file as .bak.
#   5. installs a user service (systemd --user on Linux, a LaunchAgent on macOS) running `graftdeck serve`
#   6. runs `graftdeck doctor`, prints the panel's address and, on a first install, opens the setup page in this
#      machine's browser with the setup code filled in (Windows' browser under WSL; not in an SSH session, without
#      a display, or with --no-browser): only the owner's email, password and team are left to type.
#      --no-check leaves the final checks and browser launch to a calling installer.
# The service gets the PATH of the shell that ran the installer (launchd and systemd start services with a bare PATH,
# and a backend's command may be a tool such as limactl or nerdctl).
# It installs no Apple software and asks for no Apple account: Xcode and simulator runtimes are the user's own
# downloads (see the panel's Xcode page). It never runs sudo; steps that need root are printed for the user.
set -euo pipefail

FROM="" URL="${GRAFTDECK_BASE_URL:-}" PREFIX="$HOME/.local/bin" HOME_DIR="${GRAFTDECK_HOME:-$HOME/.graftdeck}"
REPO="${GRAFTDECK_REPO:-}" VERSION="${GRAFTDECK_VERSION:-latest}"
X86SIM=auto X86SIM_FROM="" X86SIM_URL="${GRAFTDECK_X86SIM_URL:-}" X86SIM_REPO="${GRAFTDECK_X86SIM_REPO:-x86sim/x86sim}"
# The x86sim release this Graftdeck was tested with end to end (the one-command installer on a Windows 11 PC, 12 Dec 2026; 0.13.0 ran there too, upgraded in place, but no installer run used it yet). x86sim ships often
# (six releases from 10 to 12 Dec 2026), so `latest` can be a version nobody ran Graftdeck with; it stays one flag away.
X86SIM_TESTED=v0.12.9
X86SIM_VERSION="${GRAFTDECK_X86SIM_VERSION:-$X86SIM_TESTED}" X86SIM_DIR="${GRAFTDECK_X86SIM_DIR:-$HOME/.local/share/graftdeck/x86sim}"
# What x86sim's Xcode setup and app builds need from Debian/Ubuntu: Swift's own list for Ubuntu 24.04 (swiftlang/swift-docker
# 6.2/ubuntu/24.04/Dockerfile; its versioned libgcc/libstdc++ -dev packages as build-essential, which every release has) and the narrow curses library its lldb links (without it x86sim aliases the wide one,
# whose symbol versions lldb lacks; seen 12 Dec 2026 on a fresh Ubuntu 24.04 WSL image), and libssl-dev (xtool's CXKit
# includes openssl/pkcs7.h), liblzma-dev (xtool's unxip includes lzma.h: without it a fresh Ubuntu 24.04 WSL image failed
# "'lzma.h' file not found", 12 Dec 2026), and zip, poppler-utils and libheif-examples (x86sim warns "zip / pdftocairo /
# heif-convert is missing" without them), python3-venv and python3-pip (its pymobiledevice3 venv: "ensurepip is not
# available" without them, same day) and the -dev packages a working 24.04 host had (bz2, sqlite3, libusb, uuid). Not Ubuntu's libimobiledevice-dev: its 1.3.0 lacks idevice_events_subscribe, which xtool's
# SwiftyMobileDevice needs, and the build then fails where it would otherwise build its own copy (seen the same day).
# GRAFTDECK_X86SIM_PACKAGES sets it.
X86SIM_PACKAGES="${GRAFTDECK_X86SIM_PACKAGES:-binutils git unzip gnupg2 build-essential libcurl4-openssl-dev libedit2 libpython3-dev libsqlite3-0 libxml2-dev libncurses-dev libz3-dev pkg-config tzdata zlib1g-dev libncurses6 libssl-dev liblzma-dev zip poppler-utils libheif-examples python3-venv python3-pip libbz2-dev libsqlite3-dev libusb-1.0-0-dev uuid-dev ffmpeg}"
BACKEND=auto LISTEN="127.0.0.1:7390" DEVICE_LISTEN="127.0.0.1:7391" X86SIM_SERVE_PORT=7380
SERVICE=1 DRY=0 BROWSER=1 CHECK=1 UPDATE_PORTS=0 ANDROID="${GRAFTDECK_ANDROID:-0}"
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
    --android) ANDROID=1 ;;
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
say "platform: $OS/$ARCH$([ $WSL = 1 ] && echo ' (WSL2)')"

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
}
[ "$BACKEND" = xnulinux ] && xnulinux_checks

# 2. binary
BIN="$PREFIX/graftdeck"
TMP=$(mktemp -d); trap 'rm -rf "$TMP"' EXIT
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
  say "downloading $URL/$NAME"
  fetch "$URL/$NAME" "$TMP/$NAME"
  fetch "$URL/$NAME.sha256" "$TMP/$NAME.sha256"
  if [ "$DRY" = 0 ]; then
    want=$(awk '{print $1}' "$TMP/$NAME.sha256")
    got=$(sha256_of "$TMP/$NAME")
    [ "$want" = "$got" ] || die "checksum mismatch for $NAME (want $want, got $got)"
  fi
  SRC="$TMP/$NAME"
else
  die "no binary: pass --from FILE (a build of graftdeck for $OS/$ARCH), --url BASE (where graftdeck-$OS-$ARCH and its .sha256 are) or --repo OWNER/NAME (its GitHub releases)"
fi
say "installing $BIN"
run mkdir -p "$PREFIX" "$HOME_DIR"
# through a temporary name: install(1) removes the old file first, and a copy that then failed left no graftdeck
# at all, so the next run could not read its own settings (a Windows 11 test PC, 12 Dec 2026)
run install -m 0755 "$SRC" "$BIN.part"
run mv -f "$BIN.part" "$BIN"
case ":$PATH:" in *":$PREFIX:"*) ;; *) warn "$PREFIX is not on PATH; add it to your shell profile" ;; esac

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
CFG="$HOME_DIR/graftdeck.json"
if [ -f "$CFG" ]; then
  if [ "$UPDATE_PORTS" = 1 ]; then
    say "setting the listen addresses in $CFG"
    run python3 - "$CFG" "$LISTEN" "$DEVICE_LISTEN" "$X86SIM_LISTEN" <<'PY'
import json
import os
from pathlib import Path
import shutil
import sys
from tempfile import NamedTemporaryFile

path = Path(sys.argv[1]).resolve()
text = path.read_text(encoding="utf-8")
# Graftdeck's config parser allows full-line // comments.
cfg = json.loads("\n".join(line for line in text.splitlines() if not line.lstrip().startswith("//")))
panel = cfg.setdefault("panel", {})
serve = cfg.setdefault("backend", {}).setdefault("x86sim", {}).setdefault("serve", {})
panel.update(listen=sys.argv[2], device_listen=sys.argv[3])
serve.update(listen=sys.argv[4], url="http://" + sys.argv[4])
with NamedTemporaryFile(mode="w", encoding="utf-8", dir=path.parent, delete=False) as f:
    staged = Path(f.name)
    try:
        json.dump(cfg, f, indent=2, ensure_ascii=False)
        f.write("\n")
        f.close()
        shutil.copy2(path, str(path) + ".bak")
        os.replace(staged, path)
    finally:
        staged.unlink(missing_ok=True)
PY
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

# 4b. the android engine (Cuttlefish): enabled in the configuration, its system parts checked
case "$ANDROID" in 1|yes) ANDROID=1 ;; 0|no) ANDROID=0 ;; *) die "GRAFTDECK_ANDROID must be 1 (yes) or 0 (no)" ;; esac
if [ "$ANDROID" = 1 ]; then
  [ "$OS/$ARCH" = linux/amd64 ] || die "--android: Cuttlefish's phone runs on x86-64 Linux (this is $OS/$ARCH)"
  say "enabling the android engine in $CFG"
  run python3 - "$CFG" <<'PY'
import json, os, shutil, sys
from pathlib import Path
from tempfile import NamedTemporaryFile
path = Path(sys.argv[1]).resolve()
lines = path.read_text(encoding="utf-8").splitlines()
head = [l for l in lines if l.lstrip().startswith("//")]
cfg = json.loads("\n".join(l for l in lines if not l.lstrip().startswith("//")))
backend = cfg.setdefault("backend", {})
enabled = backend.get("enabled") or [backend.get("kind", "x86sim")]
if "android" not in enabled:
    backend["enabled"] = enabled + ["android"]
    with NamedTemporaryFile(mode="w", encoding="utf-8", dir=path.parent, delete=False) as f:
        staged = Path(f.name)
        try:
            f.write("".join(l + "\n" for l in head) + json.dumps(cfg, indent=2, ensure_ascii=False) + "\n")
            f.close()
            os.chmod(staged, 0o600)
            os.replace(staged, path)
        finally:
            staged.unlink(missing_ok=True)
PY
  missing=""
  for t in cvd adb; do command -v "$t" >/dev/null 2>&1 || missing="$missing $t"; done
  { [ -r /dev/kvm ] && [ -w /dev/kvm ]; } || missing="$missing /dev/kvm-access"
  if [ -n "$missing" ]; then
    helper="$(cd "$(dirname "$0")" 2>/dev/null && pwd)/install-android.sh"
    if [ ! -f "$helper" ]; then
      helper=install-android.sh
      [ -n "$REPO" ] && helper="<(curl -fsSL https://github.com/$REPO/releases/latest/download/install-android.sh)"
    fi
    warn "android engine: missing$missing; as root, then log in again (WSL: wsl --shutdown): sudo bash $helper $(id -un)"
  else
    say "android engine: cvd, adb and /dev/kvm are ready; fetch its image in the panel (Engines) or with: graftdeck android-image fetch"
    say "the image comes from Google (ci.android.com); Google says that using this Android Virtual Device means agreeing to the Google Terms of Service (https://policies.google.com/terms)"
  fi
fi

# 5. service
if [ "$SERVICE" = 1 ] && [ "$OS" = darwin ]; then
  case "$HOME_DIR" in "$HOME/Documents"*|"$HOME/Desktop"*|"$HOME/Downloads"*)
    warn "$HOME_DIR is in a folder macOS protects: the service waits on a permission dialog the first time (and after each new graftdeck build) until someone answers it. A home such as ~/.graftdeck avoids it" ;;
  esac
fi
if [ "$SERVICE" = 1 ]; then
  if [ "$OS" = linux ]; then
    UNIT="$HOME/.config/systemd/user/graftdeck.service"
    say "user service $UNIT"
    if [ "$DRY" = 0 ]; then
      mkdir -p "$(dirname "$UNIT")"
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

[Install]
WantedBy=default.target
EOF
    fi
    if command -v systemctl >/dev/null && systemctl --user show-environment >/dev/null 2>&1; then
      run systemctl --user daemon-reload
      run systemctl --user enable --now graftdeck.service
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
    run launchctl bootout "gui/$(id -u)/dev.graftdeck.serve" 2>/dev/null || true
    run launchctl bootstrap "gui/$(id -u)" "$PL"
  fi
fi

# 6. check and tell
if [ "$DRY" = 0 ] && [ "$CHECK" = 1 ]; then
  say "graftdeck doctor"
  GRAFTDECK_HOME="$HOME_DIR" GRAFTDECK_CONFIG="$CFG" "$BIN" doctor || warn "doctor found problems (above); the panel's Backends and Xcode pages show the same checks"
  # the address the service really uses (a kept configuration may differ from this run's --listen)
  EFF=$(GRAFTDECK_HOME="$HOME_DIR" GRAFTDECK_CONFIG="$CFG" "$BIN" config 2>/dev/null || true)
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
    echo "    engine: x86sim at $X86SIM_CMD. Next, finish x86sim's Setup: it checks this computer, installs Darling"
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
fi
