#!/usr/bin/env bash
# pr-title.sh: checks a pull request title (in TITLE) against Conventional Commits and prints the labels it gets,
# one per line: the type's label, then breaking-change for a "!" title. Exits 1 with help on a bad title.
#   TITLE='feat(android): add screen sizes' scripts/pr-title.sh   ->  enhancement
set -euo pipefail
re='^(feat|fix|perf|docs|test|refactor|build|ci|chore|revert)(\([a-z0-9][a-z0-9-]*\))?(!)?: [^ ].{2,}$'
if ! [[ ${TITLE:-} =~ $re ]]; then
  {
    echo "Use a Conventional Commits title, for example:"
    echo "  feat(android): add screen sizes to New device"
    echo "  fix(panel): keep the caret off read-only text"
    echo "Types: feat, fix, perf, docs, test, refactor, build, ci, chore, revert. Add ! before the colon for a breaking change."
  } >&2
  exit 1
fi
case ${BASH_REMATCH[1]} in
  feat) echo enhancement ;;
  fix | revert) echo bug ;;
  perf) echo performance ;;
  docs) echo documentation ;;
  test) echo "test" ;;
  refactor) echo refactor ;;
  build | ci) echo ci ;;
  chore) echo chore ;;
esac
if [ -n "${BASH_REMATCH[3]}" ]; then echo breaking-change; fi
