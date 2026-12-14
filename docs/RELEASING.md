# Releasing Graftdeck

Maintainers release from `main` by pushing a version tag. The release workflow checks the tagged commit, builds every
file and publishes the GitHub release; installers and `graftdeck update` read from there.

## Versions

Graftdeck uses [Semantic Versioning](https://semver.org): `vMAJOR.MINOR.PATCH`.

- **PATCH** (`v0.9.1`): fixes only; nothing users rely on changes.
- **MINOR** (`v0.10.0`): new features; existing settings, API, MCP tools and stored data keep working.
- **MAJOR** (`v1.0.0`, later `v2.0.0`): breaking changes. Before 1.0 a MINOR may break; the notes say how to move on.
- **Pre-release** (`v0.10.0-rc.1`): a release candidate for testing. GitHub marks it as a pre-release, `install.sh`
  and `install.ps1` without `--version` skip it. Without a changelog section of its own, its notes are the
  `## [Unreleased]` section it is a candidate for.

What counts as breaking: a removed or renamed setting, API field, MCP tool or tool argument; a changed default that
changes what existing installations do; stored data a downgrade or upgrade cannot read. Pull requests with such
changes have `!` in their title and get the `breaking-change` label.

## Between releases

- Every pull request is squashed onto `main` with its Conventional Commits title, so `main` reads as a change list.
- A pull request that users or agents will notice adds a line under `## [Unreleased]` in [CHANGELOG.md](../CHANGELOG.md)
  (Added, Changed, Fixed, Removed, Security). Internal changes need none.
- The PR title workflow labels each pull request by type; GitHub sorts the release's list of pull requests by these
  labels ([.github/release.yml](../.github/release.yml)). `skip-changelog` leaves one out.

## Making a release

1. **Pick the version** from what is under `## [Unreleased]` (breaking, features, or fixes only).
2. **Check `main`:** the latest CI and Security runs on `main` are green, and on a real host the changes work as the
   notes say (at least one iOS and one Android session).
3. **Prepare the changelog** in a pull request titled `chore(release): vX.Y.Z`: rename `## [Unreleased]` to
   `## [X.Y.Z] - YYYY-MM-DD`, add a new empty `## [Unreleased]` above it, and update the version links at the bottom.
   Merge it.
4. **Tag the merged commit** on `main` and push the tag:

   ```sh
   git switch main && git pull --ff-only
   git tag -a vX.Y.Z -m "Graftdeck vX.Y.Z"
   git push origin vX.Y.Z
   ```

5. **The release workflow** (`.github/workflows/release.yml`) then:
   - refuses a tag that is not `vMAJOR.MINOR.PATCH[-pre]` or not on `main`;
   - runs every check (`scripts/check.sh`);
   - takes the notes from the version's CHANGELOG section (`scripts/release-notes.sh`; a stable tag without one fails);
   - stops at once if the `GRAFTDECK_RELEASE_SIGNING_KEY` secret is missing: releases are never published unsigned;
   - builds with `scripts/release.sh`: `graftdeck-linux-amd64`, `-linux-arm64`, `-darwin-arm64`, `-darwin-amd64`,
     each with a `.sha256`, `SHA256SUMS` (VERSION included), `VERSION`, and the installers with this repository as
     their default source and the release key; then signs `SHA256SUMS` with the secret into `SHA256SUMS.sig` and checks
     the signature against `internal/release/release.pub` (a different key fails the release);
   - on a public repository, records signed build provenance for every file
     (`gh attestation verify graftdeck-linux-amd64 --repo graftdeck/graftdeck`);
   - publishes the GitHub release with those files, the CHANGELOG section and GitHub's list of merged pull requests.
6. **Check the release:** install it on a clean host with the one-line installer from
   [docs/INSTALL.md](INSTALL.md), and run `graftdeck update --check` on an existing one.
7. **Announce** it in Discussions (Announcements) with the highlights and any breaking change.

## The release key

`SHA256SUMS.sig` is made with the ed25519 key in the `GRAFTDECK_RELEASE_SIGNING_KEY` Actions secret; its public half is
`internal/release/release.pub`, which the binary embeds and `scripts/release.sh` writes into the installers. Keep an
offline encrypted copy of the private key. To make or replace it:

    ssh-keygen -t ed25519 -N '' -C 'Graftdeck release key' -f graftdeck-release
    cp graftdeck-release.pub internal/release/release.pub        # commit through a pull request
    gh secret set GRAFTDECK_RELEASE_SIGNING_KEY --repo graftdeck/graftdeck < graftdeck-release

A new key is a breaking change for existing installations: their `graftdeck update` trusts only the old key, so they
reinstall with the new release's installer. Update the fingerprint in SECURITY.md.

## Fixing a release

- **A bad release:** fix forward with a PATCH release. If the release is unusable, mark it as a pre-release on GitHub
  so installers skip it, and say so in Discussions. Do not delete or move a published tag.
- **Users on a bad version** run `graftdeck update --rollback` to go back to the binary they had before.
- **A security fix:** prepare it in a private security advisory and its private fork, release it as a PATCH, then
  publish the advisory ([SECURITY.md](../SECURITY.md)).
