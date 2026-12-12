<div align="center">

# Graftdeck

### iOS and Android app development for people and AI agents, without a Mac.

One control panel and one MCP server over the open-source engines that run Apple's simulator and tools, and Android's
virtual device, on Linux. Install it on a server or a PC, invite your team, and build, run, watch, touch and test iOS
and Android apps, by hand or through AI agents, from any browser.

[Built on](#built-on) · [Quick start](#quick-start) · [The panel](#the-panel) · [Teams and access](#teams-and-access) ·
[For AI agents](#for-ai-agents) · [Engines](#engines) · [How it works](#how-it-works) ·
[Apple's software and terms](#apples-software-and-terms) · [Documentation](#documentation)

<img src="docs/screens/03-simulator.png" alt="A simulator in Graftdeck: the iPhone's live screen with its buttons on the left, the activity of the session on the right, and Run again, Screenshot, Record, Share and Stop on top" width="100%">

</div>

## What is Graftdeck?

Apple ships Xcode and its device simulators for Macs only. Two open-source projects run them on Linux:
[x86sim](https://github.com/x86sim/x86sim) runs Apple's iOS simulator on x86-64 Linux, and
[xnulinux](#engines) runs real macOS and Xcode on an arm64 Linux kernel, and
[Cuttlefish](https://github.com/google/android-cuttlefish), AOSP's virtual device, runs Android with KVM. Each has its
own setup, commands and interface.

**Graftdeck is the layer on top of them, not a replacement.** It adds what a team and its AI agents need around
the engines and leaves the engines' work to the engines. Pick an app and a device, then press Run. A fresh simulator starts on
the engine your host runs, the app is built (or installed directly if you uploaded a built app) and opens, and you get
its live screen. Every build, tap, log line and actor is recorded.

- **No Mac needed on the host.** The supported engine host is x86-64 Linux or Windows through WSL2. Graftdeck itself
  also runs on macOS and arm64 Linux.
- **For a team.** Accounts, organizations, roles (owner, admin, developer, viewer) and invitation links. Install it on
  a VPS or your desktop, share it over NetBird, Tailscale or a reverse proxy, and hand out access.
- **Built for agents.** An MCP server covers the whole loop. Claude Code, Codex, Gemini CLI or any MCP client connect
  with one command, or sign in through the browser (MCP authorization, OAuth 2.1). A person can watch the agent's
  device and take over.
- **Managed from the panel.** Run apps, upload builds, add Xcode versions, download simulator runtimes, open each
  engine's own console, manage members and tokens, and read logs.
- **Simple to operate.** One installer sets up Graftdeck and x86sim. Maintenance uses `graftdeck update` (with
  checksum and rollback) and `graftdeck backup`.
- **iOS and Android side by side.** Engines plug in behind one backend interface: an Android phone or tablet
  (Cuttlefish, or Google's Android Emulator that you install yourself) opens from the same New simulator dialog,
  takes an `.apk`, and has the same live screen, logs and MCP tools as an iPhone, including the screen as text
  (`device_snapshot`) and taps by element reference.
- **Saved iOS device states.** Save an x86sim device with its apps, accounts and settings, then open a fresh copy from **New simulator** or MCP.
- **Ready devices.** Engines keep devices booted (`backend.x86sim.pool`, `backend.android.pool`; the installers size
  them from the host's memory and wait until they are up), so a session starts in about a second. Measured on a Ryzen 9 5900X under WSL2 (12 Dec 2026), session open to ready
  through MCP by an agent (Codex CLI): Android 0.27 s from a ready spare (39–46 s cold), iPhone 0.54 s from x86sim's
  pool (110 s cold). Between sessions a device is reset: on Android it is a new device; on iOS the apps of the session
  are removed (about 3 s) within a single-team installation, and the phone is re-cloned (`erase`) as soon as there is
  more than one organization or Graftdeck cannot tell. That a stream left open cannot see the next session's device is
  not yet tested on a real host.
- **No Apple software included.** Graftdeck ships nothing from Apple and asks for no Apple account. Android images
  are AOSP builds that Cuttlefish downloads from ci.android.com.

## Built on

Graftdeck stands on these projects. It runs each one as its own program, at a version it was tested with.

| Project | What it does for Graftdeck | Licence |
|---|---|---|
| [x86sim](https://github.com/x86sim/x86sim) | Runs Apple's iOS simulator on x86-64 Linux: devices, the ready-device pool, builds without a Mac (`x86sim dev`), its live screen and its device tools for agents. Graftdeck drives its command line and its `serve` API. | GPL-3.0-or-later |
| x86sim's own foundations | [Darling](https://github.com/darlinghq/darling) (macOS userland on Linux), [dynarmic](https://github.com/azahar-emu/dynarmic) (the ARM64 translator), [metal2vulkan](https://github.com/steelbrain/metal2vulkan) (Metal on Vulkan), [omarchy-apple-dev](https://github.com/joshuaswarren/omarchy-apple-dev) and [xtool](https://github.com/xtool-org/xtool) (the app toolchain), [rcodesign](https://github.com/indygreg/apple-platform-rs) (signing) and the others in [x86sim's credits](https://github.com/x86sim/x86sim#license-and-credits) | their own |
| [Android Cuttlefish](https://github.com/google/android-cuttlefish) | Google's virtual Android device (with [crosvm](https://crosvm.dev)): Graftdeck creates, starts and removes devices through `cvd`. The phone images are AOSP builds from [ci.android.com](https://ci.android.com). | Apache-2.0 |
| [Android Emulator](docs/INSTALL.md#android-emulator-optional-engine) | Optional Android engine with AVDs and Play Store images. The operator installs and licenses the SDK, Emulator, platform-tools and images. | Android SDK License |
| [Android platform tools](https://developer.android.com/tools/releases/platform-tools) | `adb` for installing apps, logs and input; Android's own `uiautomator` for the screen as text, `screenrecord` for the live screen when scrcpy is off | Apache-2.0 |
| [scrcpy](https://github.com/Genymobile/scrcpy) | Its device server gives the panel's Android screen its smooth video and fast touch and keyboard input (pinned v5.0.1, checked by SHA-256) | Apache-2.0 |
| xnulinux | Real macOS and Xcode on an arm64 Linux kernel (an experimental second iOS engine) | its own |
| [FEX-Emu](https://github.com/FEX-Emu/FEX), [Lima](https://github.com/lima-vm/lima) | The lab's way to run x86sim on arm64 and its Linux VMs (experimental, unsupported) | MIT, Apache-2.0 |
| [Model Context Protocol](https://modelcontextprotocol.io) | How agents talk to Graftdeck (Streamable HTTP, OAuth 2.1 authorization) | open specification |

Graftdeck's own code uses Go's standard library only, and the panel is plain HTML, CSS and JavaScript (the browser's
WebCodecs decodes the Android screen).

## Quick start

The installer (`scripts/install.sh` on Linux; `scripts/install.ps1` on Windows, which sets up WSL2 with Ubuntu 24.04
and systemd and runs the same script inside it) installs Graftdeck and x86sim, writes a configuration and starts a
user service. The supported host is x86-64 Linux or Windows with WSL2 (see [Engines](#engines)). `OWNER/graftdeck`
below stands for the repository Graftdeck is published in, which is not decided yet.

```bash
# x86-64 Linux (Ubuntu 24.04 or later): the installer from the newest release
curl -fsSLO https://github.com/OWNER/graftdeck/releases/latest/download/install.sh
bash install.sh                                         # or: bash install.sh --repo OWNER/graftdeck --version vX.Y.Z

# from a checkout or a build of your own
bash scripts/install.sh --from graftdeck-linux-amd64    # or --url BASE: a folder with graftdeck-<os>-<arch> and .sha256
```

```powershell
# x86-64 Windows 11 or Windows 10 (2004+)
irm https://github.com/OWNER/graftdeck/releases/latest/download/install.ps1 | iex
```

On Windows, the installer creates a dedicated `Graftdeck` Ubuntu 24.04 distro and adds a Startup entry that starts it
when this Windows account signs in (for a machine where that account never signs in, it prints an administrator
command for a start-up task instead). If
WSL2 needs to be enabled, approve the Windows prompt, restart, and sign in again so setup can resume. It prepares
x86sim and downloads the latest stable iOS runtime. It then asks whether to install Android (Cuttlefish and its
phone image, when WSL has KVM: Windows 11 with virtualization on), showing Google's terms for the image first;
`-Android yes` answers in advance, and over SSH it is left out unless you pass it. For simulator input and the SDK, download your own
`Xcode_<version>.xip` from [Apple Developer Downloads](https://developer.apple.com/download/all/) with a free Apple ID.
Run the command again after the download, or select the file in the panel's **Xcode & iOS** page. The installer checks
Downloads by default. Set `$env:GRAFTDECK_XCODE` to choose a different file and `$env:GRAFTDECK_IOS` to choose a build
or `none`. Open the panel address printed at the end (usually `http://127.0.0.1:7390/`). [Windows install options](docs/INSTALL.md#windows)

Installer options:

- **Graftdeck binary:** `--from FILE` (a local build), `--url BASE` (a folder with `graftdeck-<os>-<arch>` and
  `.sha256`), or `--repo OWNER/NAME [--version latest|vX.Y.Z]` (GitHub releases).
- **x86sim:** `--x86sim auto|yes|no` (`auto` installs it when this host's engine is x86sim and no x86sim is found).
  Source options: `--x86sim-repo OWNER/NAME` (default `x86sim/x86sim`, GitHub releases),
  `--x86sim-version latest|vX.Y.Z` (default: the tested release, now v0.12.9), `--x86sim-url BASE` (a mirror folder holding `SHA256SUMS` and the
  AppImage), `--x86sim-from FILE` (a local AppImage), and `--x86sim-dir DIR` (default
  `~/.local/share/graftdeck/x86sim`).
- **Windows:** `install.ps1 -Xcode PATH -IOS latest -Android ask -Distro Graftdeck` sets the Xcode archive, iOS
  runtime, Android (`ask`, `yes`, `auto` or `no`) and distro. Use `-Uninstall` to remove the distro and its sign-in entry.
- **Android on Linux:** `--android` enables the engine; its system parts need root once:
  `sudo bash scripts/install-android.sh "$USER"` (Cuttlefish from Google's apt repository, adb, the `kvm`,
  `cvdnetwork` and `render` groups), then log in again and rerun the installer to fetch the image and verify scrcpy.
- The installer sizes ready-device pools from Linux or WSL memory and waits up to 25 minutes for them and iOS pre-translation. [Pool options](docs/INSTALL.md#ready-devices-at-the-end-of-installation)

The Linux installer checks downloaded binaries and x86sim AppImages against the release checksums. x86sim is installed as `DIR/x86sim.AppImage`, linked as
`PREFIX/x86sim`, and written to the configuration (`backend.x86sim.command` and `shell_bin`). x86sim updates itself
in place.

The Linux installer leaves x86sim Setup to you and never runs `sudo`. You handle any Apple licence prompts. With a home other
than `~/.graftdeck` (`--home`), the commands it prints carry `GRAFTDECK_HOME` and `GRAFTDECK_CONFIG`; use them as shown.

**Opening it to others.** The panel listens on this machine only by default. To reach it from other machines over a
private network (NetBird, Tailscale, WireGuard), install with that network's address of this machine:
`bash install.sh --listen 100.64.0.5:7390 --device-listen 100.64.0.5:7391` (both ports must be reachable). Behind a
reverse proxy with TLS, set `panel.public_url` and `panel.device_public_url` instead. Do this before you invite people
or connect remote agents: invitation and agent links use this address. Details: [docs/INSTALL.md](docs/INSTALL.md).

After the install, the installer prints the panel's address and a **setup code**. Open the address:

1. **Create the owner account** with the setup code (also saved in `~/.graftdeck/panel.token`). Name your team.
2. **Finish x86sim's Setup if the installer reports it still needs attention.** It checks the computer, makes Darling usable and downloads iOS from Apple (about 8 GB).
   Open x86sim's page at the address printed by the installer (usually `http://127.0.0.1:7380/`). To open it from
   another computer, first forward its port over SSH, for example `ssh -L 7380:127.0.0.1:7380 <machine>`. x86sim installs Darling and
   signs in to an Apple Account only from a browser on its own machine. From a terminal on the machine instead:
   `x86sim aot setup check`, then `x86sim aot setup install-darling`. On Ubuntu, where unprivileged user namespaces
   are blocked, the Darling step asks for your password once.
3. **Add Xcode if it is still needed** (**Xcode & iOS › Change Xcode**: upload your own `Xcode_<version>.xip`, give a link or a path on the
   machine). Every simulator needs it: x86sim takes Apple's simulator parts (touch and keyboard input) from it, and
   source builds use its SDK. Graftdeck and x86sim never ship Apple software.
4. **Open a New simulator.** Pick the app (upload a project as `.zip`, a built `.app`, an `.ipa` or an Android `.apk`;
   a git repository; a folder on the server; or none), a device and an iOS version (or an Android Phone or Tablet). The screen opens when the simulator is ready, and the
   page shows each step while you wait.
5. **Connect an AI agent** (**Agents › Connect an agent**): the dialog ends with the command for your client.
6. **Invite your team** (**Team › Invite**): send the link; each person chooses their own password.

From a terminal on the machine, the same loop is:

```bash
id=$(graftdeck up -device "iPhone 17 Pro" -project ~/code/MyApp)   # a fresh simulator with the project
graftdeck run $id                                                  # sync, build, install, launch
graftdeck screenshot $id                                           # PNG of the screen
graftdeck live $id                                                 # a browser link to the live screen
graftdeck down $id                                                 # release the simulator, archive the session
```

## The panel

Seven entries: **Simulators**, **Apps**, **Agents**, **Team**, and for the installation's admins **Xcode & iOS**,
**Engines** and **Settings**. The rules behind the layout are in [docs/UI.md](docs/UI.md).

<table>
<tr>
<td width="50%"><img src="docs/screens/01-simulators.png" alt="Simulators: one card per running simulator with a small picture of its screen, and the New simulator button"><br><b>Simulators</b>: what is running, with a picture of each screen; the history with logs and recordings.</td>
<td width="50%"><img src="docs/screens/02-new-simulator.png" alt="The New simulator dialog: the app from Apps, an upload, a git repository or the server, then the device and the iOS version"><br><b>New simulator</b>: the app, the device, the iOS version. The engine is under Advanced.</td>
</tr>
<tr>
<td width="50%"><img src="docs/screens/04-apps.png" alt="Apps: the team's uploads with their kind (project, simulator app, device build), size, who added them, and Run"><br><b>Apps</b>: what the team uploaded; drop a file to add one, <b>Run</b> opens it on a new simulator.</td>
<td width="50%"><img src="docs/screens/09-xcode-ios.png" alt="Xcode and iOS: an engine switch, the Xcode in use with Change Xcode, the simulator versions installed and available, and the Xcode files"><br><b>Xcode &amp; iOS</b>: one engine at a time: its Xcode, its simulator versions (installed, then downloadable), the Xcode files.</td>
</tr>
</table>

- **A simulator's screen** is Graftdeck's own viewer: the device alone with Home, Lock, Volume, Rotate and "Type
  text", touch and keyboard. The agent and the person see and use the same device; whoever may only watch gets a
  watch-only screen. **Share** gives a link to that screen.
- **Activity**: every step with who did it (a person, an agent, this machine) and how long it took. **Logs** (build
  logs, the app's own log and crash report, live), **Apps** on the device, **Files** (screenshots, MP4 recordings).
- **An app that closes right after it opens is reported as a crash with its reason**, not as running; a device build
  (an `.ipa` made for a real iPhone) is marked before you run it.
- **Phones**: a tab bar at the bottom, lists instead of tables, dialogs as sheets.

<table>
<tr>
<td width="50%"><img src="docs/screens/15-phone-simulators.png" alt="Simulators on a phone, with the tab bar at the bottom"></td>
<td width="50%"><img src="docs/screens/16-phone-xcode-ios.png" alt="Xcode and iOS on a phone"></td>
</tr>
</table>

### Engine views

<table>
<tr>
<td width="50%"><img src="docs/screens/10-engine.png" alt="An engine's overview: version, host, memory and load, how many more simulators fit, pre-translation state, optional set-up items"><br><b>An engine</b>: host, memory and load, how many more simulators fit, x86sim's pre-translation (state, progress, stop when stuck), devices.</td>
<td width="50%"><img src="docs/screens/11-devices.png" alt="An engine's devices: each with its state, CPU, memory, who uses it, and Start or Stop"><br><b>Devices</b>: every device of the engine, who uses it, start and stop.</td>
</tr>
</table>

**The hosted macOS** (xnulinux) has its own tab: its screen in the panel, and a click on it sends the mouse and the
keyboard to macOS; "Type text" and "Send keys" cover what a browser keeps for itself (⌘ Space, ⌘ Tab, ⌘ W).

x86sim's own page stays one click away ("Its own console") for its inspector and network tools. Its Setup, Versions,
Pre-translate and Settings pages are open only to x86sim's owner, so Graftdeck shows versions and pre-translation
itself, and x86sim's Setup is done on its own page (Quick start, step 2).

## Teams and access

<table>
<tr>
<td width="50%"><img src="docs/screens/05-team.png" alt="Team: members and open invitations in one list, each with a role"><br><b>Team</b>: members and open invitations in one list; activity as sentences.</td>
<td width="50%"><img src="docs/screens/06-invite.png" alt="The Invite dialog: e-mail, role as four choices with one line each, how long the link works"><br><b>Invite</b>: e-mail (optional), role, how long the link works. The result is the link to send.</td>
</tr>
<tr>
<td width="50%"><img src="docs/screens/12-people.png" alt="Settings, People: every account with its teams, and Add person"><br><b>Settings › People</b> (admins): every account, password links, teams and their limits.</td>
<td width="50%"><img src="docs/screens/14-consent.png" alt="An MCP client asking to connect: what it may do and for how long"><br><b>An agent signing in</b> through the browser: you choose what it may do and for how long.</td>
</tr>
</table>

| Role | May |
|---|---|
| viewer | watch the organization's sessions (watch-only live screen), timelines, logs |
| developer | run apps, open simulators, drive their own sessions, make personal tokens, connect agents as themselves |
| admin | also drive and close every session, invite and manage members, make agent tokens, read the activity |
| owner | also rename the organization and manage owners |
| installation admin | engines, Xcode, runtimes, simulators, settings, users, organizations, logs |

- **The setup key** in `panel.token` creates the first account; after that it opens the API only from the machine
  Graftdeck runs on (its command line), never from the network or through a proxy.
- **Sign-in**: e-mail and password (PBKDF2-SHA256, 600 000 iterations), an HttpOnly session cookie, throttling after
  repeated failures, every change from a browser checked against the panel's own origin.
- **Everyone sees only their organization.** A user can be in several and switch between them.
- **Sharing with friends**: install on a VPS or your desktop, make the panel reachable (NetBird, Tailscale, a LAN, or a
  reverse proxy with TLS and `panel.public_url`), and send an invitation from **Team › Invite**.
- **Forgotten password**: an installation admin makes a reset link; on the machine, `graftdeck users reset EMAIL`.
- **Activity**: sign-ins, invitations, role changes, tokens, Xcode and runtime changes go to an audit log.
- **Limits**: an installation admin can cap an organization's live sessions.

## For AI agents

<table>
<tr>
<td width="50%"><img src="docs/screens/07-agents.png" alt="Agents: the connected agents with role, last use and expiry"><br><b>Agents</b>: what is connected, when it was last used, disconnect.</td>
<td width="50%"><img src="docs/screens/08-connect.png" alt="Connect an agent: the client, a name, how long it works, acting as you or as a team agent"><br><b>Connect an agent</b>: pick the client; the dialog ends with the finished command, token included.</td>
</tr>
</table>

Graftdeck is made to be plugged into the agent you already use. **Agents › Connect an agent** in the panel gives the
finished line for each client, token included:

```bash
# Claude Code: Agents › Connect an agent gives this line with the token in it (tested through --mcp-config)
claude mcp add --transport http graftdeck http://<panel>/mcp --header "Authorization: Bearer <token>"
# Codex (tested with -c overrides): ~/.codex/config.toml
#   [mcp_servers.graftdeck]  url = "http://<panel>/mcp"  bearer_token_env_var = "GRAFTDECK_TOKEN"
# Gemini CLI (httpUrl + headers), VS Code (.vscode/mcp.json "servers"): the same dialog has each one
# any MCP client: Streamable HTTP at http://<panel>/mcp with "Authorization: Bearer <token>"
# or no token at all: the client opens the browser and you approve it (MCP authorization)
```

**Paperclip** (not tested with Graftdeck yet): in Paperclip, Apps › Connect an app › Connect your own MCP server, paste
`https://<panel>/mcp` and press Check link. Graftdeck publishes its sign-in (MCP authorization), so Paperclip offers
"Sign in to continue" and you approve the organization and role in Graftdeck's page. Paperclip's
[guide](https://github.com/paperclipai/paperclip/blob/main/doc/connections/GENERIC-REMOTE-MCP.md) lists private-network
addresses among those it refuses, so give the panel an address Paperclip can reach (a Tailscale or Cloudflare
tunnel, or a reverse proxy with HTTPS). Its agents then get Graftdeck's tools like any other connected app.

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

| | x86sim | android | xnulinux |
|---|---|---|---|
| Status | Supported | Supported | Experimental |
| What runs | Apple's iOS, iPadOS, tvOS, watchOS, visionOS simulators on Darling, translated to x86-64 | Android (AOSP) on Cuttlefish, a KVM virtual device | Real macOS and Xcode with its Simulator, as a module of the Linux kernel |
| Host | x86-64 Linux (bare metal, a VM, WSL2) | x86-64 Linux or WSL2 with `/dev/kvm` | arm64 Linux with pointer authentication (PAC), 4K pages, kernel at EL1 |
| Build | Xcode-compatible (Swift Build, the Xcode SDK) | Gradle, with an Android SDK whose licences you accepted (`backend.android.sdk_dir`) | `xcodebuild` |
| In the panel | live screen with touch, device tools for agents, app logs, recordings, Xcode installs, runtimes, its console | live screen (H.264) with touch, keys and text, APK install and launch, app list, logcat, screenshots, image fetch | macOS screen, apps, app logs, Xcode and runtimes, its console |

One installation can run several (`backend.enabled`); a session picks one.

### Supported: x86sim on x86-64 Linux and WSL2

- **x86-64 Linux:** Ubuntu 24.04+, Debian 13, or Fedora 39+; glibc 2.39 or newer; kernel 6.11+ recommended; CPU with
  SSE4.1, POPCNT and CX16; 8 GB RAM minimum, 16 GB recommended (x86sim's CI notes about 2.5–3 GB per booted device);
  about 45 GB free disk while a runtime unpacks and about 27 GB per runtime; no KVM needed; a Vulkan GPU is optional.
  `ffmpeg` is needed for recordings, and `git` for sessions from a repository.
- **Windows:** Windows 11 or Windows 10 2004+ through WSL2 (Ubuntu 24.04).
- **Graftdeck itself** also runs on macOS and arm64 Linux, but the supported engine host is x86-64 Linux or WSL2.

### Supported: android (Cuttlefish) on x86-64 Linux and WSL2

- **Host:** x86-64 Linux or WSL2 with read/write `/dev/kvm` (Windows 11 gives WSL2 nested virtualization), Debian or
  Ubuntu for Cuttlefish's packages; 4 GB RAM and 2 CPUs per device by default (`backend.android.memory_mb`, `cpus`);
  about 3 GB for the phone image.
- **Measured on a Ryzen 9 5900X under WSL2 (12 Dec 2026, Android 17):** image download 91 s, a device boots in 46–65 s,
  an APK installs in 2.7 s and cold-starts in 5.3 s, a tap takes 140–264 ms. Two devices ran side by side and both
  outlived a restart of Graftdeck.
- The image comes from Google's build server (ci.android.com). When it is downloaded, Google states that using the
  Android Virtual Device means agreeing to the [Google Terms of Service](https://policies.google.com/terms); the
  installers say so before they install Android, and the Windows installer asks first (`-Android yes` answers in
  advance).
- In WSL2, crosvm's sandbox cannot start; `backend.android.crosvm_sandbox: auto` turns it off there only.
- Devices boot without a lock screen and with the screen kept on (`keep_awake`). The image is AOSP: no Google Play.

### Experimental: xnulinux on arm64 Linux

`xnulinux` is an experimental second engine that runs real macOS and Xcode on arm64 Linux.

- **Host requirements:** arm64 Linux with pointer authentication (PAC), 4K pages, kernel at EL1, at least 16 GB RAM
  (24 GB for macOS with a simulator and a build), a kernel module, a reboot for its memory carve-out, and a macOS
  system disk made on a Mac.
- **Install:** the installer does not set up xnulinux. Running the installer with `--backend xnulinux` checks the host
  and prints the steps.
- **What would make it supported:** an install that a user can repeat on more than one kind of host, a published guide
  for building the macOS disk, and the same end-to-end tests that the x86sim path passes.

### Experimental and unsupported: x86sim on arm64 through FEX-Emu

Running `x86sim` on arm64 Linux through FEX-Emu is experimental and not supported. We ran it in the lab (an arm64 VM on
an Apple Silicon Mac), where it works only with local fixes that are not published. Anyone who tries it does so on
their own.

Problems we hit in the lab, each needing a local fix or a workaround:

- FEX places the x86 stack at the top of the address space and the host's `mmap` just under the 47-bit limit, so
  Darling cannot map its commpage (`Cannot mmap commpage: File exists`). Fixed locally by reserving the range at start.
- Darling's main stack is a growable 64 KB mapping; under FEX the next library lands 1 MB below it, and the kernel
  refuses to grow the stack.
- FEX does not write `uc_link` in the x86-64 signal frame; Darling's signal trampoline follows the garbage pointer and
  crashes.
- Started through `binfmt_misc`, `/proc/self/exe` returns the raw `execve` path (with `..` and symlinks), which
  `darlingserver` refuses.
- `FEXServer` keeps the pipes of the first FEX process open after it detaches, so `docker exec`, `nerdctl exec` and
  pipelines never see end of file until `FEXServer` exits.
- Slow boots and high memory use: a fresh simulator takes 6 to 8 minutes cold, x86sim's own boot watcher may restart a
  slow boot, a second simulator in the same VM took 15 to 30 minutes, and one device used 8.5 to 10.9 GB of memory.
- `x86sim serve --bg` reports an exit while the server keeps running, so `serve status` and `serve link` say
  `not running`.

#### FEX lab measurements

These are **FEX lab numbers**, not what a native x86-64 host does. Measured on the lab machine (x86sim under FEX-Emu
in an arm64 VM with 6 vCPUs on an Apple Silicon Mac, HelloWorld), 11 Dec 2026:

| Step | Time (FEX lab) |
|---|---|
| Fresh simulator ready (cold, nothing else running) | 362–470 s; 359 s from the panel on 11 Dec evening |
| Fresh simulator with another simulator already running on the same VM | over 15–30 min (3 tries, load 31–67) |
| First build of HelloWorld in a new session / install / launch (11 Dec evening, panel) | 51 s / 48 s / 31 s |
| Uploaded built `.app` (zip): install without a build / launch (11 Dec evening) | 82 s / 19 s |
| Build after a one-line edit | 8.8–14.3 s |
| Install a new build / first launch of it | 29.6–38.7 s / 16.5–22.5 s |
| A run whose build did not change (install skipped) | 17 s in all (launch 5.2 s) |
| A stopped simulator noticed (session marked lost) | 12.6 s |

FEX translation and the VM account for most of this time. On a native x86-64 Linux host, the same engine boots in about
half a minute (x86sim's and simbox's own figures, not measured here).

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

## Maintenance

```bash
graftdeck update            # the newest release from update.url, checksum verified; --check, --rollback
graftdeck backup            # accounts, configuration, setup key, sessions, audit (not Xcode files or uploads)
graftdeck restore FILE      # with Graftdeck stopped
graftdeck users reset EMAIL # a password link when nobody can sign in
graftdeck doctor            # every engine's checks with the fix for each
```

Releases: `REPO=OWNER/graftdeck scripts/release.sh VERSION` builds every OS/CPU with checksums and the two installers
(with that repository as their default source); publish the folder's files as the release's assets.

## What doesn't work yet

- **Published releases and a container image** do not exist yet.
- **Windows (WSL2)** was tested end to end on one Windows 11 PC (12 Dec 2026): the one-command installer, iOS
  simulators, an iOS app built from source, and Android. Other Windows machines are untested.
- **Android builds from source** need an Android SDK on the engine host whose licences you accepted yourself
  (`sdkmanager --licenses`); Graftdeck never accepts them.
- **xnulinux** and **x86sim on arm64 through FEX-Emu** are experimental as described under [Engines](#engines).
- **The iOS screen under WSL2 is drawn on the CPU**: x86sim needs Vulkan 1.3, and the only GPU path in WSL2 (Mesa's
  Dozen on Direct3D 12) offers 1.2 (measured on an RTX 4070, 12 Dec 2026). About 24 frames/s while paging on a
  Ryzen 9 5900X; Linux on the hardware itself (with a GPU) is faster.
- **The Android Emulator engine** has not been run with a real SDK yet (its tests use fake tools).
- **Sign-in with OpenID Connect** (Google, Microsoft, Keycloak) and two-factor codes are not there yet.

## Apple's software and terms

Graftdeck and x86sim contain no Apple software. Simulator runtimes are downloaded from Apple's public catalogue on your
machine, and SDK parts come from your own copy of Xcode.

Apple's Xcode and Apple SDKs Agreement allows its SDKs and simulators only on Apple-branded computers, so running them
on other hardware is outside Apple's terms. xnulinux runs macOS itself, whose licence also limits it to Apple hardware.
If you publish to the App Store or run a commercial service, read the Apple Developer Program License Agreement as
well.

This section is not legal advice. Apple, Mac, macOS, iOS and Xcode are trademarks of Apple Inc.; Graftdeck is not
affiliated with Apple.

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
scripts/release.sh 0.3.0                 # every OS/CPU, the installers and SHA256SUMS into dist/0.3.0
go test -race ./...                      # fake engines cover accounts, roles, sessions, uploads, the panel, MCP, OAuth
```

## License and credits

Licence: to be decided before the first release.

Graftdeck drives, and depends on the work of, the projects in [Built on](#built-on). Each runs as a separate program
under its own licence; nothing of theirs is compiled into Graftdeck.
