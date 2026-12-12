#!/usr/bin/env bash
# release-notes.sh VERSION [CHANGELOG]: prints the CHANGELOG.md section of VERSION (without a leading v), the part
# between its "## [VERSION]" heading and the next "## [" heading. The release workflow puts it above GitHub's list of
# merged pull requests. A stable version must have a section; a pre-release (1.2.0-rc.1) without one prints the
# Unreleased section, or nothing when that is empty.
set -euo pipefail
V=${1:?usage: release-notes.sh VERSION [CHANGELOG]}
V=${V#v}
FILE=${2:-CHANGELOG.md}
case "$V" in *[!A-Za-z0-9._-]*|"") echo "bad version $V" >&2; exit 2 ;; esac
section() {
  awk -v v="$1" '
    index($0, "## [" v "]") == 1 { on = 1; next }
    on && /^## \[/ { exit }
    on { print }
  ' "$FILE" | sed -e '/./,$!d'
}
notes=$(section "$V")
if [ -z "${notes//[[:space:]]/}" ]; then
  case "$V" in
    *-*)
      # a release candidate without a section of its own: what is under Unreleased, which it is a candidate for
      notes=$(section Unreleased)
      if [ -n "${notes//[[:space:]]/}" ]; then
        printf 'Release candidate. Changes since the last release, from CHANGELOG.md:\n\n%s\n' "$notes"
      fi
      exit 0
      ;;
    *) echo "CHANGELOG has no section for $V: add \"## [$V] - YYYY-MM-DD\" before tagging" >&2; exit 1 ;;
  esac
fi
printf '%s\n' "$notes"
