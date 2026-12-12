# Contributing to Graftdeck

Graftdeck is an open-source, self-hosted control panel and MCP server that runs iOS simulators (through the x86sim engine) and Android devices (through Cuttlefish) on Linux and Windows (WSL2).

## Prerequisites

- Go 1.27 (standard library only)
- Node.js 22 or newer
- `bash`, `curl`, `python3`, and `shellcheck`

## Building

Build the main binary from the repository root:

```sh
go build ./cmd/graftdeck
```

## Checks

Every change must pass all of the following checks before it is merged:

```sh
gofmt -l .
go vet ./...
go test ./...
for f in internal/panel/web/js/*.js; do node --check "$f"; done
node --test internal/panel/web_test.cjs internal/panel/web_ui.test.js
shellcheck scripts/*.sh
```

Notes:

- `gofmt -l .` must print nothing.
- Some tests in `go test ./...` start loopback HTTP servers and run bash scripts. They require `bash`, `curl`, `python3`, and `shellcheck` in `PATH`.
- Run `node --check` on each file in `internal/panel/web/js/*.js`, because `node --check` only checks one file per command.

## Rules

- **Go standard library only**: Do not add external Go module dependencies. The module path is `graftdeck` and the main package is `./cmd/graftdeck`.
- **Tests with every behaviour change**: Add or update unit, integration, or UI tests for every change in behaviour.
- **No hard-coded user settings**: Do not hard-code values that a user may need to change. Add settings to `internal/config` with a default value and document them in `config/graftdeck.example.json`.
- **Plain JavaScript under CSP**: The web UI is plain JavaScript served under a content security policy. Do not add inline `<script>` blocks, inline event handlers (such as `onclick`), or JavaScript build steps.
- **Third-party software**: Graftdeck ships no Apple software. Users bring their own Xcode, and Apple's terms allow its SDKs and simulators only on Apple-branded computers (see "Apple's software and terms" in `README.md`). Android images used are AOSP builds. Do not commit proprietary files, SDKs, or secrets.

## Commit Messages

- Write a short, imperative subject line in plain English (for example, `Add timeout setting for simulator boot`).
- Keep the subject line concise (around 72 characters or fewer).
- Add a blank line and a short body when the reason for the change is not obvious from the subject.
- Keep each commit focused on one change.

## Reporting Bugs

Open a GitHub issue using the bug report form. Include:

- Graftdeck version
- Host OS and engine (`x86sim`, `xnulinux`, or `android`)
- What happened and how to reproduce it
- What you expected
- Logs from `graftdeck doctor` and the panel

Remove any tokens, passwords, private keys, or other secrets from logs before posting.

Do not report security vulnerabilities in public issues. Follow `SECURITY.md` and use GitHub's "Report a vulnerability" form instead.

## Licence

The licence for Graftdeck is to be decided.
