#!/usr/bin/env bash
# install-android.sh USER: what Graftdeck's android engine needs from the system, as root on Debian or Ubuntu:
# Cuttlefish (cuttlefish-base, cuttlefish-user) from Google's apt repository for it, adb, and USER in the kvm,
# cvdnetwork and render groups. Nothing is done twice; nothing else is changed.
#
#   sudo bash install-android.sh "$USER"
#
# The repository's key is trusted for that repository only (signed-by), not for every apt source. When cvd is already
# installed (from this script or by hand), the repository is left as it is. A running session keeps its old groups:
# restart it afterwards (on WSL `wsl --shutdown`, elsewhere log out, or `systemctl restart user@UID` for a service).
# GRAFTDECK_CUTTLEFISH_APT replaces the repository line's address (a mirror); GRAFTDECK_CUTTLEFISH_KEY its key's.
set -euo pipefail
user=${1:-}
APT=${GRAFTDECK_CUTTLEFISH_APT:-https://us-apt.pkg.dev/projects/android-cuttlefish-artifacts}
KEY=${GRAFTDECK_CUTTLEFISH_KEY:-https://us-apt.pkg.dev/doc/repo-signing-key.gpg}
KEYRING=/etc/apt/keyrings/android-cuttlefish.asc
LIST=/etc/apt/sources.list.d/android-cuttlefish.list

say() { printf '==> %s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }
[ "$(id -u)" = 0 ] || die "run it as root: sudo bash $0 USER"
if ! [[ "$user" =~ ^[a-z_][a-z0-9_-]{0,31}$ ]] || ! id "$user" >/dev/null 2>&1; then die "name an existing user: sudo bash $0 USER"; fi
command -v apt-get >/dev/null || die "apt-get is missing: Cuttlefish's packages are for Debian and Ubuntu"
[ "$(uname -m)" = x86_64 ] || die "Cuttlefish's x86_64 phone needs an x86-64 host (this one is $(uname -m))"
for u in "$APT" "$KEY"; do case "$u" in https://*) ;; *) die "$u: an https:// address is needed" ;; esac; done

if ! command -v cvd >/dev/null 2>&1; then
  say "adding Cuttlefish's apt repository ($APT)"
  install -d -m 0755 /etc/apt/keyrings
  curl -q -fsSL --proto =https --proto-redir =https --connect-timeout 30 --max-time 120 -o "$KEYRING.part" "$KEY"
  grep -q 'BEGIN PGP PUBLIC KEY BLOCK' "$KEYRING.part" || { rm -f "$KEYRING.part"; die "$KEY did not answer with a PGP key"; }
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
