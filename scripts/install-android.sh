#!/usr/bin/env bash
# install-android.sh USER: what Graftdeck's android engine needs from the system, as root on Debian or Ubuntu:
# Cuttlefish (cuttlefish-base, cuttlefish-user) from Google's apt repository for it, adb, and USER in the kvm,
# cvdnetwork and render groups. Nothing is done twice; nothing else is changed.
#
#   sudo bash install-android.sh "$USER"
#   sudo bash install-android.sh "$USER" --emulator
#
# --emulator installs the host libraries, pasta for loopback isolation and a Java runtime for sdkmanager, and grants KVM access. The SDK itself is
# installed by install.sh as the service user after licence consent.
#
# The repository's key is trusted for that repository only (signed-by), not for every apt source. When cvd is already
# installed (from this script or by hand), the repository is left as it is. A running session keeps its old groups:
# restart it afterwards (on WSL `wsl --shutdown`, elsewhere log out, or `systemctl restart user@UID` for a service).
# GRAFTDECK_CUTTLEFISH_APT replaces the repository line's address (a mirror); GRAFTDECK_CUTTLEFISH_KEY its key's, and
# then GRAFTDECK_CUTTLEFISH_KEY_FPR (space-separated fingerprints) must name the keys it may hold.
set -euo pipefail
user=${1:-}
APT=${GRAFTDECK_CUTTLEFISH_APT:-https://us-apt.pkg.dev/projects/android-cuttlefish-artifacts}
DEFAULT_KEY=https://us-apt.pkg.dev/doc/repo-signing-key.gpg
KEY=${GRAFTDECK_CUTTLEFISH_KEY:-$DEFAULT_KEY}
# The key the repository is signed with: "Artifact Registry Repository Signer
# <artifact-registry-repository-signer@google.com>", created 2021-05-04. The fingerprint is pinned so that a different
# key served from that address (or a redirect) is refused instead of trusted; read from the key itself on 12 Dec 2026
# (the same file at 02:30 and 04:20).
FPR=${GRAFTDECK_CUTTLEFISH_KEY_FPR:-35BAA0B33E9EB396F59CA838C0BA5CE6DC6315A3}
KEYRING=/etc/apt/keyrings/android-cuttlefish.asc
LIST=/etc/apt/sources.list.d/android-cuttlefish.list

say() { printf '==> %s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }
check_host() {
  [ "$(id -u)" = 0 ] || die "run it as root: sudo bash $0 USER ${2:-}"
  if ! [[ "$user" =~ ^[a-z_][a-z0-9_-]{0,31}$ ]] || ! id "$user" >/dev/null 2>&1; then die "name an existing user: sudo bash $0 USER"; fi
  command -v apt-get >/dev/null || die "apt-get is missing: the Android host packages are for Debian and Ubuntu"
  [ "$(uname -m)" = x86_64 ] || die "this Android image needs an x86-64 host (this one is $(uname -m))"
}

if [ "${2:-}" = --emulator ]; then
  check_host "$@"
  [ -c /dev/kvm ] || die "/dev/kvm is missing: turn on virtualization (or nested virtualization) for this machine"
  say "installing the Java runtime and Android Emulator host dependencies"
  export DEBIAN_FRONTEND=noninteractive
  apt-get -o Acquire::http::Timeout=60 -o Acquire::https::Timeout=60 update -qq
  java_package=openjdk-17-jre-headless
  if ! apt-cache show "$java_package" >/dev/null 2>&1; then java_package=openjdk-21-jre-headless; fi
  apt-get -o Acquire::http::Timeout=60 -o Acquire::https::Timeout=60 install -y -qq \
    ca-certificates curl unzip util-linux passt "$java_package" \
    libgl1 libnss3 libpulse0 libvulkan1 mesa-vulkan-drivers libx11-6 libx11-xcb1 libxkbcommon0
  groupadd -f kvm
  usermod -aG kvm "$user"
  if ! runuser -u "$user" -- sh -c 'test -r /dev/kvm && test -w /dev/kvm'; then
    chgrp kvm /dev/kvm
    chmod g+rw /dev/kvm
  fi
  say "/dev/kvm: $(stat -c '%G %a' /dev/kvm)"
  say "$user is in: $(id -nG "$user")"
  exit 0
fi

# check_key FILE: FILE holds at least one public key and only pinned ones
check_key() {
  local got f
  got=$(gpg --show-keys --with-colons "$1" 2>/dev/null | awk -F: '$1 == "pub" { p = 1 } $1 == "fpr" && p { print $10; p = 0 }' | sort -u | tr '\n' ' ')
  [ -n "$got" ] || { printf 'error: %s\n' "$KEY did not answer with a PGP key" >&2; return 1; }
  for f in $got; do
    case " $FPR " in *" $f "*) ;; *) printf 'error: %s\n' "$KEY holds a key that is not pinned ($f); expected: $FPR" >&2; return 1 ;; esac
  done
}
for u in "$APT" "$KEY"; do
  [[ "$u" =~ ^https://[A-Za-z0-9.-]+(:[0-9]+)?(/[A-Za-z0-9._~%+/-]*)?$ ]] || die "$u: one https:// address is needed (no spaces)"
done
if [ "$KEY" != "$DEFAULT_KEY" ] && [ -z "${GRAFTDECK_CUTTLEFISH_KEY_FPR:-}" ]; then
  die "GRAFTDECK_CUTTLEFISH_KEY needs GRAFTDECK_CUTTLEFISH_KEY_FPR: the fingerprints of the keys it may hold"
fi
# --check-key FILE: only the key check, as any user (the tests use it)
if [ "$user" = --check-key ]; then check_key "${2:?--check-key FILE}"; exit; fi
check_host "$@"

if ! command -v cvd >/dev/null 2>&1; then
  say "adding Cuttlefish's apt repository ($APT)"
  install -d -m 0755 /etc/apt/keyrings
  curl -q -fsSL --proto =https --proto-redir =https --connect-timeout 30 --max-time 120 -o "$KEYRING.part" "$KEY"
  command -v gpg >/dev/null || DEBIAN_FRONTEND=noninteractive apt-get install -y -qq gnupg >/dev/null
  check_key "$KEYRING.part" || { rm -f "$KEYRING.part"; exit 1; }
  chmod 0644 "$KEYRING.part" && mv -f "$KEYRING.part" "$KEYRING"
  printf 'deb [signed-by=%s] %s android-cuttlefish main\n' "$KEYRING" "$APT" > "$LIST"
  apt-get update -qq
fi
say "installing cuttlefish-base, cuttlefish-user and adb"
DEBIAN_FRONTEND=noninteractive apt-get install -y -qq cuttlefish-base cuttlefish-user adb >/dev/null
usermod -aG kvm,cvdnetwork,render "$user"
say "$(dpkg-query -W -f '${Package} ${Version}\n' cuttlefish-base cuttlefish-user adb | tr '\n' ' ')"
if [ -c /dev/kvm ]; then say "/dev/kvm: $(stat -c '%G %a' /dev/kvm)"; else say "warning: /dev/kvm is missing: turn on virtualization (or nested virtualization) for this machine"; fi
say "$user is in: $(id -nG "$user")"
