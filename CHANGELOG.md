# Changelog

All notable changes to Graftdeck are listed here. The format follows [Keep a Changelog](https://keepachangelog.com),
and versions follow [Semantic Versioning](https://semver.org). Each release on GitHub also lists every merged pull
request. [docs/RELEASING.md](docs/RELEASING.md) explains how this file is used. Each version opens with a
`Headline:` line, which becomes the release's title, and a short summary.

## [Unreleased]

Headline: First public release candidate: ready device pools, MCP for agents, guided engines

The first public release candidate. iPhone and Android devices open in about a second from ready pools, agents drive
them over MCP with the screen as text, teams share them from the panel, and engines are added, switched and removed
with guidance. Graftdeck is experimental: settings, the panel API and the MCP tools may still change before 1.0.

### Added

- **Ready device pools.** iOS (x86sim) and Android (Cuttlefish) keep booted devices waiting; a session is ready in
  0.3–0.9 s instead of a 40–220 s boot (Windows 11, Ryzen 9 5900X, WSL2).
- **MCP for agents.** Claude Code, Codex and any Streamable HTTP client open devices, read the screen as text, tap
  elements by reference, build, run and test, with OAuth sign-in or an expiring token.
- **The panel.** Live devices with touch and keyboard, apps, agents, teams with organizations and roles, Platforms
  for Xcode and runtimes, and Engines with a guided **Add engine**, an Android engine switch and engine removal.
- **Faster runs.** Source builds reuse work between sessions (HelloWorld 1.0–1.8 s incremental) and **Run again**
  skips an unchanged install.
- **Tests in CI.** XCTest and Android instrumentation tests with JUnit XML, and a GitHub Action.
- **Saved x86sim device states**, and Android screen sizes (Phone, Tablet, Phone (Full HD), Foldable (open)) with the
  image's Android release shown in **New device**.
- **One-command installers** for Windows (WSL2) and Linux that size the pools from memory.
- **Google's Android Emulator** as an optional engine (tested with fake SDK tools only).

### Fixed

- **The same account can watch a device from two browsers.** Each browser sign-in gets its own live-screen links;
  before, opening the screen in one browser revoked the other's and both kept reconnecting.
- **MCP actions are checked before they act.** `session_record` and `device_power` accept only `start` and `stop`
  (a typo no longer stops a recording or a device), and `config_set` refuses a missing or empty text instead of
  emptying the configuration.

### Security

- **OAuth loopback callbacks** match a registered one only when they differ in the port.
- **Client metadata** is fetched from public addresses only; NAT64, 6to4, Teredo and other non-public IPv6 ranges are
  refused as well.
- **Go 1.27.5 or newer** for builds (GO-2026-7052 in net/http's HTTP/2).

[Unreleased]: https://github.com/graftdeck/graftdeck/commits/main
