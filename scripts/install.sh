#!/usr/bin/env bash
# graftdeck installer: one command on Linux (x86-64, arm64) and macOS (Apple Silicon). On Windows, scripts/install.ps1
# sets up WSL2 (Ubuntu) and runs this script inside it.
#
#   bash install.sh [--from FILE | --url BASE] [--prefix DIR] [--home DIR] [--backend auto|x86sim|xnulinux]
#                   [--listen ADDR] [--device-listen ADDR] [--no-service] [--dry-run]
#
# What it does, in order (every step is printed; --dry-run only prints):
#   1. picks the graftdeck binary for this OS/CPU: a local file (--from) or BASE/graftdeck-<os>-<arch> with its .sha256
#   2. installs it to PREFIX (default ~/.local/bin) and creates GRAFTDECK_HOME (default ~/.graftdeck)
#   3. writes a configuration for the backend this host can run, unless one exists (never overwritten)
#   4. installs a user service (systemd --user on Linux, a LaunchAgent on macOS) running `graftdeck serve`
#   5. runs `graftdeck doctor` and prints the panel's address
# The service gets the PATH of the shell that ran the installer (launchd and systemd start services with a bare PATH,
# and a backend's command may be a tool such as limactl or nerdctl).
# It installs no Apple software and asks for no Apple account: Xcode and simulator runtimes are the user's own
# downloads (see the panel's Xcode page). It never runs sudo; steps that need root are printed for the user.
set -euo pipefail

FROM="" URL="${GRAFTDECK_BASE_URL:-}" PREFIX="$HOME/.local/bin" HOME_DIR="${GRAFTDECK_HOME:-$HOME/.graftdeck}"
BACKEND=auto LISTEN="127.0.0.1:7390" DEVICE_LISTEN="127.0.0.1:7391" SERVICE=1 DRY=0
while [ $# -gt 0 ]; do
  case "$1" in
    --from) FROM=$2; shift ;;
    --url) URL=$2; shift ;;
    --prefix) PREFIX=$2; shift ;;
    --home) HOME_DIR=$2; shift ;;
    --backend) BACKEND=$2; shift ;;
    --listen) LISTEN=$2; shift ;;
    --device-listen) DEVICE_LISTEN=$2; shift ;;
    --no-service) SERVICE=0 ;;
    --dry-run) DRY=1 ;;
    -h|--help) sed -n '2,18p' "$0"; exit 0 ;;
    *) echo "unknown option $1 (--help)" >&2; exit 2 ;;
  esac
  shift
done

say() { printf '\033[1m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[33mwarning:\033[0m %s\n' "$*" >&2; }
die() { printf '\033[31merror:\033[0m %s\n' "$*" >&2; exit 1; }
run() { if [ "$DRY" = 1 ]; then printf '    [dry-run] %s\n' "$*"; else "$@"; fi; }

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
  x86sim) command -v x86sim >/dev/null || warn "x86sim is not installed yet: install it from https://github.com/x86sim/x86sim (its README), then run 'graftdeck doctor'" ;;
  xnulinux) warn "xnulinux needs its kernel module and a macOS system disk made on a Mac (its README, 'Requirements'); graftdeck drives it once it runs" ;;
  none) warn "this host runs neither backend directly. On a Mac: run the backends in Linux VMs (docs/INSTALL.md, 'macOS'); elsewhere x86-64 Linux is the simplest host" ;;
  *) die "--backend $BACKEND: auto, x86sim or xnulinux" ;;
esac

# Only a loopback download may start with plain HTTP.
proto='=https'
if [ -n "$URL" ]; then
  octet='(0|[1-9][0-9]?|1[0-9]{2}|2[0-4][0-9]|25[0-5])'
  loopback="^http://(localhost|127\\.$octet\\.$octet\\.$octet|\\[::1\\])(:[0-9]+)?(/|$)"
  if [[ $URL =~ $loopback ]]; then proto='=http,https'
  elif [[ $URL != https://* ]]; then die "--url requires HTTPS or loopback HTTP"
  fi
fi

# 2. binary
BIN="$PREFIX/graftdeck"
TMP=$(mktemp -d); trap 'rm -rf "$TMP"' EXIT
if [ -n "$FROM" ]; then
  [ -f "$FROM" ] || die "--from $FROM: no such file"
  SRC=$FROM
elif [ -n "$URL" ]; then
  NAME="graftdeck-$OS-$ARCH"
  say "downloading $URL/$NAME"
  run curl -q -fsSL --globoff --proto "$proto" --proto-redir =https -o "$TMP/$NAME" "$URL/$NAME"
  run curl -q -fsSL --globoff --proto "$proto" --proto-redir =https -o "$TMP/$NAME.sha256" "$URL/$NAME.sha256"
  if [ "$DRY" = 0 ]; then
    want=$(awk '{print $1}' "$TMP/$NAME.sha256")
    if command -v sha256sum >/dev/null; then got=$(sha256sum "$TMP/$NAME" | awk '{print $1}'); else got=$(shasum -a 256 "$TMP/$NAME" | awk '{print $1}'); fi
    [ "$want" = "$got" ] || die "checksum mismatch for $NAME (want $want, got $got)"
  fi
  SRC="$TMP/$NAME"
else
  die "no binary: pass --from FILE (a build of graftdeck for $OS/$ARCH) or --url BASE (where graftdeck-$OS-$ARCH and its .sha256 are)"
fi
say "installing $BIN"
run mkdir -p "$PREFIX" "$HOME_DIR"
run install -m 0755 "$SRC" "$BIN"
case ":$PATH:" in *":$PREFIX:"*) ;; *) warn "$PREFIX is not on PATH; add it to your shell profile" ;; esac

# 3. configuration (written once; the panel's Settings page edits it afterwards)
CFG="$HOME_DIR/graftdeck.json"
if [ -f "$CFG" ]; then
  say "keeping the existing configuration $CFG"
else
  say "writing $CFG"
  KIND=$BACKEND; [ "$KIND" = none ] && KIND=x86sim
  if [ "$KIND" = x86sim ]; then
    # Graftdeck starts x86sim serve (live screens, device tools, agent audit) on loopback and relays it to the panel
    BE="\"kind\": \"x86sim\", \"enabled\": [\"x86sim\"], \"x86sim\": { \"serve\": { \"url\": \"http://127.0.0.1:7380\", \"listen\": \"127.0.0.1:7380\" } }"
    PANEL="\"listen\": \"$LISTEN\", \"device_listen\": \"$DEVICE_LISTEN\""
  else
    BE="\"kind\": \"$KIND\", \"enabled\": [\"$KIND\"]"
    PANEL="\"listen\": \"$LISTEN\""
  fi
  UPD=""; [ -n "$URL" ] && UPD=",
  \"update\": { \"url\": \"$URL\" }"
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

# 4. service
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
Environment=GRAFTDECK_HOME=$HOME_DIR
Environment=GRAFTDECK_CONFIG=$CFG
Environment="PATH=$PATH"
ExecStart=$BIN serve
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
      warn "no systemd user manager here$([ $WSL = 1 ] && echo ' (WSL: set [boot] systemd=true in /etc/wsl.conf and restart WSL)'); start graftdeck with: $BIN serve"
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
  <key>ProgramArguments</key><array><string>$BIN</string><string>serve</string></array>
  <key>EnvironmentVariables</key><dict><key>GRAFTDECK_HOME</key><string>$HOME_DIR</string><key>GRAFTDECK_CONFIG</key><string>$CFG</string>
    <key>PATH</key><string>$PATH</string></dict>
  <key>RunAtLoad</key><true/><key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>$HOME_DIR/logs/serve.out</string><key>StandardErrorPath</key><string>$HOME_DIR/logs/serve.out</string>
</dict></plist>
EOF
    fi
    run launchctl bootout "gui/$(id -u)/dev.graftdeck.serve" 2>/dev/null || true
    run launchctl bootstrap "gui/$(id -u)" "$PL"
  fi
fi

# 5. check and tell
if [ "$DRY" = 0 ]; then
  say "graftdeck doctor"
  GRAFTDECK_HOME="$HOME_DIR" GRAFTDECK_CONFIG="$CFG" "$BIN" doctor || warn "doctor found problems (above); the panel's Backends and Xcode pages show the same checks"
  for _ in $(seq 1 20); do curl -fs "http://$LISTEN/healthz" >/dev/null 2>&1 && break; sleep 0.5; done
  CODE=""
  if curl -q --noproxy '*' -fs --max-time 3 "http://$LISTEN/api/auth/state" |
      python3 -c 'import json, sys; sys.exit(json.load(sys.stdin).get("setup_needed") is not True)' 2>/dev/null; then
    CODE=$(cat "$HOME_DIR/panel.token" 2>/dev/null || true)
  fi
  echo
  say "Graftdeck is installed"
  echo "    panel:  http://$LISTEN/"
  if [ -n "$CODE" ]; then
    echo "    first visit: create the owner account with the setup code: $CODE"
    echo "                 (or open http://$LISTEN/?setup=$CODE#/setup on this machine)"
  else
    echo "    setup code file: $HOME_DIR/panel.token"
  fi
  echo "    agents: on the panel's AI agents page (one command per client; MCP clients can also sign in through the browser)"
  echo "    others: open the panel's address from their machine (a private network such as NetBird or Tailscale, or a"
  echo "            reverse proxy with TLS: set panel.public_url) and join with an invitation from the Team page"
  echo "    later:  graftdeck update (newest release) · graftdeck backup · graftdeck users reset EMAIL (forgotten password)"
  echo "    config: $CFG"
fi
