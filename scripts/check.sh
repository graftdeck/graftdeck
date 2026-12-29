#!/usr/bin/env bash
# check.sh: every check that CI runs on a pull request, in one command. Run it before you push:
#
#   bash scripts/check.sh
#
# It needs Go (the version in go.mod), Node.js 22 or newer, python3, curl and shellcheck. GO_TEST_FLAGS adds flags
# to `go test` (for example GO_TEST_FLAGS=-race, which needs a C compiler).
set -euo pipefail
cd "$(dirname "$0")/.."

step() { printf '\n== %s\n' "$1"; }

step "Go formatting (gofmt -l .)"
unformatted=$(gofmt -l .)
if [ -n "$unformatted" ]; then
  printf 'not formatted with gofmt:\n%s\n' "$unformatted" >&2
  exit 1
fi

step "go vet ./..."
go vet ./...

step "go test ./... (with coverage)"
cover=$(mktemp)
trap 'rm -f "$cover"' EXIT
# shellcheck disable=SC2086 # GO_TEST_FLAGS is a list of flags
go test ${GO_TEST_FLAGS:-} -coverprofile="$cover" ./...

step "Go coverage floor (.github/coverage-floor)"
python3 -I scripts/ci-summary.py --coverage-floor "$cover" .github/coverage-floor

step "Panel JavaScript syntax"
for f in internal/panel/web/js/*.js; do
  node --check "$f"
done

step "Panel JavaScript tests"
node --test --test-timeout=60000 internal/panel/web_test.cjs internal/panel/web_ui.test.js internal/panel/web_inspector.test.js internal/panel/web_nfc.test.js internal/panel/web_automation.test.js internal/panel/web_together.test.js internal/relay/viewer_test.cjs integrations/agent-device/test/*.test.ts

step "shellcheck scripts/*.sh"
shellcheck scripts/*.sh

step "Builds for every release target"
for target in linux/amd64 linux/arm64 darwin/arm64 darwin/amd64; do
  CGO_ENABLED=0 GOOS=${target%/*} GOARCH=${target#*/} go build -o /dev/null ./cmd/graftdeck
done

if command -v actionlint >/dev/null 2>&1; then
  step "actionlint (GitHub workflows)"
  actionlint
fi

printf '\nAll checks passed.\n'
