#!/usr/bin/env bash
# pr-tests.sh: a pull request that changes code changes tests too. Reads the pull request's changed paths (added or
# modified, one per line) on stdin; BODY is its description and LABELS its labels (comma-separated).
#
# It passes when no code changed (documentation, workflows, images), when a test changed with the code, when the
# description has a line `Tests: none (the reason)`, or when a maintainer added the label no-tests-needed.
set -euo pipefail
code=() tests=()
while IFS= read -r f; do
  case $f in
    *_test.go | *.test.js | *_test.cjs | */testdata/*) tests+=("$f") ;;
    *.go | internal/panel/web/js/*.js | internal/*/viewer/*.js | internal/backend/android_viewer/*.js | scripts/*.sh | scripts/*.py | scripts/*.ps1)
      code+=("$f") ;;
  esac
done
if [ ${#code[@]} -eq 0 ]; then
  echo "No code changed: no tests needed."
  exit 0
fi
if [ ${#tests[@]} -gt 0 ]; then
  echo "Code and tests changed together: ${#code[@]} code file(s), ${#tests[@]} test file(s)."
  exit 0
fi
reason=$(printf '%s\n' "${BODY:-}" | tr -d '\r' | sed -n 's/^[[:space:]]*Tests:[[:space:]]*none[[:space:]]*(\(.\{3,\}\))[[:space:]]*$/\1/p' | head -n 1)
if [ -n "$reason" ]; then
  echo "No test changed; the description says why: $reason"
  exit 0
fi
case ",${LABELS:-}," in
  *,no-tests-needed,*)
    echo "No test changed; a maintainer marked the pull request no-tests-needed."
    exit 0
    ;;
esac
{
  echo "This pull request changes code but no test:"
  printf '  %s\n' "${code[@]}"
  echo "Add or update the test that proves the change (CONTRIBUTING.md, \"Tests with every behaviour change\")."
  echo "If no test can show it (for example a log message or a visual-only change), add this line to the description:"
  echo "  Tests: none (the reason)"
} >&2
exit 1
