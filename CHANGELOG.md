# Changelog

All notable changes to Graftdeck are listed here. The format follows [Keep a Changelog](https://keepachangelog.com),
and versions follow [Semantic Versioning](https://semver.org). Each release on GitHub also lists every merged pull
request. [docs/RELEASING.md](docs/RELEASING.md) explains how this file is used.

## [Unreleased]

### Added

- Ready device pools for iOS (x86sim) and Android (Cuttlefish): a session opens in about a second instead of booting.
- The web panel: devices with live touch and keyboard, apps, agents, team and organization roles, Platforms, Engines
  with a guided **Add engine**, an Android engine switch and engine removal.
- The MCP server for agents (Claude Code, Codex and any Streamable HTTP client), with UI snapshots and taps by
  element reference on iOS and Android.
- Source builds and **Run again** that skips an unchanged install; XCTest and Android instrumentation tests with
  JUnit XML; a GitHub Action for CI.
- Saved x86sim device states.
- Android screen sizes (Phone, Tablet, Phone (Full HD), Foldable (open)) and the image's release in **New device**.
- One-command installers for Windows (WSL2) and Linux that size the pools from memory.
- Google's Android Emulator as an optional engine (tested with fake SDK tools only).

### Fixed

- MCP rejects invalid recording and power actions and config updates without text before changing the device or configuration.

### Security

- OAuth: a registered loopback callback matches a requested one only when they differ in the port.
- OAuth client metadata is fetched from public addresses only; NAT64, 6to4, Teredo and other non-public IPv6 ranges
  are refused as well.
- Builds use Go 1.27.5 or newer (GO-2026-7052 in net/http's HTTP/2).

[Unreleased]: https://github.com/graftdeck/graftdeck/commits/main
