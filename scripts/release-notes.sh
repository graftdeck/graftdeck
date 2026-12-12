#!/usr/bin/env bash
# release-notes.sh VERSION [CHANGELOG]: prints the CHANGELOG.md section of VERSION (without a leading v), the part
# between its "## [VERSION]" heading and the next "## [" heading. The release workflow puts it above GitHub's list of
# merged pull requests. A stable version must have a section; a pre-release (1.2.0-rc.1) without one prints nothing.
set -euo pipefail
V=${1:?usage: release-notes.sh VERSION [CHANGELOG]}
V=${V#v}
FILE=${2:-CHANGELOG.md}
case "$V" in *[!A-Za-z0-9._-]*|"") echo "bad version $V" >&2; exit 2 ;; esac
notes=$(awk -v v="$V" '
  index($0, "## [" v "]") == 1 { on = 1; next }
  on && /^## \[/ { exit }
  on { print }
' "$FILE" | sed -e '/./,$!d')
if [ -z "${notes//[[:space:]]/}" ]; then
  case "$V" in
    *-*) exit 0 ;;
    *) echo "CHANGELOG has no section for $V: add \"## [$V] - YYYY-MM-DD\" before tagging" >&2; exit 1 ;;
  esac
fi
printf '%s\n' "$notes"
