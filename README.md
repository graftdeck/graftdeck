<div align="center">

# Graftdeck

### iOS development for people and AI agents without a Mac.

One control panel and one MCP server over the open-source engines that run Apple's simulator and tools on Linux.
Install it with one command on a server or a PC, open a session, and build, run, watch, touch and test your iOS app,
by hand or through an AI agent, from any browser.

[Quick start](#quick-start) · [The panel](#the-panel) · [For AI agents](#for-ai-agents) · [Backends](#backends) ·
[How it works](#how-it-works) · [Documentation](#documentation)

<img src="docs/screens/02-live.png" alt="Graftdeck's panel showing a session's live iPhone 17 Pro screen (iOS 27.2) with the app built in it, its hardware buttons, and the session's actions: build and run, screenshot, record, close" width="100%">

</div>

## What is Graftdeck?

Apple ships Xcode and its device simulators for Macs only. Two open-source projects run them elsewhere:
[x86sim](https://github.com/x86sim/x86sim) runs Apple's own iOS simulator on x86-64 Linux, and
[xnulinux](#backends) runs real macOS and Xcode inside an ARM64 Linux kernel. Each is powerful on its own, and each
is a different world to install, drive and watch.

**Graftdeck puts one product on top of them.** A session gives you (or your agent) a fresh simulator on whichever engine
the machine runs, your project copied in, and a build that installs and launches the app. Everything that happens in
the session, every build, tap and log line, and who did it, is recorded, visible live in the panel, and kept after the
session closes.

- **No Mac.** Graftdeck runs on Linux (and on Windows through WSL2). The engines run Apple's real simulator runtimes.
- **One panel for everything.** Sessions with a live, touchable screen, every engine's simulators and hosted macOS,
  the agents and what they did, Xcode versions and runtimes, logs, and the configuration.
- **Built for agents.** An MCP server with the whole loop (open, build, run, read the screen, tap, read logs, close),
  scoped tokens per agent, and a timeline of every call. A person can watch the agent's device and take over.
- **One command to install.** A user service, a configuration that matches the machine, and a health check.
- **Not tied to one platform.** Engines plug in behind one backend interface. Apple platforms today; another platform
  (Android) can join the same panel, sessions and MCP tools.
- **Open source.** Ships nothing of Apple's and asks for no Apple account.

> Status: a local project, not published yet.

## Quick start

```bash
# Linux (x86-64 or arm64) or macOS: installs the binary, writes a config, starts a user service
bash scripts/install.sh --from graftdeck-linux-amd64

# Windows 10/11: sets up WSL2 (Ubuntu) with systemd, then runs the same installer inside it
powershell -ExecutionPolicy Bypass -File scripts\install.ps1 -From C:\path\graftdeck-linux-amd64
```

The installer prints the panel's address (`http://127.0.0.1:7390/?t=<token>`). Open it, then:

1. **Backends**: each engine's host check, with the command that fixes every warning.
2. **Sessions › New**: pick an engine, a device and a project folder; the device boots and the app runs.
3. **Agents › Agent tokens**: give each agent its own token and connect it (`docs/AGENTS.md`).

From a terminal the same loop is:

```bash
id=$(graftdeck up -device "iPhone 17 Pro" -project ~/code/MyApp)   # a fresh simulator with the project
graftdeck run $id                                                  # sync, build, install, launch
graftdeck screenshot $id                                           # PNG of the screen
graftdeck live $id                                                 # a browser link to the live screen
graftdeck down $id                                                 # release the simulator, archive the session
```

## The panel

The panel is the control room of one installation: one page, served by Graftdeck itself on `127.0.0.1`, protected by a
token, built to stay open on a second screen while agents and people work.

### Sessions: the live device, its apps and everything that happened

<img src="docs/screens/03-timeline.png" alt="A session's timeline: project synced, build started and done in 10.8 s, the app install skipped because the build did not change, the app launched in 5.2 s, each step with who did it" width="100%">

- **Live screen** with touch, keyboard, paste and the hardware buttons, inside the panel (x86sim's device view,
  relayed). The agent and the person see and use the same device.
- **Build & run**, **Screenshot**, **Record** (MP4) and **Close** for the session.
- **Timeline**: every step of the session, oldest to newest, with who did it (`human:panel`, `agent:<name>`,
  `system:device-check`), how long it took and whether it failed. Agents' device tool calls (tap, type, snapshot…)
  appear with their arguments.
- **Apps**: installed apps, with launch, stop, uninstall and their log. **Logs**: build logs and the app's own log
  (os_log and the crash report of its last run), live. **Media**: screenshots and recordings.

<table>
<tr>
<td width="50%"><img src="docs/screens/04-apps.png" alt="The Apps tab: the app built in this session with launch, stop, uninstall and log buttons"></td>
<td width="50%"><img src="docs/screens/05-media.png" alt="The Media tab: a screen recording and screenshots of the session"></td>
</tr>
</table>

### Simulators, agents, Xcode

<table>
<tr>
<td width="50%"><img src="docs/screens/06-simulators.png" alt="Every engine's simulators with state, CPU, memory, uptime and the session that owns each"><br><b>Simulators</b>: every engine's devices, which session owns each, start and stop.</td>
<td width="50%"><img src="docs/screens/07-agents.png" alt="The Agents page: how to connect an agent over MCP and the list of tools"><br><b>Agents</b>: connection commands, agent tokens, the tools, the agents' latest calls.</td>
</tr>
<tr>
<td width="50%"><img src="docs/screens/08-xcode.png" alt="Xcode, SDK, runtimes and setup checks of each engine"><br><b>Xcode</b>: each engine's Xcode or SDK, its runtimes and setup checks with the fix for each.</td>
<td width="50%"><img src="docs/screens/11-logs.png" alt="Graftdeck's own log, filtered and followed live"><br><b>Logs</b>: Graftdeck's own log, every component, filtered and followed live.</td>
</tr>
</table>

### Backends: the engines themselves, including a real macOS

<table>
<tr>
<td width="50%"><img src="docs/screens/09-backend-x86sim.png" alt="The x86sim page: host check, version, pre-translation, access links, limits, pools, security notes and x86sim's own panel"></td>
<td width="50%"><img src="docs/screens/10-backend-xnulinux.png" alt="The xnulinux page: the hosted macOS's screen, its version, the Linux host, the module's parameters and its configuration"></td>
</tr>
</table>

- **x86sim**: its host check (CPU, kernel, memory, disk, GPU, Darling, runtimes) with the fix for each warning, its
  version and pre-translation state, its access links (revocable), limits, pools, and **x86sim's own panel** embedded.
- **xnulinux**: the hosted **macOS's screen**, its version, Xcode and memory, the Linux host, the module and its
  configuration.
- **Settings**: the configuration file with every effective value and default; saving validates it first (unknown keys
  and bad values are refused), keeps a backup, and can restart graftdeck.

## For AI agents

Graftdeck's MCP server gives an agent the whole loop in one connection, on its own device, recorded.

```bash
# an agent on the Graftdeck machine
claude mcp add graftdeck -- graftdeck mcp
# an agent anywhere that reaches the panel, with its own token (Agents › Agent tokens)
claude mcp add --transport http graftdeck http://<panel>/mcp --header "Authorization: Bearer <agent token>"
```

```
session_open {project: "MyApp"}   → {"session": "…", "state": "preparing"}
session_wait {session}            → ready
session_run  {session}            → {"running": "com.me.MyApp", "build_ms": 14346}   (the build log's end on failure)
device_snapshot {session}         → the screen as elements: @e3 text "Edited by an agent" (201,451)
device_tap {session, target: "@e3"}
session_app_log {session, bundle_id}
session_close {session}
```

- **About 100 tools.** Graftdeck's own (sessions, builds, screenshots, apps, logs, recordings, devices, Xcode, logs,
  configuration) plus the engine's device tools (x86sim: snapshot, tap, type, swipe, scroll, wait_for, expect, batch,
  web and accessibility inspectors, debugger, XCTest…), each bound to the agent's session: Graftdeck fills in the device,
  so an agent never holds the engine's keys and stays on its own device.
- **Scoped tokens.** `agent`: only the sessions it opened. `team`: every session. `admin`: also configuration, restart
  and devices outside sessions. Each token has a label (its name in every timeline), an expiry and a revoke button.
- **A person in the loop.** `session_live_link` gives a browser link to the agent's device; the panel shows its
  timeline as it happens.
- **Fast iterations.** A build that produced the same app as the last install is relaunched without installing again.

Details: [docs/AGENTS.md](docs/AGENTS.md).

## Backends

| | x86sim | xnulinux |
|---|---|---|
| What runs | Apple's iOS, iPadOS, tvOS, watchOS, visionOS simulators on Darling, translated to x86-64 | real macOS 27 with real Xcode 27 and its Simulator, as a module of the Linux kernel |
| Host | x86-64 Linux (bare metal, a VM, WSL2); ARM64 Linux through FEX-Emu (lab) | ARM64 Linux with pointer authentication, 4K pages, kernel at EL1 (DGX Spark, an Apple Silicon Mac's Linux VM) |
| Build | Xcode-compatible (Swift Build, the Xcode SDK) | `xcodebuild` |
| In the panel | live screen with touch, device tools for agents, app logs, recordings, agent audit | macOS screen, apps, app logs, Xcode and runtimes |

One installation can run both (`backend.enabled`); a session picks one.

## How it works

```
browser ──► panel :7390 ── JSON API · page · /mcp (agents)
            relay :7391 ──► the engine's own device UI (live screen, touch, keys)
agent ────► /mcp  or  `graftdeck mcp` (stdio)
                 │
          graftdeck (one Go binary, standard library only)
          ├─ sessions   any enabled engine · a deadline per step · one operation per session · device health
          ├─ panel      pages, background jobs, agent tokens
          ├─ mcp        graftdeck's tools + the engine's device tools, bound to a session, scoped per token
          ├─ relay      the engine's device UI inside the panel (framing allowed for the panel only)
          └─ backends   x86sim (its CLI, its server's API and MCP) · xnulinux (ssh to macOS and to its Linux host)
state: ~/.graftdeck/{graftdeck.json, sessions/<id>/{session.json, events.jsonl, logs, screenshots, recordings}, logs/}
```

A session's story is its `events.jsonl`: JSON lines with fixed fields (`ts level msg component session_id actor event
duration_ms err`), kept after the session closes. Design: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

## Measured

On the lab machine (x86sim under FEX-Emu in an ARM64 VM on an Apple Silicon Mac, HelloWorld), 11 Dec 2026:

| Step | Time |
|---|---|
| Fresh simulator ready (cold) | 362–470 s |
| Build after a one-line edit | 8.8–14.3 s |
| Install a new build / first launch of it | 29.6–38.7 s / 16.5–22.5 s |
| A run whose build did not change (install skipped) | 17 s in all (launch 5.2 s) |
| A stopped simulator noticed (session marked lost) | 12.6 s |

FEX translation and the VM cost most of this; on a native x86-64 Linux host the same engine boots in about half a
minute (x86sim's and simbox's own figures, not measured here). Methods and raw logs: `notes/LOOP-TIMING.md`,
`notes/RESULTS.md` in the lab.

## Requirements

- **x86sim host:** x86-64 Linux, glibc 2.39+, kernel 6.11+ recommended, 16 GB RAM (a session peaks near 14 GB, about
  6 GB idle), ~45 GB free while a runtime unpacks and ~27 GB per runtime. A GPU with Vulkan is optional. `ffmpeg` for
  recordings.
- **xnulinux host:** ARM64 Linux with pointer authentication, 4K pages and EL1, at least 16 GB RAM (24 GB for macOS
  with a simulator and a build); the macOS system disk is made on a Mac (xnulinux's README).
- **Graftdeck:** any of those hosts, or macOS reaching them in VMs (the lab setup). Windows through WSL2 (not yet tested).

## Security

- The panel listens on `127.0.0.1` and needs its token (`~/.graftdeck/panel.token`, mode 0600). Actions from a browser
  must come from the panel's own page. From another machine, forward the port over SSH.
- Agents get their own tokens (only a SHA-256 is stored); an `agent` token reaches only the sessions it opened.
- The relay lets only the panel frame the engine's pages and keeps the engine's own token checks.
- A project an agent names must be inside the projects folder.
- No tool takes an Apple ID, a password or signing keys.

## What doesn't work yet

- **Windows** (WSL2) and a **native x86-64 host** have not been run end to end yet.
- **xnulinux**: the macOS screen is watch-only in the panel (input goes through SSH or the engine's tools); a guest of
  4 CPUs / 7.9 GB runs out of memory with a simulator and a build.
- **MCP**: no progress notifications, cancellation or file uploads yet.
- **x86sim's own limits, pools and runtime downloads** are managed in its embedded panel, not rebuilt in Graftdeck's.
- Known engine issues found here are written up for their projects (recording encoder choice, the hub's boot
  watchdog, `serve status` under FEX).

## Documentation

| | |
|---|---|
| [docs/INSTALL.md](docs/INSTALL.md) | installing on Linux, Windows (WSL2) and macOS (lab), what each host needs |
| [docs/AGENTS.md](docs/AGENTS.md) | connecting agents, scopes, the loop, every tool |
| [docs/API.md](docs/API.md) | the panel's JSON API |
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) | the design, capabilities of the engines, what shaped it |
| [config/graftdeck.example.json](config/graftdeck.example.json) | every setting with its default |

## Commands

```
graftdeck serve                      panel, live-screen relay, MCP endpoint, housekeeping
graftdeck mcp                        MCP server on stdio for a local agent
graftdeck doctor | backends | devices | xcodes | config | version
graftdeck up [-backend B] [-device NAME] [-project DIR] [-actor kind:name]
graftdeck run | screenshot | apps | live | timeline | down  SESSION
graftdeck app SESSION launch|terminate|uninstall BUNDLEID
graftdeck logs SESSION BUNDLEID [-follow]
graftdeck record SESSION start|stop
```

Settings live in one JSON file (`$GRAFTDECK_CONFIG`, default `~/.graftdeck/graftdeck.json`) on top of built-in defaults; any
key can be overridden by `GRAFTDECK_<SECTION>_<KEY>`.

## Building from source

```bash
go build ./cmd/graftdeck                                    # Go 1.27, standard library only
GOOS=linux GOARCH=amd64 go build -o graftdeck-linux-amd64 ./cmd/graftdeck
go test -race ./...                                      # fake engines cover sessions, the panel, MCP scopes, the relay
```

## License and credits

Licence: to be decided before the first release.

Graftdeck drives, and depends on the work of: [x86sim](https://github.com/x86sim/x86sim) (GPL-3.0-or-later, run as a
separate program), xnulinux, [FEX-Emu](https://github.com/FEX-Emu/FEX) (the lab's ARM64 path),
[Darling](https://github.com/darlinghq/darling) and [Lima](https://github.com/lima-vm/lima) (the lab's VMs).

Graftdeck ships no Apple software. Users bring their own `Xcode_*.xip`; simulator runtimes come from Apple's servers.
Running Apple's SDK, simulator runtimes or macOS on hardware that is not Apple's is outside Apple's licence terms; that
is the user's decision. Apple, Mac, macOS, iOS and Xcode are trademarks of Apple Inc.; Graftdeck is not affiliated with
Apple.
