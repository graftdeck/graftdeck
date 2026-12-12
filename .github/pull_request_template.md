<!-- Title: Conventional Commits, e.g. "fix(panel): keep the caret off read-only text" (see CONTRIBUTING.md). -->

## What changed

<!-- A short summary of the change. -->

## Why

<!-- The problem it solves. Link the issue: "Fixes #123". -->

## How it was tested

<!-- Which tests you added or changed. If you tried it on a real host: which engine and OS. -->

- [ ] `bash scripts/check.sh` passes
- [ ] Tests added or updated for every behaviour change

<!-- Changing code with no test? Keep the next line and give the reason, or the PR tests check fails. -->
<!-- Tests: none (the reason) -->

## Checklist

- [ ] One change per pull request; no unrelated edits
- [ ] No new Go module dependencies; no secrets, SDKs, images or logs with tokens
- [ ] New user-changeable values are settings in `internal/config` and `config/graftdeck.example.json`
- [ ] Panel changes use plain JavaScript (no inline scripts or event handlers) and include screenshots below
- [ ] README, `docs/` and `CHANGELOG.md` (`## [Unreleased]`) updated for anything users or agents will notice
- [ ] Breaking change? The title has `!` and the description says what users must do

## Screenshots

<!-- For panel changes; otherwise N/A. -->
