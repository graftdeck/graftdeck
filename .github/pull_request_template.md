## What Changed

<!-- Summarize the changes made in this pull request. -->

## Why

<!-- Explain why this change is needed and link any related issue (for example, Fixes #123). -->

## Checks Run

- [ ] `gofmt -l .` (prints nothing)
- [ ] `go vet ./...`
- [ ] `go test ./...`
- [ ] `for f in internal/panel/web/js/*.js; do node --check "$f"; done`
- [ ] `node --test internal/panel/web_test.cjs internal/panel/web_ui.test.js`
- [ ] `shellcheck scripts/*.sh`

## Review Checklist

- [ ] Tests added or updated for any behaviour change
- [ ] New user-configurable settings added to `internal/config` with defaults and to `config/graftdeck.example.json`
- [ ] Web UI changes use plain JavaScript with no inline scripts or inline event handlers

## Screenshots

<!-- Add screenshots for web UI changes, or write N/A. -->
