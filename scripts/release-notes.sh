#!/usr/bin/env bash
# release-notes.sh [--title] VERSION [CHANGELOG]: the release notes, or with --title the release's title, from the
# CHANGELOG.md section of VERSION (without a leading v): the part between its "## [VERSION]" heading and the next
# "## [" heading or the version links at the end of the file. The section's `Headline:` line becomes the title
# ("v1.2.0 - the headline") and is left out of the notes. The release workflow puts the notes above GitHub's list of
# merged pull requests.
# A stable version must have a section. A pre-release (1.2.0-rc.1) without one takes the Unreleased section it is a
# candidate for, and prints nothing (its title: "Graftdeck v1.2.0-rc.1") when that is empty too.
set -euo pipefail
title=0
if [ "${1:-}" = --title ]; then title=1; shift; fi
V=${1:?usage: release-notes.sh [--title] VERSION [CHANGELOG]}
V=${V#v}
FILE=${2:-CHANGELOG.md}
case "$V" in *[!A-Za-z0-9._-]*|"") echo "bad version $V" >&2; exit 2 ;; esac
section() {
  awk -v v="$1" '
    index($0, "## [" v "]") == 1 { on = 1; next }
    on && (/^## \[/ || /^\[[^]]+\]: /) { exit }
    on { print }
  ' "$FILE" | sed -e '/./,$!d'
}
# A pattern, not ${text//[[:space:]]/}: macOS's bash 3.2 needs minutes for that on a long section.
has_text() { [[ $1 = *[![:space:]]* ]]; }
text=$(section "$V")
if ! has_text "$text"; then
  case "$V" in
    *-*) text=$(section Unreleased) ;;
    *) echo "CHANGELOG has no section for $V: add \"## [$V] - YYYY-MM-DD\" before tagging" >&2; exit 1 ;;
  esac
fi
headline=$(printf '%s\n' "$text" | sed -n 's/^Headline:[[:space:]]*//p' | head -n 1)
if [ "$title" = 1 ]; then
  if [ -n "$headline" ]; then printf 'v%s - %s\n' "$V" "$headline"; else printf 'Graftdeck v%s\n' "$V"; fi
  exit 0
fi
# GitHub keeps every line break in release notes, so a paragraph or a list item wrapped in CHANGELOG.md is joined
# back into one line; headings, blank lines and new list items start a new line.
unwrap() {
  awk '
    function flush() { if (buf != "") print buf; buf = "" }
    /^[[:space:]]*$/ { flush(); print ""; next }
    /^(#|- |\* |[0-9]+\. |> |\||```)/ { flush(); buf = $0; next }
    { sub(/^[[:space:]]+/, ""); buf = (buf == "" ? $0 : buf " " $0) }
    END { flush() }
  '
}
notes=$(printf '%s\n' "$text" | grep -v '^Headline:' | unwrap | sed -e '/./,$!d' || true)
if has_text "$notes"; then printf '%s\n' "$notes"; fi
