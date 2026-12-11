<div align="center">

# Graftdeck

### iOS development for people and AI agents without a Mac.

One control panel and one MCP server over the open-source engines that run Apple's simulator and tools on Linux.
Install it on a server or a PC, invite your team, and build, run, watch, touch and test iOS apps, by hand or through
AI agents, from any browser.

[Quick start](#quick-start) · [The panel](#the-panel) · [Teams and access](#teams-and-access) ·
[For AI agents](#for-ai-agents) · [Engines](#engines) · [How it works](#how-it-works) · [Documentation](#documentation)

<img src="docs/screens/01-home.png" alt="Graftdeck's home page: Run an app and Open a simulator, a getting-started list, your sessions and the team's live sessions" width="100%">

</div>

## What is Graftdeck?

Apple ships Xcode and its device simulators for Macs only. Two open-source projects run them elsewhere:
[x86sim](https://github.com/x86sim/x86sim) runs Apple's own iOS simulator on x86-64 Linux, and
[xnulinux](#engines) runs real macOS and Xcode inside an ARM64 Linux kernel. Each is powerful on its own, and each
is a different world to install, drive and watch.

**Graftdeck puts one product on top of them.** Pick an app and a device, press Run: a fresh simulator starts on
whichever engine the machine runs, the app is built (or, if you sent a built app, installed as it is) and opens, and
you get its live screen. Everything that happens, every build, tap and log line, and who did it, is recorded.

- **No Mac.** Graftdeck runs on Linux (and on Windows through WSL2). The engines run Apple's real simulator runtimes.
- **For a team.** Accounts, organizations, roles (owner, admin, developer, viewer) and invitation links. Install it on
  a VPS or your desktop, open it to friends over NetBird, Tailscale or a reverse proxy, and hand out access.
- **Built for agents.** An MCP server with the whole loop. Claude Code, Codex, Gemini CLI or any MCP client connect with
  one command, or sign in through the browser (MCP authorization, OAuth 2.1). A person can watch the agent's device and
  take over.
- **Everything from the panel.** Run apps, upload builds, add Xcode versions, download simulator runtimes, open each
  engine's own console, manage members and tokens, read every log.
- **Easy to run.** One install command, `graftdeck update` with checksum and rollback, `graftdeck backup`.
- **Not tied to one platform.** Engines plug in behind one backend interface. Apple platforms today; another platform
  (Android) can join the same panel, sessions and MCP tools.
- **Open source.** Ships nothing of Apple's and asks for no Apple account.

> Status: a local project, not published yet.

## Quick start

```bash
# Linux (x86-64 or arm64) or macOS: installs the binary, writes a config, starts a user service
bash scripts/install.sh --from graftdeck-linux-amd64        # or --url BASE once releases are published

# Windows 10/11: sets up WSL2 (Ubuntu) with systemd, then runs the same installer inside it
powershell -ExecutionPolicy Bypass -File scripts\install.ps1 -From C:\path\graftdeck-linux-amd64
```

The installer prints the panel's address and a **setup code**. Open the address:

1. **Create the owner account** with the setup code (it is also in `~/.graftdeck/panel.token`). You name your team.
2. **Run an app**: upload a project (.zip), a built `.app` or `.ipa`, give a git repository, or pick a folder on the
   server; choose a device; press Run. The live screen opens when the simulator is up.
3. **Connect an AI agent** (AI agents page): one command for your client.
4. **Invite your team** (Team page): send a link; they choose their own password.

From a terminal on the machine the same loop is:

```bash
id=$(graftdeck up -device "iPhone 17 Pro" -project ~/code/MyApp)   # a fresh simulator with the project
graftdeck run $id                                                  # sync, build, install, launch
graftdeck screenshot $id                                           # PNG of the screen
graftdeck live $id                                                 # a browser link to the live screen
graftdeck down $id                                                 # release the simulator, archive the session
```

## The panel

<table>
<tr>
<td width="50%"><img src="docs/screens/02-run.png" alt="The Run an app dialog: upload, git repository or a folder on the server, device, iOS version and engine"><br><b>Run an app</b>: from an upload (resumable), a git repository or the server; a built app installs without a build.</td>
<td width="50%"><img src="docs/screens/03-session.png" alt="A session's live screen: HelloWorld running on an iPhone 17 Pro (iOS 27.2) in x86sim, with Build and run, Screenshot, Record and Close"><br><b>Sessions</b>: the live screen with touch and keys (here HelloWorld on x86sim), apps, timeline, logs, media.</td>
</tr>
</table>

- **Live screen** with touch, keyboard, paste and the hardware buttons (x86sim's device view, relayed). The agent and
  the person see and use the same device. Whoever may only watch gets a watch-only screen.
- **Timeline**: every step with who did it (a person, an agent token, this machine), how long it took and whether it
  failed; agents' device tool calls with their arguments. **Apps**, **Logs** (build logs, the app's own log and crash
  report, live), **Media** (screenshots, MP4 recordings).

### Xcode, runtimes and the engines

<table>
<tr>
<td width="50%"><img src="docs/screens/08-xcode.png" alt="The Xcode page: the Xcode each engine uses, the Xcode library with upload, link or server path, and simulator runtimes"><br><b>Xcode</b>: what each engine builds with; an Xcode library (upload an .xip, a link or a file on the machine) and "Install on engine"; an engine's own Apple Account download; simulator runtimes to download or delete.</td>
<td width="50%"><img src="docs/screens/09-engines.png" alt="The Engines page: each engine's state, what it can do and a button to open its own console"><br><b>Engines</b>: state, host checks and each engine's own <b>console</b> over the whole window: x86sim's panel, or the hosted macOS screen with its kernel log.</td>
</tr>
</table>

<img src="docs/screens/10-console-x86sim.png" alt="x86sim's own panel over the whole window, with a Back to Graftdeck button" width="100%">

**When do you need an engine's console?** Rarely. Graftdeck covers everyday work. x86sim's own panel is for its
engine-wide settings: pre-translation, feature sets, GPU and memory per device, limits, pools, its updates and its
Apple Account sign-in (which x86sim allows only from a browser on its own machine). xnulinux's console shows the hosted
macOS itself: its screen, state and kernel log.

## Teams and access

<table>
<tr>
<td width="50%"><img src="docs/screens/05-team.png" alt="The Team page: invite with a role, members with their roles, open invitations and activity"><br><b>Team</b>: invitation links with a role and expiry, members and roles, the organization's activity.</td>
<td width="50%"><img src="docs/screens/12-users.png" alt="Users and organizations: every account, installation admins, reset links, organizations with their limits"><br><b>Users &amp; organizations</b> (installation admins): every account, reset links, organizations and their limits.</td>
</tr>
<tr>
<td width="50%"><img src="docs/screens/13-signin.png" alt="The sign-in page"><br><b>Sign-in</b>: e-mail and password; invitation, reset and first-account pages look the same.</td>
<td width="50%"><img src="docs/screens/07-consent.png" alt="An MCP client asking to connect: organization, highest role and how long"><br><b>An agent signing in</b> through the browser: you pick the organization, the highest role and how long.</td>
</tr>
</table>

| Role | May |
|---|---|
| viewer | watch the organization's sessions (watch-only live screen), timelines, logs |
| developer | run apps, open simulators, drive their own sessions, make personal tokens, connect agents as themselves |
| admin | also drive and close every session, invite and manage members, make agent tokens, read the activity |
| owner | also rename the organization and manage owners |
| installation admin | engines, Xcode, runtimes, simulators, settings, users, organizations, logs |

- **Sign-in**: e-mail and password (PBKDF2-SHA256, 600 000 iterations), an HttpOnly session cookie, throttling after
  repeated failures, every change from a browser checked against the panel's own origin.
- **Everyone sees only their organization.** A user can be in several and switch between them.
- **Sharing with friends**: install on a VPS or your desktop, make the panel reachable (NetBird, Tailscale, a LAN, or a
  reverse proxy with TLS and `panel.public_url`), and send an invitation from the Team page.
- **Forgotten password**: an installation admin makes a reset link; on the machine, `graftdeck users reset EMAIL`.
- **Activity**: sign-ins, invitations, role changes, tokens, Xcode and runtime changes go to an audit log.
- **Limits**: an installation admin can cap an organization's live sessions.

## For AI agents

<img src="docs/screens/06-agents.png" alt="The AI agents page: make a token, the command for Claude Code, Codex, Gemini CLI, Cursor or any MCP client, tokens and the tools" width="100%">

```bash
# Claude Code: a token from the AI agents page (the same server entry was tested through --mcp-config)
claude mcp add --transport http graftdeck http://<panel>/mcp --header "Authorization: Bearer <token>"
# Codex (tested with -c overrides): ~/.codex/config.toml
#   [mcp_servers.graftdeck]  url = "http://<panel>/mcp"  bearer_token_env_var = "GRAFTDECK_TOKEN"
# Gemini CLI (httpUrl + headers), VS Code (.vscode/mcp.json "servers"): the AI agents page has each one
# any MCP client: Streamable HTTP at http://<panel>/mcp with "Authorization: Bearer <token>"
# or no token at all: the client opens the browser and you approve it (MCP authorization)
```

```
upload_start {name: "MyApp.zip", size}   → an address to PUT the file to
session_open {upload} or {git} or {project}  → {"session": "…", "state": "preparing"}
session_wait {session}            → ready
session_run  {session}            → {"running": "com.me.MyApp", "build_ms": 14346}   (the build log's end on failure)
device_snapshot {session}         → the screen as elements: @e3 text "Edited by an agent" (201,451)
device_tap {session, target: "@e3"}
session_app_log {session, bundle_id}
session_close {session}
```

- **About 100 tools.** Graftdeck's own (sessions, uploads, builds, screenshots, apps, logs, recordings, Xcode) plus the
  engine's device tools (x86sim: snapshot, tap, type, swipe, scroll, wait_for, expect, batch, web and accessibility
  inspectors, debugger, XCTest…), each bound to the agent's own session.
- **Tokens like the rest of the team.** A personal token acts as you; an agent token is a team member of its own with a
  role. Each has a name (shown in every timeline), an expiry and a revoke button.
- **Sign in through the browser.** Graftdeck is its own OAuth 2.1 authorization server for MCP (protected resource and
  authorization server metadata, Client ID Metadata Documents, dynamic registration, PKCE, resource indicators,
  rotating refresh tokens). You choose the organization, the highest role and how long it lasts.
- **A person in the loop.** `session_live_link` gives a browser link to the agent's device.

Details: [docs/AGENTS.md](docs/AGENTS.md).

## Engines

| | x86sim | xnulinux |
|---|---|---|
| What runs | Apple's iOS, iPadOS, tvOS, watchOS, visionOS simulators on Darling, translated to x86-64 | real macOS 27 with real Xcode 27 and its Simulator, as a module of the Linux kernel |
| Host | x86-64 Linux (bare metal, a VM, WSL2); ARM64 Linux through FEX-Emu (lab) | ARM64 Linux with pointer authentication, 4K pages, kernel at EL1 (DGX Spark, an Apple Silicon Mac's Linux VM) |
| Build | Xcode-compatible (Swift Build, the Xcode SDK) | `xcodebuild` |
| In the panel | live screen with touch, device tools for agents, app logs, recordings, Xcode installs, runtimes, its console | macOS screen (watch only), apps, app logs, Xcode and runtimes, its console |

One installation can run both (`backend.enabled`); a session picks one.

## How it works

```
browser ──► panel :7390 ── page · JSON API (accounts, roles) · /mcp + OAuth (agents)
            relay :7391 ──► the engine's own device UI (live screen, touch, keys)
agent ────► /mcp  or  `graftdeck mcp` (stdio)
                 │
          graftdeck (one Go binary, standard library only)
          ├─ identity   users, organizations, roles, invitations, sessions, tokens, OAuth clients (one JSON file)
          ├─ sessions   any enabled engine · a deadline per step · one operation per session · device health
          ├─ projects   resumable uploads, safe unpacking, built apps, git
          ├─ panel      pages, background jobs with logs, audit log, Xcode library
          ├─ mcp        graftdeck's tools + the engine's device tools, bound to a session, by role
          ├─ relay      the engine's device UI inside the panel (framing allowed for the panel only)
          └─ backends   x86sim (its CLI, its server's API and MCP) · xnulinux (ssh to macOS and to its Linux host)
state: ~/.graftdeck/{graftdeck.json, identity.json, audit.jsonl, panel.token, sessions/, uploads/, xcodes/, logs/}
```

Every API route declares the permission it needs; a test walks all of them. Design:
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

## Measured

On the lab machine (x86sim under FEX-Emu in an ARM64 VM with 6 vCPUs on an Apple Silicon Mac, HelloWorld), 11 Dec 2026:

| Step | Time |
|---|---|
| Fresh simulator ready (cold, nothing else running) | 362–470 s; 359 s from the panel on 11 Dec evening |
| Fresh simulator with another simulator already running on the same VM | over 15–30 min (3 tries, load 31–67) |
| First build of HelloWorld in a new session / install / launch (11 Dec evening, panel) | 51 s / 48 s / 31 s |
| Uploaded built `.app` (zip): install without a build / launch (11 Dec evening) | 82 s / 19 s |
| Build after a one-line edit | 8.8–14.3 s |
| Install a new build / first launch of it | 29.6–38.7 s / 16.5–22.5 s |
| A run whose build did not change (install skipped) | 17 s in all (launch 5.2 s) |
| A stopped simulator noticed (session marked lost) | 12.6 s |

FEX translation and the VM cost most of this; on a native x86-64 Linux host the same engine boots in about half a
minute (x86sim's and simbox's own figures, not measured here). Size an x86sim host for the simulators it runs at
once: x86sim's CI notes about 2.5–3 GB of memory per booted device.

## Requirements

- **x86sim host:** x86-64 Linux, glibc 2.39+, kernel 6.11+ recommended, 16 GB RAM, ~45 GB free while a runtime
  unpacks and ~27 GB per runtime, no KVM needed. A GPU with Vulkan is optional. `ffmpeg` for recordings; `git` for
  sessions from a repository.
- **xnulinux host:** ARM64 Linux with pointer authentication, 4K pages and EL1, at least 16 GB RAM; the macOS system
  disk is made on a Mac (xnulinux's README). Not a typical VPS.
- **Graftdeck:** any of those hosts, or macOS reaching them in VMs (the lab setup). Windows through WSL2 (not tested).

## Maintenance

```bash
graftdeck update            # the newest release from update.url, checksum verified; --check, --rollback
graftdeck backup            # accounts, configuration, setup key, sessions, audit (not Xcode files or uploads)
graftdeck restore FILE      # with Graftdeck stopped
graftdeck users reset EMAIL # a password link when nobody can sign in
graftdeck doctor            # every engine's checks with the fix for each
```

Releases: `scripts/release.sh VERSION` builds every OS/CPU with checksums; publish the folder and install with
`install.sh --url BASE`.

## What doesn't work yet

- **Windows** (WSL2) and a **native x86-64 host** have not been run end to end yet.
- **Warm simulators**: x86sim's pools (devices kept booted so a session starts in seconds) are not used yet.
- **xnulinux**: the macOS screen is watch only; a guest of 4 CPUs / 7.9 GB can run out of memory with a simulator and
  a build (the hosted kernel stopped during a build on 11 Dec).
- **Sign-in with OpenID Connect** (Google, Microsoft, Keycloak) and two-factor codes are not there yet.
- **Container image** and published releases: not built yet.

## Documentation

| | |
|---|---|
| [docs/INSTALL.md](docs/INSTALL.md) | installing on a server, a desktop, Windows (WSL2) and macOS (lab); opening it to others |
| [docs/AGENTS.md](docs/AGENTS.md) | connecting agents, roles, sign-in, the loop, every tool |
| [docs/API.md](docs/API.md) | the panel's JSON API |
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) | the design, capabilities of the engines, what shaped it |
| [docs/PLAN.md](docs/PLAN.md) | the plan and its status |
| [config/graftdeck.example.json](config/graftdeck.example.json) | every setting with its default |

## Commands

```
graftdeck serve                      panel, live-screen relay, MCP endpoint, housekeeping
graftdeck mcp                        MCP server on stdio for a local agent
graftdeck users | update | backup | restore | doctor | backends | devices | xcodes | config | version
graftdeck up [-backend B] [-device NAME] [-project DIR] [-actor kind:name]
graftdeck run | screenshot | apps | live | timeline | down  SESSION
graftdeck app SESSION launch|terminate|uninstall BUNDLEID
graftdeck logs SESSION BUNDLEID [-follow]
graftdeck record SESSION start|stop
```

Settings live in one JSON file (`$GRAFTDECK_CONFIG`, default `~/.graftdeck/graftdeck.json`) on top of built-in defaults;
any key can be overridden by `GRAFTDECK_<SECTION>_<KEY>`.

## Building from source

```bash
go build ./cmd/graftdeck                 # Go 1.27, standard library only
scripts/release.sh 0.3.0                 # every OS/CPU with SHA256SUMS into dist/0.3.0
go test -race ./...                      # fake engines cover accounts, roles, sessions, uploads, the panel, MCP, OAuth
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
