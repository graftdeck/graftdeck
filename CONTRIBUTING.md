# Contributing to Graftdeck

Thank you for helping. Graftdeck is a self-hosted control panel and MCP server for iOS simulators (x86sim) and Android
devices (Cuttlefish or Google's Android Emulator) on Linux and Windows (WSL2). This guide covers what every
contribution needs and how it gets merged.

By taking part you agree to the [Code of Conduct](CODE_OF_CONDUCT.md). Report security problems privately as
[SECURITY.md](SECURITY.md) explains, never in an issue or pull request.

## Before you start

- **Small fixes** (a typo, a clear bug with an obvious fix): open a pull request directly.
- **Anything larger** (a feature, a new setting, a change to the MCP tools, a new engine): open an issue or a
  discussion first and wait for a maintainer to agree on the approach. This saves you work that might not be merged.
- Look for issues labelled `good first issue` or `help wanted` if you want a place to start.
- Questions go to [Discussions](https://github.com/graftdeck/graftdeck/discussions), not issues ([SUPPORT.md](SUPPORT.md)).

## Set up

You need Go 1.27.5 or newer (`go.mod` names the toolchain), Node.js 22 or newer, `bash`, `curl`, `python3` and `shellcheck`;
`actionlint` is optional (it checks the GitHub workflows).

```sh
git clone https://github.com/<you>/graftdeck.git
cd graftdeck
go build ./cmd/graftdeck
bash scripts/check.sh
```

The engines themselves (x86sim, Cuttlefish) are not needed for the checks: the tests use fake engines. To try a change
on real devices, install Graftdeck on a host as [docs/INSTALL.md](docs/INSTALL.md) describes.

## Make the change

1. Fork the repository and create a branch from `main` (for example `fix/panel-caret`).
2. Keep the pull request to one change. Split unrelated fixes into separate pull requests.
3. Follow the project rules:
   - **Go standard library only.** Do not add Go module dependencies. The module is `github.com/graftdeck/graftdeck`.
   - **Tests with every behaviour change.** Add or update the unit, integration or UI test that proves the change, in
     the same pull request. Tests assert real behaviour and fail when it breaks. The **PR tests** check fails when a
     pull request changes code (Go, panel JavaScript, scripts) but no test; when no test can show the change (a log
     message, a visual-only tweak), add the line `Tests: none (the reason)` to the description, and a maintainer may
     agree with the `no-tests-needed` label.
   - **Coverage does not go down.** CI fails when Go statement coverage drops below the floor in
     `.github/coverage-floor`. Maintainers raise the floor as coverage grows.
   - **No hard-coded user settings.** A value a user may need to change becomes a setting in `internal/config` with a
     default, and is listed in `config/graftdeck.example.json`.
   - **Plain JavaScript under CSP.** The panel is plain JavaScript under a content security policy: no inline
     `<script>`, no inline event handlers such as `onclick`, no build step.
   - **Security first.** Treat everything a device, an uploaded app, a Git repository or an agent sends as untrusted.
     Keep organization boundaries intact: one organization never reaches another's sessions, apps or saved states.
   - **No third-party secrets or software.** Do not commit SDKs, Xcode parts, device images, tokens, keys or logs with
     secrets. Graftdeck ships no Apple software; users bring their own Xcode.
   - **Documentation.** Update `README.md`, `docs/` and the example configuration when behaviour, settings, API or MCP
     tools change. The guides live only in `docs/guide/`: the panel's **Docs** page embeds them and the
     [guide site](https://graftdeck.github.io/graftdeck/) is rebuilt from them on every push to `main`, so edit them
     there and nowhere else; a new guide also needs its line in `docs/guide/README.md`. The site's front page
     (`site/site.js`) repeats the README's tagline, install commands and highlights: change them together (a test
     checks the tagline and the commands). Add a line under `## [Unreleased]` in [CHANGELOG.md](CHANGELOG.md) for
     anything users or agents will notice.
4. Run every check before you push:

   ```sh
   bash scripts/check.sh
   ```

   It runs `gofmt`, `go vet`, the Go tests with the coverage floor, the panel JavaScript checks and tests, `shellcheck`,
   the builds for every release target and, if installed, `actionlint` — the same checks CI runs.

## Open the pull request

- **Title:** [Conventional Commits](https://www.conventionalcommits.org): `type(scope): summary`, in the imperative.
  Types: `feat`, `fix`, `perf`, `docs`, `test`, `refactor`, `build`, `ci`, `chore`, `revert`. Add `!` before the colon
  for a breaking change (`feat(mcp)!: rename the pool option`). Scopes are free, usually the area: `panel`, `ios`,
  `android`, `mcp`, `installer`, `docs`. The title becomes the commit on `main` and a line in the release notes, and
  sets the pull request's type label. A check fails until the title fits.
- **Description:** fill in the template: what changed, why, how you tested it (the checks, and on which host if you
  tried real devices), and screenshots for panel changes.
- **AI-assisted work is welcome.** You are responsible for it like any other code: read it, test it, and be ready to
  explain it. Say in the description when an agent wrote a large part.
- Mark the pull request as a draft while it is not ready for review.

## What happens next

- **CI** runs every check on the pull request and posts a summary comment (tests passed and failed, coverage). On a
  first-time contributor's pull request a maintainer approves the run first.
- **Labels** are added from the title (type) and the changed files (area).
- **PR tests** checks that code changes come with tests (see "Make the change").
- **Review:** a maintainer reviews within a few days. One approving review from a code owner, green checks and
  resolved conversations are required to merge. Push follow-up commits to the same branch; do not force-push after a
  review has started unless asked.
- **Merge:** maintainers merge with **squash**, so `main` has one commit per pull request with the pull request's
  title. Your branch is deleted after the merge.

## Releases

Maintainers release from `main` with a version tag; [docs/RELEASING.md](docs/RELEASING.md) describes versions, the
changelog and the release steps.

## Licence of contributions

Graftdeck is licensed under the [Apache License 2.0](LICENSE). Unless you state otherwise, anything you submit for
inclusion is licensed under the same terms, as section 5 of the licence says. There is no separate contributor
agreement. Only submit work you have the right to submit.

## Maintainers

- Okan Yücel (@yucelokan) — project lead

Maintainers decide on the direction, review and merge pull requests, triage issues and publish releases. Decisions
are made in the open on issues, pull requests and discussions.
