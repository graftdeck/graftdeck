<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/brand/graftdeck-mark-dark.svg">
  <img src="docs/brand/graftdeck-mark.svg" alt="" width="88">
</picture>

# Graftdeck

**iOS and Android devices for teams and AI agents. No Mac required.**

[![CI](https://github.com/graftdeck/graftdeck/actions/workflows/ci.yml/badge.svg)](https://github.com/graftdeck/graftdeck/actions/workflows/ci.yml)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)
![Go 1.27.5+](https://img.shields.io/badge/go-1.27.5%2B-00ADD8.svg)

[Quick start](#quick-start) · [Connect your agent](#connect-your-agent) · [Engines](#engines-and-requirements) · [Documentation](#documentation) · [Guide site](https://graftdeck.github.io/graftdeck/)

<img src="docs/screens/demo.gif" alt="A 68-second run of Graftdeck on Linux (WSL 2 on one Windows 11 PC), shown in a browser window on a Linux desktop: an iPhone opened from the browser panel and used by touch, an app built, run and tapped over MCP, a person taking the iPhone over while the agent's tap is refused and handing it back, the same app on an Android device with its live log, XCTest and Maestro results, Platforms, Engines, connecting an agent, team CI sign-in and secrets, the Inspect tab's locators with an agent exporting an Appium test, and the HelloAgent Appium test unlocking the app with Face ID through Graftdeck's WebDriver gateway" width="100%">

<sub>Recorded on the Windows test PC, sped up where marked; the MCP calls come from a script with an agent token, and the Appium test is the shipped HelloAgent example.</sub>

</div>

> [!WARNING]
> **Experimental.** Graftdeck is in early development. Expect rough edges and breaking changes between releases, and
> do not rely on it for production work yet. It has been run end to end on a small number of hosts; bug reports and
> feedback are very welcome.

Graftdeck is a self-hosted layer over x86sim, Android Cuttlefish, Google's Android Emulator, and (experimental) physical Android phones and xnulinux. Its browser panel and MCP server give teammates and agents a shared way to open devices, build and test apps, and control the same live screen.

<img src="docs/screens/device-ios.png" alt="Graftdeck showing a live iPhone running the HelloAgent sample beside the session's activity, with Take over and the other device actions above" width="100%">

## Why Graftdeck

- **Use the PC or Linux server you already have.** Run the engines on x86-64 Linux or Windows through WSL2.
- **Work across Apple platforms and Android.** Open an iPhone, iPad, Apple TV or Android device from the same panel and use the same MCP session tools.
- **Start in under a second from a ready pool.** On the measured WSL2 host an Android device was ready in 0.2 s and an iPhone in 0.7 s.
- **Give agents a screen they can read.** Agents can inspect UI elements as text and tap them by reference. A teammate can watch, and take the device over in the browser: the agent can still look but not act until it is handed back.
- **Run your Appium suites on it.** Point Appium or WebDriver tests (Python, Java, WebdriverIO) at Graftdeck and it works as a device farm: the panel's **Automation** page gives a ready snippet and a token and shows what runs, Inspect gives locators that match one element, Face ID and fingerprints are simulated, and agents manage it all over MCP.
- **Test NFC without a phone.** Present NDEF tags to an Android app and send APDUs to its card emulation: on Cuttlefish over its virtual NFC radio, on the Android Emulator as NFC intents, from the panel, an agent or an Appium test.
- **Share access with your team.** Use organizations, roles, invite links, and a timeline that shows who acted in each session.

## Highlights

| Area | What you can do |
| --- | --- |
| Devices | Keep booted devices in ready pools, use touch and keyboard input in the live viewer, and save and restore x86sim device states. A state is saved from a session that does not use the pool (`pool=false`). A session whose device stays lost closes itself after 10 minutes, so it no longer holds a session slot. Android devices are Google's Android Emulator by default (Pixel devices with Google Play; the installers ask you to accept the Android SDK licence and set up Cuttlefish's pure AOSP if you decline), and on the Emulator **New device** offers every installed Android version. The live views of iOS and Android devices play the device's **Sound**. |
| Develop | Run a source project or install a prebuilt app: Xcode projects (with the scheme's own build configuration), XcodeGen and Tuist projects, React Native and Expo (Metro starts for the device), Flutter, and Gradle projects with several modules. iPad, Apple TV, Apple Watch and Vision Pro simulators build for their own platform (Apple Watch and Vision Pro are covered by automated tests only). x86sim and Android source builds can reuse work across sessions, and **Run again** can skip an unchanged install. Run XCTest or Android instrumentation tests, export JUnit XML, and use the included [GitHub Action](.github/actions/graftdeck-test/action.yml) in CI. |
| Agents | Use MCP (2026-07-28 and earlier revisions) with about 100 device tools from x86sim and the same names on Android, subject to role and device capabilities. Read the screen as text on iOS and Android, type encrypted organization secrets into password fields without exposing values to agents (`secrets_list`, `device_type_secret`), connect with browser OAuth or an expiring token, and let a teammate take over the live session. `graftdeck init` connects Claude Code, Codex, Gemini CLI, VS Code and Cursor in one step, and an agent skill and Claude Code and Codex plugins ship with the repository. An agent with an admin token runs the whole installation over MCP with the panel's own permissions: engines, Xcode, iOS runtimes, Android images, users, organizations, members and invites. Agents also prepare and look after Appium testing: the gateway's URLs and supported commands (`webdriver_info`), verified locators (`session_inspect`, `session_locate`), biometrics (`device_sim_biometric`), sessions exported as Python Appium tests, and the WebDriver sessions running now (`webdriver_sessions`, `webdriver_end`). |
| Testing | Point Appium and W3C WebDriver suites (Python, Java, WebdriverIO, Robot Framework) at Graftdeck: it opens a pool device, starts Appium's own WebDriverAgent or UiAutomator2 server on it and proxies the test there, so Graftdeck works as a device farm ([Test automation](docs/guide/automation.md)). The device page's **Inspect** tab shows the screen's elements with ready locators for Appium, XCUITest, Espresso, UiAutomator and Maestro, and its **Biometrics** menu, the `device_sim_biometric` tool and Appium's biometric commands enroll and match Face ID, Touch ID (iOS) and fingerprints (Android Emulator). Run XCTest, Android instrumentation tests and [Maestro](https://maestro.dev) flows, retry flaky tests (`retry_failed`), record a video of a test run on x86sim (`record: true`), turn an agent's session into a replayable test or a Maestro flow (`session_export_test`, `session_replay`), run one test on an iPhone and an Android device at the same time and compare them step by step (**Devices › Side by side**, `session_replay_together`), and point your own adb, Android Studio, Appium or Maestro at a session's device with `graftdeck adb`. In GitHub Actions, sign in without a stored token (OIDC) and post a live preview of a pull request's app. |
| Teams | Manage organizations and roles, invite teammates by link, manage GitHub Actions OIDC trust rules under **Team › CI sign-in**, store encrypted team secrets under **Team › Secrets** (`PUT /api/org/secrets/{name}`), share watch-only device links, and review session activity and the organization audit log. |
| Engines | **Engines › Add engine** shows each engine with what it needs and whether it fits this machine, checks the host before saving, switches the Android engine between Cuttlefish, the Emulator and physical phones (experimental), changes the settings of the Android and xnulinux engines from their page (**Settings**), and removes engines. Changes apply after a restart from the panel. |
| Operations | Install with one command on Windows or Linux. Use `graftdeck update` with a configured release source, `graftdeck update --rollback` to restore the previous binary, and `graftdeck backup` to archive Graftdeck state. **Export** on a device's page downloads its activity, logs and test results as one zip with secrets masked. A session's **Logs** follow the app in front however it was opened, every level (debug included), and keep saved app logs, on Android also for an app that has stopped. **Docs** in the panel has step-by-step guides, each with prompts to hand the work to an agent; the same [guides](docs/guide/README.md) are readable here before you install. Admins export Graftdeck's log from **Settings › Logs**. Sessions nobody uses close on their own (`session.idle_timeout`, `session.max_lifetime`), and `GET /metrics` reports sessions, pools and engine health to Prometheus (`panel.metrics`). |

<table>
  <tr>
    <td width="50%"><img src="docs/screens/new-device-android.png" alt="The New device dialog with Android selected, a screen-size model and the image's Android release"></td>
    <td width="50%"><img src="docs/screens/add-engine.png" alt="Add engine showing each engine as a card with its state and what it needs"></td>
  </tr>
  <tr>
    <td><b>New device</b>: platform, model and version; a ready device opens in seconds.</td>
    <td><b>Add engine</b>: what each engine needs and whether it fits this machine.</td>
  </tr>
  <tr>
    <td width="50%"><img src="docs/screens/inspect-ios.png" alt="The Inspect tab beside a live iPhone: the selected Tap me button's attributes and its Appium, XCUITest and Maestro locators"></td>
    <td width="50%"><img src="docs/screens/faceid-ios.png" alt="The Biometrics menu with Face ID enroll and match beside a live iPhone whose app reads Unlocked"></td>
  </tr>
  <tr>
    <td><b>Inspect</b>: every element with locators checked to match only it, and the session exported as a test.</td>
    <td><b>Biometrics</b>: enroll Face ID, Touch ID or a fingerprint, then match or fail it.</td>
  </tr>
</table>

## Quick start

New to Graftdeck? The [step-by-step guides](docs/guide/README.md) explain, before you install anything, whether to use
your own PC or a server, what the Android licence question means, how to get Xcode and how to connect an agent. They
are the same guides as the panel's **Docs** page.

Install the newest release (the [releases page](https://github.com/graftdeck/graftdeck/releases) lists every version):

```powershell
irm https://github.com/graftdeck/graftdeck/releases/latest/download/install.ps1 | iex
```

```bash
curl -fsSLO https://github.com/graftdeck/graftdeck/releases/latest/download/install.sh && bash install.sh
```

Or install from a checkout. Clone the repository and build a `graftdeck-linux-amd64` binary with Go 1.27.5 or newer:

```bash
git clone https://github.com/graftdeck/graftdeck.git
cd graftdeck
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o graftdeck-linux-amd64 ./cmd/graftdeck
```

**Windows (PowerShell)**

```powershell
powershell -ExecutionPolicy Bypass -File '.\scripts\install.ps1' -From '.\graftdeck-linux-amd64'
```

The installer sets up a dedicated Ubuntu 24.04 WSL2 distro. If Windows needs to enable WSL2, restart and sign in again to resume. The installer looks for your Xcode archive in Downloads and asks about installing Android when run interactively.

**Linux (Bash)**

```bash
bash scripts/install.sh --from ./graftdeck-linux-amd64
```

The installer starts the user service and prints the remaining x86sim setup steps. To add Android on Linux, install the [Cuttlefish prerequisites](docs/INSTALL.md#6b-android-cuttlefish) and enable Android with `--android`.

**Open your first device**

1. Open the panel address printed by the installer. Use the setup code to create the first account and name your organization.
2. For iOS, finish x86sim Setup if prompted and supply your own Xcode archive under **Platforms › iOS** if the installer has yet to find it. For Android, enable the engine and check its device image under **Platforms › Android**.
3. Select **New device**, choose a device, and optionally attach an app or source project. Try the [HelloWorld sample](examples/HelloWorld/README.md) once the iOS SDK is ready.

[Installation and remote access guide](docs/INSTALL.md)

## Connect your agent

For Claude Code or Codex, open **Agents → Connect an agent** in the panel. The dialog generates the token and client settings. Ask the client to call `status` to verify the connection.

| Client | Setup |
| --- | --- |
| Claude Code | Run the generated `claude mcp add` command with HTTP transport. Builds and test runs that take minutes stay connected: Graftdeck sends progress every 15 s, and Claude Code ends a call that sends nothing for 60 s. |
| Codex | Add the generated `[mcp_servers.graftdeck]` entry to `~/.codex/config.toml` and set `GRAFTDECK_TOKEN` in the shell that starts Codex. The entry sets `tool_timeout_sec = 3600`: Codex ends a tool call after 300 s otherwise, and a test run can take longer. |
| Paperclip | Give the agent's Claude Code (`claude_local`) Graftdeck with `--mcp-config` and the token in a Paperclip secret ([Agents in Paperclip](docs/AGENTS.md#agents-in-paperclip)). Tested on 13 Dec 2026: an agent uploaded, built and ran an app on an iPhone and reported on its issue. Not Paperclip's own **Apps** MCP connections: they stop a call after 30–60 s, shorter than a build. |
| agent-device | The [agent-device provider](integrations/agent-device/README.md): `agent-device connect graftdeck` opens a Graftdeck session per lease and drives it with agent-device's own commands (`snapshot`, `press`, `fill`, `install`). Set `GRAFTDECK_URL` and an agent token in `GRAFTDECK_TOKEN`. Not tested against a live panel yet. |
| Any Streamable HTTP MCP client | Use the panel’s `/mcp` endpoint with `Authorization: Bearer <token>`, or use browser sign-in if the client supports MCP OAuth. |

### Connect your agent in one step

Make a token on the panel under **Agents › Connect an agent** and save it in a file only you can read (for example
`~/.config/graftdeck/token`, mode 600). Then, on the machine where your agent runs:

```bash
graftdeck init                                   # which agents are installed here
graftdeck init --all --skill --url https://your-panel --token-file ~/.config/graftdeck/token --dry-run
graftdeck init --all --skill --url https://your-panel --token-file ~/.config/graftdeck/token
```

`init` writes the Graftdeck MCP server into Claude Code, Codex, Gemini CLI, VS Code and Cursor (each file is backed up
first; an existing different entry is replaced only with `--force`) and, with `--skill`, installs the Graftdeck skill for
Claude Code and Codex. Codex reads the token from `GRAFTDECK_TOKEN` in the shell that starts it. Start a new agent session
afterwards and ask it to call the Graftdeck `status` tool. Tokens expire (30 days by default): with a new token, run the
same command with `--force`. Release binaries exist for Linux and macOS; on Windows use the
panel's Connect an agent dialog.

**Or paste this into Claude Code or Codex** (fill in the two values):

```text
Connect this machine to my Graftdeck server at <PANEL_URL>; my token is in the file <TOKEN_FILE>, and you must never print, echo or paste the token itself. If `graftdeck` is not on PATH, download the binary for this OS and CPU (graftdeck-linux-amd64, graftdeck-linux-arm64, graftdeck-darwin-arm64 or graftdeck-darwin-amd64) from the newest release at https://github.com/graftdeck/graftdeck/releases (pre-releases included), check it against the release's SHA256SUMS and its signature SHA256SUMS.sig as SECURITY.md shows (Release signatures), and put it in ~/.local/bin. Run `graftdeck init` to see which agents are here, then `graftdeck init --all --skill --url <PANEL_URL> --token-file <TOKEN_FILE> --dry-run`, show me what it would change, and after I agree run it again without --dry-run; if it reports a different existing graftdeck entry or skill, ask me before adding --force. Finally tell me to start a new session (Codex also needs GRAFTDECK_TOKEN set from that file in the shell that starts it), and in that session call the Graftdeck `status` tool with {} and report the backends and my role.
```

**Plugins and skills.** Claude Code: `/plugin marketplace add graftdeck/graftdeck` then `/plugin install graftdeck@graftdeck`
(the skill and the MCP server; set `GRAFTDECK_URL` and `GRAFTDECK_TOKEN` in the shell that starts Claude Code). Use the
plugin's server **or** `graftdeck init --client claude`, not both: both give a `graftdeck` server with the same tools.
Codex: `codex plugin marketplace add graftdeck/graftdeck` and `codex plugin add graftdeck@graftdeck` (the skill; the server
comes from `graftdeck init --client codex`). Any other agent: `npx skills add graftdeck/graftdeck`.

For example, open a session with a test project attached and set `run: true`. Wait for `session_wait` to report `ready` and for the app to open. Read the screen with `device_snapshot` and pass an element reference to `device_tap`. Then rerun the app, run the tests, and release the device.

```text
session_open → session_wait → device_snapshot → device_tap
             → session_run → session_test → session_close
```

[Agent setup and tool reference](docs/AGENTS.md) · [GitHub Actions example](docs/AGENTS.md#github-actions)

## Built on

| Project | What Graftdeck uses it for | License |
| --- | --- | --- |
| [x86sim](https://github.com/x86sim/x86sim) | iOS simulators, ready devices, builds, live screens, and device tools over its CLI, serve API, and MCP server. | GPL-3.0-or-later |
| x86sim’s foundations | [Darling](https://github.com/darlinghq/darling) for macOS userland, [dynarmic](https://github.com/azahar-emu/dynarmic) for ARM translation, [metal2vulkan](https://github.com/steelbrain/metal2vulkan) for Metal on Vulkan, [omarchy-apple-dev](https://github.com/joshuaswarren/omarchy-apple-dev) and [xtool](https://github.com/xtool-org/xtool) for the app toolchain, and [rcodesign](https://github.com/indygreg/apple-platform-rs) for signing. [Full x86sim credits](https://github.com/x86sim/x86sim#license-and-credits) | See upstream projects |
| [Android Cuttlefish](https://github.com/google/android-cuttlefish) | The default Android engine. Graftdeck manages AOSP virtual devices via `cvd`, with [crosvm](https://crosvm.dev) and images from [Google’s Android CI](https://ci.android.com). | Apache-2.0 |
| [Google’s Android Emulator](docs/INSTALL.md#android-emulator-optional-engine) | Optional engine for standard Android Virtual Devices, including Google Play images. The operator installs the SDK, Emulator, platform tools, and images and accepts the SDK license. | Android SDK License |
| [Android platform tools](https://developer.android.com/tools/releases/platform-tools) | `adb` for app installs, logs, and input. Graftdeck also uses Android’s `uiautomator` for UI snapshots and `screenrecord` as a streaming fallback. | Apache-2.0 (ADB source) |
| [scrcpy](https://github.com/Genymobile/scrcpy) | The device server for Android live video and input. | Apache-2.0 |
| [WebDriverAgent](https://github.com/appium/WebDriverAgent) | The on-device server Appium sessions drive on iPhones, built with x86sim. Downloaded at runtime (npm `appium-webdriveragent`, pinned version and digest), not shipped. | BSD-3-Clause |
| [Appium UiAutomator2 server](https://github.com/appium/appium-uiautomator2-server) | The on-device server Appium sessions drive on Android devices. Downloaded at runtime (npm `appium-uiautomator2-server`, pinned version and digest), not shipped. | Apache-2.0 |
| [Maestro](https://github.com/mobile-dev-inc/maestro) | Optional: runs Maestro flows against an Android session's device (`backend.android.maestro`). The operator installs it; it is not shipped. | Apache-2.0 |
| [xnulinux](docs/INSTALL.md#xnulinux-experimental) | An experimental engine that runs macOS and Xcode on arm64 Linux. | See upstream project |
| [vmapple-cli](https://github.com/Lakr233/vmapple-cli) | Optional: boots xnulinux's hosted macOS under KVM (experimental). Graftdeck runs it on the Linux host; it is not shipped. | MIT |
| [FEX-Emu](https://github.com/FEX-Emu/FEX) and [Lima](https://github.com/lima-vm/lima) | The experimental setup for running x86sim on arm64 through translation in a Linux VM. | MIT and Apache-2.0, respectively |
| [Model Context Protocol](https://modelcontextprotocol.io) | The agent interface over Streamable HTTP or local stdio, with OAuth 2.1 for browser sign-in. | Open specification |

## Engines and requirements

| Engine | Host and requirements |
| --- | --- |
| x86sim | x86-64 Linux or Windows with WSL2. Ubuntu 24.04 is the documented source-build setup. Allow 16 GB RAM and 60 GB free disk as a starting point. Bring your own Xcode and install an iOS runtime. A Vulkan GPU is optional. |
| Android Cuttlefish | x86-64 Debian or Ubuntu, or Windows 11 with WSL2. Requires read/write access to `/dev/kvm`. The default device uses 4 GB RAM and 2 vCPUs. |
| Google’s Android Emulator | Linux engine host, including WSL2 with KVM. Supply your own licensed SDK, Emulator, platform tools, and system image. |
| xnulinux (experimental) | arm64 Linux with pointer authentication, 4 KiB pages, and the kernel at EL1. It requires a macOS system disk made on a Mac. |
| Physical Android phones (experimental) | Phones attached to the engine host over USB or paired Wi-Fi adb, each assigned to one organization. Requires `adb` on the engine host. |
| xnulinux on vmapple (experimental) | Bare-metal arm64 Linux 6.4+ with pointer authentication, a 16 KiB stage 1 granule, `/dev/kvm` and NVIDIA's Vulkan driver (tested upstream only on NVIDIA DGX Spark), with [vmapple-cli](https://github.com/Lakr233/vmapple-cli). |

Android source builds also need an SDK configured on the engine host and permission to run Gradle.

[Full host requirements](docs/INSTALL.md#requirements)

### Recommended system

| | Minimum | Recommended | Our test PC |
| --- | --- | --- | --- |
| Operating system | Windows 11 with WSL2, or x86-64 Ubuntu 24.04 | Same | Windows 11, WSL2 kernel 6.18 |
| CPU | x86-64 with 8 threads, virtualization on in the BIOS/UEFI | 12 cores or more | Ryzen 9 5900X, 12 cores / 24 threads |
| Memory | 16 GB | 32 GB, of which WSL2 may use 24 GB | 32 GB (WSL2 had its default half, 15.9 GB, for the timings below and 23 GB for [Tested apps](#tested-apps)) |
| Free disk | 60 GB on an SSD | 100 GB or more on an NVMe SSD | NVMe SSD |
| GPU | Not needed: simulators draw on the CPU | A Vulkan 1.3 GPU on native Linux | RTX 4070 (not used under WSL2) |

On Windows, WSL2 gives Linux half of the PC's memory by default. With 24 GB or more, the installer raises that limit
to all but 8 GB (`-WslMemoryGB` changes it). Each ready or running device needs memory of its own: about 3.5 GB per
iPhone and 3.5 GB per Android device (Google's Emulator used 3.1–3.5 GB), plus about 6 GB for the host. The installer sizes the ready-device pools from what
is left. A source build next to a running iPhone simulator can take up to 14 GB. The Windows installer also turns on KSM
unless you choose otherwise (`-Ksm off`), so idle pool iPhones share their identical memory pages: three of them used
25 % less memory with it. Leave it off when organizations that do not trust each other share the host
([Shared device memory](docs/INSTALL.md#shared-device-memory-ksm)).

### Performance on WSL2

Measured on 12 Dec 2026 on the test PC above, with 15.9 GB available to WSL2; rows with another date say so.

| Operation | Measured time | Comparison |
| --- | ---: | --- |
| Android session open to ready | 0.27 s from the pool | 39–46 s cold |
| Android session on Google's Emulator open to ready (13 Dec, 23 GB) | 0.19 s from the pool (2.4 s at the MCP client over an SSH tunnel) | 31–37 s with no pool |
| iPhone session open to ready (30 Dec, 23 GB, x86sim 0.23.0) | 0.64–0.89 s from the pool, seven opens (median 0.66 s; v0.9.0 0.84–1.33 s, median 0.87 s) | 82 s cold |
| Next iPhone session immediately after the first | 18 s | Waited for the roughly 3 s device reset and avoided a cold boot |
| HelloWorld build | 1.0–1.8 s incremental | 5.1 s cold |
| **Run again** with an unchanged app | 9.3 s with installation skipped | 35–52 s before install skipping |
| 8 agents opening at once: 4 iPhones and 4 Android devices on Google's Emulator (14 Dec, 23 GB, v0.9.0-rc.10) | 2.0 s for the three from the pools | 103–105 s for two cold Emulators and 193–196 s for two cold iPhones booting together; the third cold Emulator waited for the iPhones' memory and was ready after 303 s; none refused, no out-of-memory kill (rc.9 started all five at once: 103–105 s and 221–223 s) |

The installer sized the pools from available memory and finished with `Ready: 1 iPhone(s) and 1 Android device(s) waiting.` A rerun on the configured host took about four minutes.

The iOS screen rendered on the CPU at about 24 frames per second while paging. x86sim 0.23.0 still found no usable GPU in WSL2 on this PC (29 Dec 2026) and drew on its CPU renderer.

An Android device boots in 55–56 s at any of its screen sizes, uses about 200 % CPU for the first minutes after boot
and 11–14 % at rest after six minutes. Opening Settings then takes 1.2–1.7 s. The pools hide the boot: a ready device
has already booted. With [snapshot reset](docs/INSTALL.md#6b-android-cuttlefish) (on by default), a released Cuttlefish device comes
back from its snapshot in 12.6–16.0 s instead of booting again (13 Dec 2026, 23 GB for WSL2), also after a restart of
WSL.

### Tested apps

Run on the test PC with Graftdeck 0.9.0-rc.4 and the development builds up to 0.9.0-rc.7 (12–14 Dec 2026), with
23 GB available to WSL2.

| App | Device | Result |
| --- | --- | --- |
| A large SwiftUI production app (Firebase, RevenueCat, test plans) | iPhone 17 Pro | Cold build 237 s; **Run again** 64 s with the install skipped; its unit tests 16/16 |
| The same app | iPad Pro 11-inch (M5) | Build 163 s, app opens |
| The same app | Apple TV 4K, tvOS 27.2 | Build 126 s, app opens. Its tvOS test plan had passed 734 tests when our test script's own 40-minute time limit closed the call and stopped the run; that run reported 0/0, which led to the fix below |
| The same app, its full iPhone test plan | iPhone 17 Pro | A run whose call was closed after 8 minutes kept the tests that had finished: 1,219 passed, 1 failed, 2 skipped, marked partial |
| React Native 0.89 with Hermes | iPhone | Metro starts for the device and the app runs; its log (5,011 lines) stays with the session |
| Flutter counter app | iPhone | Runs and answers taps |
| Google's architecture-samples (two Gradle modules) | Cuttlefish, Android 17 | Builds and runs |
| The same app | Google's Emulator, API 35 Google Play image | Builds and runs; 38/38 instrumented tests in 2 min 19 s, then 1 min 13 s. With Gradle's build cache the app builds in 33–40 s after its build output is deleted and 6.6–8.3 s incrementally; install 1.3–1.7 s, launch 4.9–5.1 s |
| Graftdeck's HelloWorld example, driven by a Paperclip agent (Claude Code) | iPhone 17 Pro | The agent uploaded it, got a pool device ready in 3–7 s by its own count, built it in 4.7 s, saw "Hello, World!" in a screenshot and closed the session |
| HelloWorld | xnulinux on an arm64 lab host | Builds, installs and opens; the hosted macOS (8 GB, no swap) then ended the simulator |
| HelloWorld's sign-in form | iPhone | A team secret typed into its SwiftUI password field stayed out of the timeline, snapshots and log; the session, exported as a test, replayed on a new session |
| HelloAgent, one recorded test on both at once (30 Dec) | iPhone 17 Pro and Google's Emulator, API 35 | Recorded on the iPhone, passed on both; a device brought out of step failed with its error and screen, and passed alone after it was put right. In 3 of 42 runs the iPhone lost the tap right after the app's launch: x86sim answered that it had tapped, the app showed no change. The cause is not known yet; a failed step shows what the step before it answered. Once a freshly booted Emulator covered the app with Android's own "Bluetooth keeps stopping" window, and the run stopped there with its screenshot |
| [HelloAndroid](examples/HelloAndroid/README.md) | Cuttlefish, Android 17 | Instrumented tests 2/2; a test that fails once came back as `flaky` with `retry_failed`; a secret went only into the password field |
| The large SwiftUI app's unit tests with `record: true` | iPhone | 16/16 and a 150 s video of the run |

## Security model

- **Organization and session access.** The panel and MCP scope sessions, app uploads, and saved states to the current organization. Viewers can watch. Developers drive their own sessions, and organization admins can drive their team’s sessions.
- **Device resets.** Cuttlefish restores a released pool device from the snapshot of its first boot (or destroys it and starts a fresh one when `snapshot_reset` is off): on the test host the session's app, its files and a setting it changed were gone afterwards, adbd ran as its own user and the clock was the host's. A session's calls stop at the device once its release begins. The default x86sim pool reset removes session apps on a confirmed single-organization installation and can leave other device data in place. Graftdeck uses an erase for multi-organization or unconfirmed use.
- **Shared device memory.** With KSM on, x86sim's pool devices share identical memory pages, about a quarter less memory for idle iPhones. The pages are shared across organizations, so code in one organization's device could learn by timing what another's holds: the Windows installer's `-Ksm on|off` and the commands in **Engines** set it, and Engines warns when more than one organization shares the devices while it is on. [Shared device memory](docs/INSTALL.md#shared-device-memory-ksm)
- **Agent credentials and permissions.** Personal and agent tokens expire and can be revoked. Agents can build, test, and drive devices when their role permits it. Graftdeck limits forwarded tools to the session’s device and blocks x86sim device deletion by default. Backend shell execution is off by default and requires an installation admin when enabled.
- **Build host permissions.** Source builds run with the engine host account’s permissions. See the [deployment guidance for teams](docs/INSTALL.md#security).

### Apple's software and terms

Bring your own Xcode and review the terms that apply to your host. The operator handles Apple and Google license acceptance. [Apple software and third-party terms](docs/INSTALL.md#licences)

## Documentation

| Guide | Covers |
| --- | --- |
| [Step-by-step guides](docs/guide/README.md) | Getting started, running on a server, Xcode, iOS versions, Android, connecting agents, logs; the panel's **Docs** page and the [guide site](https://graftdeck.github.io/graftdeck/) show the same guides, built from these files |
| [Installation](docs/INSTALL.md) | Host setup, engine configuration, remote access, updates, and backups |
| [Agent guide](docs/AGENTS.md) | MCP clients, authorization, tools, and test workflows |
| [Panel API](docs/API.md) | HTTP endpoints, permissions, sessions, and test results |
| [Architecture](docs/ARCHITECTURE.md) | Components, session lifecycle, and access controls |
| [Example configuration](config/graftdeck.example.json) | Settings for the panel, engines, pools, and sessions |
| [Releasing](docs/RELEASING.md) | Versions, the changelog, and how a release is made |
| [Changelog](CHANGELOG.md) | Notable changes in each release |
| [agent-device provider](integrations/agent-device/README.md) | Using Graftdeck devices from agent-device: configuration, what maps to what, known gaps |

## Status and known limitations

- **Experimental, before 1.0.** Settings, the panel API and the MCP tools may change between releases; the
  [changelog](CHANGELOG.md) says what changed. End-to-end Windows validation covered one Windows 11 WSL2 host. On that host, Codex CLI opened sessions, read the screen as text, and tapped elements by reference on both platforms, and a Claude Code agent in [Paperclip](https://github.com/paperclipai/paperclip) uploaded, built and ran an app on an iPhone.
- **Android Emulator.** Verified on the WSL2 host with a real SDK and the API 35 Google Play image: an app with two
  Gradle modules built, ran and passed its 38 instrumented tests. With a ready-device pool a session was ready in
  0.19 s.
- **Android Cuttlefish.** Snapshot reset verified on the WSL2 host: restores after a session, after a restart of WSL
  and for a session that found no ready device, the clock set each time, the live screen and touch working. After a
  session closed, an app it had installed, its files and a setting it changed were gone from the restored device, and
  its live-screen link answered 404. On the
  Android 17 image, instrumented tests built with an older Espresso fail with `NoSuchMethodException:
  android.hardware.input.InputManager.getInstance`; the same tests passed on the Emulator's API 35 image.
- **iOS tests run on one simulator.** xcodebuild's parallel testing did not start a single test in 14 minutes on
  x86sim, so Graftdeck keeps it off.
- **Apple platforms.** iPhone, iPad and Apple TV sessions ran a real app on the WSL2 host. Apple Watch and Vision Pro
  builds are covered by automated tests only; their runtimes were not installed on a test host.
- **Test runs that end early.** A test run stops when the call that started it is closed (its client cancels it or
  reaches its own time limit). Its result keeps the tests that had finished, marked `partial`; the rest did not run.
- **Installation from nothing.** The v0.9.0-rc.10 candidate's Windows installer ran on a clean WSL2 distro of
  the test PC with Google's Emulator (14 Dec 2026): 33 minutes to two ready iPhones and a ready Android 16 device,
  Xcode and the iOS runtime included, with only `android-sdk-license` recorded in the new SDK. An iOS-only clean
  install (13 Dec) took 30 minutes, and HelloWorld then ran on a pool device ready in 2.0 s.
- **Engine switch and removal.** The switch from Cuttlefish to the Emulator ran on the WSL2 host (12 Dec 2026); turning
  the ready-device pool back on after a switch, and removal, are covered by automated tests only.
- **Device isolation.** Checked live on the Windows test PC (14 Dec 2026): an iOS live view open in a browser lost its
  stream about one second after its session closed, every reconnect was refused, and when the next session took the
  same pool iPhone, the old link answered 403 while the new session's link showed the phone.
- **Saved device states.** Verified on the WSL2 host (save 109 s with a 1.5 GB copy; a session from the state 146 s with the app installed). Opening from a state is a cold boot; one earlier save failed for a reason the logs did not yet capture.
- **Experimental hosts.** xnulinux and x86sim on arm64 through FEX are experimental. A hosted macOS with 8 GB and no
  swap ended its stock simulator during builds; with `backend.xnulinux.simslim` the simulator stayed up and used
  632–716 MB ([xnulinux](docs/INSTALL.md#xnulinux-experimental)).
- **Ubuntu 26.04.** The installation guide records a toolchain blocker for x86sim source builds. [Build prerequisites](docs/INSTALL.md#building-from-source-on-ubuntu-2404)
- **Not yet tried for real.** Physical Android phones, xnulinux on vmapple, CI sign-in from a real GitHub Actions job,
  pull request previews and the agent-device provider inside agent-device are covered by automated tests against
  stand-ins only. The **Team › CI sign-in** and **Team › Secrets** pages were used in a browser (a rule and a secret
  added, listed and deleted; the secret's value appeared nowhere in the page).
- **New in v0.9.0-rc.9 and rc.10.** Checked live on the Windows test PC (14 Dec 2026): a clean install that asks the
  Android licence question (rc.9: 33 minutes to two iPhones and an Android 16 device ready; it accepted every pending
  SDK licence, which rc.10 fixes); the installer and Platforms on an SDK whose command-line tools are Google's Android
  CLI (the installer added tools 22.0 beside them, Platforms then installed the Android 16 Google Play image in 34 s,
  a session on it was ready in 55 s, and the SDK still held only `android-sdk-license`); the Logs pane following the
  app in front on iOS and Android (debug lines included); the admin tools over MCP; an iPhone's sound in the viewer;
  Android's sound with the device playing ringtones (Opus packets of 70–165 bytes on average against 3 bytes in
  silence); devices of the previous Android engine stopped after the switch; and 8 agents at once (see Performance).
  The Windows installer's tests run on a Windows CI runner. Also live on the same PC: an iPhone open closed while
  x86sim's pool grant was still in flight returned the iPhone at once (`pool.take_recovered`), and after an engine
  switch a Cuttlefish group with this installation's name prefix but none of its records stayed while one of its own
  older groups was stopped (`android.retire.unowned`, `android.retire.legacy`; real cvd 1.57.15, one controller).
- **Screen recording.** `session_record` records x86sim sessions only; on Android it answers that screen recording is
  not available. The live view in the browser works on both.
- **Maestro.** Twice, right after a session opened on Cuttlefish, Maestro reported the session's device as not
  connected; five runs right after an open on the Emulator did not show it. Graftdeck tries once more and logs
  `android.maestro_device_missing` with adb's device list and the end of Maestro's debug log; the cause is not known
  yet.
- **Release files.** From v0.9.0-rc.8, each release's `SHA256SUMS` is signed with the Graftdeck release key, and the
  installers and `graftdeck update` install nothing without that signature ([SECURITY.md](SECURITY.md#release-signatures));
  each release also carries GitHub build provenance (`gh attestation verify graftdeck-linux-amd64 --repo
  graftdeck/graftdeck`). v0.9.0-rc.1 to v0.9.0-rc.7 are unsigned, and their own `graftdeck update` checks only the
  binary's checksum when it moves onto a signed release; reinstall with a signed release's installer to have the
  signature checked from the start.

## Contributing

Contributions are welcome. [CONTRIBUTING.md](CONTRIBUTING.md) explains the setup, the rules every pull request
follows, and how review and merging work; `bash scripts/check.sh` runs the same checks as CI. Ask questions in
[Discussions](https://github.com/graftdeck/graftdeck/discussions) ([SUPPORT.md](SUPPORT.md)), follow the
[Code of Conduct](CODE_OF_CONDUCT.md), and report security problems privately ([SECURITY.md](SECURITY.md)).

## License

Graftdeck is licensed under the [Apache License 2.0](LICENSE); keep the [NOTICE](NOTICE) with it. The projects it builds on keep their own licences (see [Built on](#built-on)).
