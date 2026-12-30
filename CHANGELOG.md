# Changelog

All notable changes to Graftdeck are listed here. The format follows [Keep a Changelog](https://keepachangelog.com),
and versions follow [Semantic Versioning](https://semver.org). Each release on GitHub also lists every merged pull
request. [docs/RELEASING.md](docs/RELEASING.md) explains how this file is used. Each version opens with a
`Headline:` line, which becomes the release's title, and a short summary.

## [Unreleased]

## [0.10.1] - 2026-12-30

Headline: The first tap after an iPhone app opens is no longer lost

Two fixes for tests and agents: an iPhone's first tap after a launch reaches the app, and Android's Bluetooth no longer
crashes in an isolated Emulator. Existing settings, API, MCP tools and stored data keep working.

### Fixed

- **An iPhone no longer loses the first tap after an app opens.** While iOS still ran the app's opening animation, its
  home screen took the touch, though the button was on the screen and the engine answered "tapped". The first touch
  after a launch now waits until the app is up and the screen stands still, at most 5 seconds after the launch; the
  launch itself and every later touch are as fast as before. In our test the wait was 1.7 seconds in the median and 2.8
  at most. This holds for agents' taps, batches, recorded tests and WebDriver, not yet for an app opened through a link
  or for a person's own touches in the panel.
- **Bluetooth works in an isolated Android Emulator** and no longer crashes in every boot, which could put Android's
  "Bluetooth keeps stopping" over the app. Graftdeck had given the Emulator and its virtual radio different meeting
  points; each device now has a folder of its own for that.

## [0.10.0] - 2026-12-30

Headline: One test on an iPhone and an Android device at once

Two running devices side by side in the panel, and one recorded test on both at the same time, compared step by step.
Existing settings, API, MCP tools and stored data keep working.

### Added

- **The same test on an iPhone and an Android device, at the same time.** **Devices › Side by side** shows two running
  devices next to each other, both usable, and **Run on both** plays what was recorded on one of them (or a Graftdeck
  replay file) on both. The result fills step by step with each device's time and marks the steps they did not agree
  on; a failed device shows its error and its screen, and **Run again on …** repeats only that one. A script recorded on
  one platform is adapted to the other: its own app becomes each session's app, elements are found by the name of their
  id or by their label, and a launch starts the app from the beginning on both. A step that only one platform's screen
  can take (a tap on a bare point) is named before any device is touched. Agents use `session_replay_together` (up to 8
  sessions), other clients `POST /api/together`. The idea comes from mobile-runner's `run_matrix`
  (nassim-arifette/mobile-runner).

### Changed

- **A failed replay step says what the step before it answered** (`failed.before`): an engine's tap answers with the
  screen it left, so a tap that did nothing shows.

## [0.9.1] - 2026-12-30

Headline: Faster pool iPhones, and the whole phone in view

A small release after 0.9.0: a pool iPhone is ready in about two thirds of a second, a device's page shows the whole
phone again, and the README has a new demo with **Take over**.

### Changed

- **An iPhone from the ready pool opens faster:** 0.66 s instead of 0.87 s on the test PC (medians of seven opens).
  Opening one asked x86sim four times for the same folder, about 60 ms each time; Graftdeck now asks once and still
  checks the folder itself on every use.

### Fixed

- **The whole phone is visible on a device's page.** With the **Take over** button the header needs two lines in many
  windows, and the page still left room for one, so the bottom of the screen was cut off.
- **`install.ps1 -DryRun` shows the whole plan on a PC with little free disk.** It warns that a real run would stop;
  before, the dry run itself stopped there.

## [0.9.0] - 2026-12-29

Headline: First public release: ready device pools, MCP for agents, guided engines

The first public release, after fifteen release candidates. iPhone and Android devices open in about a second from
ready pools, agents drive them over MCP with the screen as text, a person can take a device over from an agent, teams
share them from the panel, and engines are added, switched and removed with guidance. Graftdeck is experimental:
settings, the panel API and the MCP tools may still change before 1.0.

### Added

- **Take a device over from an agent.** **Take over** on a device's page keeps agents from acting on it: their taps,
  runs, tests, app actions, WebDriver commands, new control links and `session_close` are refused with who has the device
  and until when, and a device tool that was running stops, a batch after the step under way. They can still read the
  screen and the logs, and `session_wait` returns once the person presses **Hand back**. The hold ends by itself after
  `session.takeover` (new setting, default `30m`), belongs to one person at a time, and is in the session's timeline
  with every refusal; a token can neither take a device over nor hand one back. API: `POST` and `DELETE /api/sessions/{id}/control`. The idea comes
  from mobile-runner (nassim-arifette/mobile-runner).
- **An Automation page in the panel.** Everything for running Appium and WebDriver tests in one place: the gateway's
  address, a ready snippet for Python, Java, WebdriverIO, Robot Framework, Appium Inspector or curl with the chosen
  platform and app, a test token made with one click, the WebDriver sessions running now (open, end), recent test runs
  and what the gateway serves on each platform. Its API: `GET /api/automation`, `/api/automation/sessions` (and
  `POST .../{id}/end`) and `/api/automation/runs`.
- **More test frameworks, each checked live.** New examples run the HelloAgent check through the gateway with the
  Appium Java client (`examples/HelloAgent/appium/java`), Robot Framework (`.../robot`) and a Selenium Grid 4 relay
  node (`.../grid`) on iPhones and Android, and Flutter integration tests, Patrol (`examples/HelloFlutter`) and Detox
  (`examples/HelloDetox`) on Android over `graftdeck adb`; all passed on the Windows test PC. The automation guide
  says how each connects (Grid needs the token in its relay URL; the Flutter demo turns Impeller off for the
  Emulator's software renderer).
- **Browser test tools can reach the WebDriver gateway.** `panel.webdriver_cors_origins` lets listed origins (such as
  the browser version of Appium Inspector) call `/wd/hub` with a token; off by default.
- **NFC on Android, without hardware.** `device_nfc_tag` presents an NDEF tag (text, URL, MIME, external records;
  writable or read-only) and reports its reads and the app's decoded writes; `device_nfc_apdu` sends APDUs to the app's
  `HostApduService`. On Cuttlefish (Android 15+) Graftdeck joins the virtual NFC radio (Casimir) as a reader or as a
  Type 4 tag, so the phone's own NFC stack does the rest; on Google's Android Emulator tags arrive as NFC intents
  through a small helper app Graftdeck installs, and the new `graftdeck-nfc` Android library (sdk/android) gives a
  debuggable app tag reads and writes. The same is in the panel (**NFC** on the device toolbar), the panel API and the
  WebDriver gateway (`mobile: nfcPresentTag`, `nfcRemoveTag`, `nfcStatus`, `nfcSendApdu`). The HelloNFC example shows
  each path. Checked live on the Windows test PC with Cuttlefish Android 17 and the Emulator (API 35). iOS NFC comes
  later.
- **Keep the app after an iOS Appium session.** The gateway passes `appium:shouldTerminateApp` and
  `appium:forceAppLaunch` to WebDriverAgent, so a test attached to a working session (`graftdeck:session`) can leave
  the app open, and with `forceAppLaunch: false` find it as the session left it. Checked live on x86sim: HelloAgent
  kept its process and its state ("Tapped 1 time") through a WebDriver session.
- **Test automation through MCP.** Agents set up and look after Appium testing: `webdriver_info` (the gateway's
  URLs, authentication, capabilities, server versions and the Appium commands it serves, from its own tables),
  `session_inspect` (elements with verified locators and page source, all of them, one by ref or those an Appium
  locator matches, since Android refs change with every snapshot), `session_locate` (check an Appium locator on
  the screen), `session_export_test format: "appium"` (a session as a Python Appium test), `webdriver_sessions` and
  `webdriver_end`. The agent skill and docs/AGENTS.md describe the loop.
- **Graftdeck as an Appium server and device farm.** Appium and W3C WebDriver clients point at the panel (`/wd/hub`,
  or `/` for Appium 2+) with a token. Each new session opens a pool device, builds or installs the app, starts
  Appium's own on-device server (WebDriverAgent on iPhones, built with x86sim; the UiAutomator2 server on Android,
  both downloaded at pinned versions and digests) and proxies the test's commands to it. Each command lands in the
  session's activity. See docs/guide/automation.md.
- **Inspect tab.** For whoever controls the session, the device page shows the screen's elements over a screenshot
  with their attributes, page source and ready locators for Appium, XCUITest, Espresso, UiAutomator and Maestro; taps
  and typing from it go through the device tools, and the session exports as a Maestro or Graftdeck test. Graftdeck's
  snapshot and Inspect also work on Android while an Appium session runs there.
- **Face ID, Touch ID and fingerprints.** A Biometrics menu on the device page, the `device_sim_biometric` tool (now
  also on Google's Android Emulator: it enrolls a fingerprint through Settings and touches the emulator's sensor) and
  Appium's `mobile: enrollBiometric`, `mobile: sendBiometricMatch` and `mobile: fingerprint`.
- **HelloAgent example.** The same small app for iPhone and Android with a tap counter, a biometric unlock, XCTest,
  a Maestro flow and Appium tests (Python and WebdriverIO) in examples/HelloAgent.
- **Choose an Android version when opening a device.** Google's Emulator discovers installed SDK images and keeps the
  configured default in the ready pool. Installation admins can install or remove additional images through Platforms
  or MCP, with SDK licence acceptance handled by the operator on the engine host.
- **Docs in the panel.** A Docs page in the menu shows step-by-step guides (docs/guide, the same files GitHub shows):
  getting started, running on a server, Xcode, iOS versions, Android, agents and logs. Each ends with prompts to copy
  into an agent ("Ask your agent"), and Platforms offers those prompts beside the work they do. New device links to
  where another iOS or Android version comes from: an admin to the page that adds it, anyone to the guide.
- **Sound from Android devices.** The Android live view has a Sound button too: scrcpy 5.1 forwards the device's
  sound as Opus (Android 11 and later) over the screen's own device-server session, and the browser plays it with
  WebCodecs (HTTPS or this machine); watch links hear it, and a device that cannot share its sound says so while its
  video goes on. `backend.android.scrcpy.audio` (`on`) can leave it out.
- **Sound from iOS devices.** The device viewer has a Sound button where the engine plays sound (x86sim 0.13: Opus
  through WebCodecs over HTTPS, PCM otherwise); watch-only links get it too. It is off until clicked, as browsers
  require.
- **Administer Graftdeck through MCP.** Agents with panel permissions can manage engines, Xcode, iOS runtimes,
  Android images, pre-translation, installation users and organizations, members, invitations and token revocation.
  Long operations return a job ID for `job_get`, with the same job log the panel shows.
- **The Logs pane follows the app in front.** Whichever app is in front, opened by Graftdeck, an agent or a tap on its
  icon, has its log followed by itself, every level (debug included); a line says when another app comes to the front
  or the same app starts again (a new process), and its earlier lines come first. Agents get the same:
  `session_app_log` without `bundle_id`, `GET /api/sessions/{id}/foreground` and `/applog?foreground=1`. It reads
  `x86sim app-state` and Android's `dumpsys activity` in the shapes x86sim 0.13.3 and Cuttlefish's Android 17 printed
  on the Windows test PC (14 Dec 2026), where x86sim lists the home screen (SpringBoard) as in front beside the app.
- **Cuttlefish devices come back from a snapshot.** With an Android pool, a device a session releases is restored from a
  snapshot of its first boot instead of being destroyed and booted again: ready in 12.6–16.0 s instead of 39–41 s at
  about two cores (Windows 11, WSL2), with its clock set to the host's; a session that finds no ready device gets a
  parked one back the same way, and after a restart of WSL the pool restores its devices too. In the end-to-end run
  after that last fix, ten iPhone and ten Android sessions passed every step and each Android session was ready in
  2.1–2.5 s (the run before it had two waiting 43–45 s, which the fix removed). On by default
  (`backend.android.snapshot_reset`); each pool slot keeps one snapshot about the size of the device's memory.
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
- **Google's Android Emulator** as an optional engine. On the WSL2 host with a real SDK and the API 35 Google Play
  image, Google's architecture-samples app built, ran and passed its 38 instrumented tests.
- **Export a session to share it.** A device's page downloads its activity, build and test logs, test results and
  Graftdeck's own log lines about it as one zip, with a README that summarises it; tokens, passwords, cookies, keys
  and e-mail addresses are masked, and screenshots and recordings are only listed. Admins export Graftdeck's log
  (Settings › Logs, with its filters). Build and test logs say what ran where and how it ended.
- **New code in the same session.** `session_run` takes an upload, so an agent's changed code builds incrementally
  on the same device, and `session_log` reads a build or test log.
- **Saved app logs.** On supported engines, app logs and available crash reports stay with the session in History
  and in its export zip.
- **React Native, Expo and Flutter apps on x86sim.** React Native and Expo builds start Metro for the device, and
  Engines says when Flutter's iOS files or React Native's tools are missing.
- **Apple TV, Apple Watch and Vision Pro simulators build for their own platform** on x86sim, for runs and tests.
- **`session_test` takes a target on Android** (`class`, `class#method` or a package), and a multi-module Gradle
  project runs the tests of the app's own module.
- **Engine settings can be changed** from an engine's page (`Settings` on Android and xnulinux), once nothing of it
  runs; before, only a hand edit of `graftdeck.json` could.
- **x86sim's pool devices share memory through KSM.** The Windows installer turns KSM on (`-NoKsm` leaves it off),
  and the Linux installer prints the command. Three idle iPhones used 3,229 MB without it and 2,407 MB with it on the
  Windows test PC. It scans 100 pages at a time, so merging starts after about 7 minutes; faster scanning slowed app
  launches in an Android Emulator on the same host while it merged. **Engines** shows whether KSM is on and how much is
  shared, with a warning when more than one organization shares the devices.
- **Slim simulators on xnulinux.** `backend.xnulinux.simslim` names [simslim](https://github.com/MobAI-App/simslim) in
  the hosted macOS, and every new simulator boots with about 170 background services off. In the 8 GB lab a stock
  simulator lost processes to jetsam and its CoreSimulator died during an install; slim, HelloWorld built in 15–19 s,
  installed and launched with no jetsam event, using 632–716 MB.

- **Physical Android phones (experimental).** `backend.android.engine: "physical"` leases phones attached to the
  engine host over USB or paired Wi-Fi adb, listed in `backend.android.phones` with their model and the one
  organization each belongs to: a phone is only ever leased to that organization's sessions. Boot checks the phone is
  online, is the configured phone (`ro.serialno`) and has booted; release uninstalls the apps the session installed
  (never one the phone had before), removes Graftdeck's scrcpy server and forwards, and frees the phone only once
  that worked. Engines lists every phone with its state and what to do (unauthorized, offline, no permissions, not
  attached). Not yet tried on a real phone.
- **xnulinux on vmapple (experimental).** `backend.xnulinux.host_mode: "vmapple"` runs the hosted macOS as QEMU's
  vmapple machine under KVM with [vmapple-cli](https://github.com/Lakr233/vmapple-cli): Graftdeck boots the guest
  for the first session that needs it, stops it cleanly from `POST /api/backends/{name}/hosted/stop` (never by
  killing QEMU), and shows `vmapple-cli doctor` and `probe` under Engines with fixes. `install.sh --backend xnulinux`
  also says whether the host can run it. Not yet tried on a vmapple-capable host.
- `graftdeck init` connects the AI agents on a machine to a Graftdeck panel: it finds Claude Code, Codex, Gemini CLI,
  VS Code and Cursor and writes the entry the panel's Connect an agent dialog shows into each one's user settings
  (`--client`, `--all`, `--url`, `--token-file` or `GRAFTDECK_TOKEN`, `--dry-run`, `--force`). JSON settings are merged,
  every changed file is backed up first, a different existing entry is replaced only with `--force`, and the token is
  never printed.
- An agent skill (`skills/graftdeck/SKILL.md`) that teaches the session loop, reading the screen as text, refs and
  labels, long calls, test results (partial runs included), saved states and Android differences. `graftdeck init
  --skill` installs it for Claude Code and Codex; `npx skills add graftdeck/graftdeck` installs it for other agents.
- Claude Code plugin and marketplace (`/plugin marketplace add graftdeck/graftdeck`, `/plugin install
  graftdeck@graftdeck`): the skill and the MCP server from `GRAFTDECK_URL` and `GRAFTDECK_TOKEN`. Codex plugin and
  marketplace with the skill (`codex plugin marketplace add graftdeck/graftdeck`).
- **agent-device provider.** `integrations/agent-device` is a provider plugin for
  [agent-device](https://github.com/callstack/agent-device): `agent-device connect graftdeck --platform ios|android`
  leases a Graftdeck session per agent-device lease (opened with `POST /api/sessions`, closed on release) and drives it
  through the MCP device tools: snapshot, press, long press, type, fill (iOS), scroll, back, home, screenshot, app
  launch and terminate, deep links and app install by upload. It needs an agent or personal token with the developer
  role; without one it stays dormant. Not on npm yet: `integrations/agent-device/scripts/build.sh` builds the package
  inside an agent-device checkout. Tested against a stand-in panel only; not yet built or run inside agent-device.
- **A session becomes a test.** Every device action an agent takes through Graftdeck (tap, long press, type, key,
  hardware button, swipe, scroll, scroll to, open link, wait for, expect, wait, app launch and stop) is recorded on its
  timeline event with what replays it in a new session: a ref is kept as the element's id, label and point.
  `session_export_test` (and `GET /api/sessions/{id}/test-export?format=graftdeck|maestro`) exports the session as a
  Graftdeck replay script or a Maestro flow; `session_replay` runs a replay script on a session's device through the
  device tools, waits up to `wait_s` for each step's element and answers every step's result, the first failure and a
  screenshot of it. On the Windows test PC an Android session's export replayed on a new session (launch, scroll, back),
  and an x86sim session's sign-in export replayed on a new session with its password given as a variable.
- **Android snapshots mark password fields** (`password`), as uiautomator reports them.
- **Android device tools match iOS.** Android sessions gain `device_long_press`, `device_scroll`, `device_scroll_to`,
  `device_wait_for`, `device_expect`, `device_wait`, `device_batch`, `device_press` (home, back, recents, power, volume,
  enter …), `device_screenshot` (crop, scale, JPEG), `device_screen_compare` (pixel diff against a baseline with
  tolerance, threshold, masks and a diff image), `device_sim_orientation`, `device_sim_location` (Android Emulator
  only), `device_app_clear_data` and `device_app_logs` (crash and ANR reports from Android's dropbox, plus the app's
  log). They take the same names and arguments as the iOS tools. Element targets work as on iOS: a ref,
  `id:<resource-id>` or label text.
- **MCP 2026-07-28.** A client that speaks the stateless revision (Claude Code 2.1.319 did against the Windows test PC's
  panel on 14 Dec 2026: `server/discover`, then `status` without `initialize`) is served without `initialize` or a
  session: `server/discover`, the protocol version and client in each request, and a `resultType` on each result.
  Clients of 2025-11-25 and earlier are served as before (Codex 0.177.1 started with `initialize` and its `status` call
  worked the same day).
- **Long calls as tasks.** A 2026-07-28 client that supports the tasks extension gets `session_run`, `session_test`,
  `session_wait` and `state_save` back at once as a task and polls `tasks/get` for the result; the work goes on if the
  connection drops, `tasks/cancel` stops it, and a finished task's result is kept for an hour, readable only by the
  token that started it. Tested with a local client; Claude Code 2.1.319 and Codex 0.177.1 did not ask for tasks in the
  live check.
- **Cancelling a call over stdio.** `notifications/cancelled` now stops the call it names (a test run keeps the tests
  that finished) instead of being ignored.
- **CI sign-in without a stored token.** An organization admin trusts a GitHub repository (optionally one ref,
  environment or workflow, `*` at the end of a ref or workflow for a prefix) with a role (viewer or developer) and a
  maximum token lifetime; a GitHub Actions job of that repository exchanges its OIDC ID token at `POST /oauth/ci/github` for a short-lived agent
  token of that organization. Graftdeck checks the token itself (RS256 against GitHub's published keys, issuer,
  audience, expiry). The GitHub Action signs in this way when `agent-token` is empty and the job has
  `permissions: id-token: write`. Tested against a local OIDC issuer; not yet run from a real GitHub Actions job.
- **Pull request previews.** The GitHub Action's `preview: true` builds and launches the pull request's app, makes an
  expiring live link to its screen (watch only by default, `preview-access: touch` for touch and keys) and posts or
  updates one comment on the pull request with the link and its expiry. Not yet run on a real pull request.
- **Secrets for agents.** Organization admins store named secrets (passwords, API keys) in an encrypted vault (`PUT
  /api/org/secrets/{name}`); agents type them into a device with `device_type_secret {session, name, target?}` (only
  into a password field: iOS `securefield`, Android `password`) and list their names with `secrets_list`. Agents never
  see a value: the answer and the timeline say "typed secret NAME". On the Windows test PC (14 Dec) a secret went into
  the HelloWorld (SwiftUI) and HelloAndroid password fields and was in neither the timeline, a snapshot nor the log.
- **Maestro flows on Android.** `session_test {flow, env, app}` runs a Maestro flow file or folder of the upload or
  project with `maestro test` against the session's device, with the flow's variables kept out of the test log, and
  reads its JUnit report and screenshots. It needs `backend.android.maestro` and the source-build permission (a flow's
  scripts run on the engine host). On the Windows test PC (Maestro 2.13.0, Cuttlefish) a passing flow that typed a
  variable and a failing flow with its message and screenshot came back as test results, and the variable was not in
  the log. Known issue: twice, right after a session opened, Maestro said the device was not connected; Graftdeck now
  tries once more and logs `android.maestro_device_missing`, and the cause is not known yet.
- **A video of every test run on request.** `session_test {record: true}` records the screen during the run and keeps
  `video.mp4` with the results (x86sim; Android has no recorder yet). A real app's 16 unit tests on x86sim gave a 150 s
  video.
- **Android environment tools.** `device_sim_ui` (dark mode, text size), `device_sim_privacy` (grant, revoke, reset
  permissions), `device_sim_locale`, `device_sim_timezone` and `device_sim_shake` (Emulator) with x86sim's names and
  arguments.
- **Panel pages for CI sign-in and secrets.** Team › CI sign-in manages GitHub Actions trust rules and Team › Secrets
  stores secrets for agents; the xnulinux macOS tab can stop a vmapple guest. Covered by the panel's script tests; not
  yet used in a browser.
- **Prometheus metrics.** `GET /metrics` (`panel.metrics`: off, local or token) reports sessions, pools, engine health
  and the process; no organization, session or user is a label.
- **Examples for live checks.** HelloWorld has a sign-in form with a password field, and HelloAndroid is a minimal
  Android app with the same form, instrumented tests and a test that fails once on demand to show `retry_failed`.
- **Your own adb on a session's Android device.** `graftdeck adb SESSION` opens a local port that tunnels through the
  panel (`POST /api/sessions/{id}/adb`) to the device, for Android Studio, `adb reverse`, Appium or Maestro. Only a
  token that may drive the session gets a tunnel. The panel checks the lease again once it has connected, checks the
  caller's token or sign-in and role every second (a revoked or expired one ends the tunnel), and closes the session's
  tunnels before its device is released. An engine reached over ssh gets no tunnel (its loopback is not the panel's). On
  the Windows test PC (Cuttlefish, 14 Dec 2026) a separate adb connected through it and ran `shell`, `screencap` and
  `adb reverse` while Graftdeck's own tools kept working, and the device went offline when the session closed. Not yet
  tried with Google's Emulator engine.
- **Flaky tests are retried and reported.** `session_test` and `POST /api/sessions/{id}/test` take `retry_failed` (0–3),
  and the GitHub Action `retry-failed`: each failed test runs again alone, and one that passes on a retry counts as
  passed and is listed under `retries` and `flaky`. On the Windows test PC (14 Dec) HelloAndroid's once-failing test
  came back as `flaky: 1` with no failure.

### Changed

- **Agents learn what NFC an engine supports from the answer.** `device_nfc_tag` (MCP and the WebDriver gateway's
  `mobile: nfc*`) now answers `supported` (`tag`, `apdu`, `tag_io`) and a `note`, as the panel's status does, so an
  agent need not find out by a failed call.
- **No installation-wide cap of two sessions.** `session.max_concurrent` now defaults to `0` (no cap of its own):
  how many agents work at once is up to the engines' room (x86sim's memory and load checks, Android's automatic
  capacity) and each organization's `live_sessions`. The old default of `2` held every installation to two sessions
  at once, whatever its size. Set a number to cap it again.
- **Sessions wait for room.** Android, x86sim and organization limits leave opens in `preparing` with queue status. Android sizes cold starts from host memory and load by default, with an eight-instance ceiling. Agents can cap the wait with `session_open.wait_s`.
- **Google's Android Emulator is the installers' first choice for Android.** After SDK licence consent, Windows
  and Linux install the Google Play image and enable the Emulator with ready devices when memory allows. Declining
  selects Cuttlefish. Unattended installs can select either engine or skip Android. The consent covers Google's
  Android SDK licence only: the installer accepts just the licences the Emulator, platform-tools and the system image
  ask for, and stops when one of them is another licence. v0.9.0-rc.9's installer ran `sdkmanager --licenses`, which
  on a new SDK also accepted every other pending licence (Google TV, XR, preview and MIPS image licences); delete the
  files other than `android-sdk-license` in `~/Android/Sdk/licenses` if you did not mean to accept them.
- **Releases from before signing.** v0.9.0-rc.1 to v0.9.0-rc.7 have no `SHA256SUMS.sig`; a current `graftdeck update`
  or installer refuses them. Those versions' own `graftdeck update` still updates onto a signed release (tried from
  v0.9.0-rc.7). To install files you checked yourself, `graftdeck update --url file:///PATH/TO/FOLDER` reads a release
  folder on this machine.
- `initialize` also negotiates MCP 2025-11-25 and offers it to a client asking for a revision Graftdeck does not know
  (before: 2025-06-18).
- **Android `device_tap` takes `id:` and label targets** (as well as refs), plus `hold_ms` (500 or more is a long
  press). **Android `device_type`** takes `target` (tapped first) and `submit` (Enter after). **Android
  `device_swipe`** also takes `direction` and `ms`. Android `device_type` refuses iOS's `clear` and `keys`, and
  `device_key` refuses `hold_ms` and `action` down/up, instead of ignoring them. The Android snapshot now marks
  selected elements (`selected`).
- **Unused sessions close.** A ready session nobody used for `session.idle_timeout` (2 h: no tool call, run, test,
  app action, or live screen opened or renewed) is now closed and its device released, and so is one open longer than
  `session.max_lifetime` (12 h, `"0"` turns it off), unless a build or test run is still going. Before, only sessions
  stuck opening or closing were reaped and `max_lifetime` was never read, so the device of an agent that went away
  without `session_close` stayed taken until someone closed it.
- **Android devices count 3.5 GiB in the pool estimate** (was 3 GiB): Google's Emulator used 3.1–3.5 GB on the test
  PC. The installers' automatic pool sizing and the Engines estimate use it.
- **Switching the Android engine keeps a ready device.** The switch needs the pool at 0; it now sets it back to one
  when the memory estimate has room, so sessions on the new engine do not boot their device first.
- **Xcode projects build with their scheme's own build configuration**, as Xcode's Run does (for example
  `Development`), instead of x86sim's fixed `Debug`, which apps with their own configuration names do not have. Tests
  use the same build folder, so a test after a run does not compile everything again. XcodeGen, Tuist, Carthage and the
  other project kinds still build with `x86sim dev build`.
- **Android source builds use Gradle's build cache** (`--build-cache`): a project built before on the engine host
  rebuilds from cached task outputs. A clean build of Google's architecture-samples took 13.8 s instead of 33.8 s
  (Windows 11 test PC, WSL2).
- **x86sim 0.23.0** is the default engine release (the release candidates ended on 0.13.3). On the Windows test PC
  (29 Dec 2026) the HelloAgent example built, ran and was tapped on it, its three unit tests passed, the Appium and
  Face ID checks passed (nine of nine matches at the first try), and a recording and a saved device with its restore
  worked. An existing installation keeps the x86sim it has until you update it (docs/INSTALL.md, Updates).
- **x86sim's flow tools are not offered to agents.** `flow_run`, `flow_shrink` and `flow_record` (x86sim 0.19 and newer)
  can run a shell command on the host and restore saved states of the whole engine, so they stay out whatever
  `backend.x86sim.deny_tools` says. `device_wait` is new for agents, also as a step of `device_batch`.
- **Android live screens use the scrcpy 5.1 server** (its server protocol is the same as 5.0.1's). A missing pinned
  server file is now fetched in the background when the Android pool starts and when a live screen has to fall back
  to `screenrecord`, so a version change no longer leaves live screens on `screenrecord` until someone fetches it
  under Platforms. On the Windows test PC the first live screen after the update used scrcpy.

### Fixed

- **A device tool ends on the iPhone when its call ends.** When an agent left or cancelled a call, x86sim was not told: a
  long wait kept the iPhone busy for the next call, and a `device_batch` ran to its last step. Graftdeck now cancels the
  call in x86sim, and a batch stops after the step under way.
- **A device page's buttons stay in reach on a narrow window.** From about 1100 pixels down, Export, Full screen and Stop
  ran off the right edge; the row now wraps.
- **One broken pool iPhone no longer hides the pool.** x86sim marks a pool device whose re-clone failed as `broken` until
  the next refill makes it again; Graftdeck took that state for an invalid answer and reported no pool at all.
- **A new iPhone pool is Graftdeck's from its first minute.** Ownership was recorded only after `x86sim pool up`
  returned, so a fresh install of v0.9.0-rc.14 showed "Cannot verify x86sim template ownership. Drain the pool…" for
  the minutes the first members took to boot, and an up that ran past `up_timeout` would have left a pool no refill
  adopts. The template is now made and recorded first; a failed up keeps it, and the next refill boots the members.
- **Enough inotify instances for many devices.** Pool iPhones and Android devices take inotify instances from one
  limit per user (128 by default); on the Windows test PC two iPhones and an Android spare used 91, and a second
  distro's user manager then failed to start, so its Graftdeck never came up. The Windows installer now raises the
  limit to 1024 (`/etc/sysctl.d/60-graftdeck-inotify.conf`); the Linux installer prints the command.
- **A fresh install with a newer iOS runtime gets its iPhones.** With iOS 27.3 the newest runtime and Xcode 27.2, a
  zero-install on the Windows test PC ended with no iPhone: x86sim 0.13.3 picked iOS 27.2 for the pool and for
  pre-translation, and the failed pool was then refused as "in use". A new pool now uses the newest installed runtime
  that x86sim accepts for the model, an empty pool left by a failed start is made again, pre-translation names the
  pool's device, and the installers no longer say "iOS is installed" when no iPhone became ready: they print why.
- **A pool phone is reused, not erased, after each lease.** The cleanup added in this release read the template's apps
  with x86sim's `listapps`, which needs a running device; the template is off between refills, so the call gave up
  after 60 s, every release erased its phone and the next session booted a new one (163 s on the Windows test PC). The
  template's apps are now read from its bundle folder.
- **Android fingerprint enrollment reads the focused window again when it cannot be confirmed.** The published
  v0.9.0-rc.13 stopped one Emulator enrollment on the Windows test PC with "could not confirm Settings owns the focused
  window", at the focus check before an input after the first sensor touch; the window dump was not kept, so the cause
  is not known. The focus is now read again (up to 3 times) before the enrollment stops, a window of another app still
  stops it at once, and the log records the unconfirmed dump's focus lines (`android.biometric.focus_unknown`, or
  `android.biometric.focus_reread` when a later read confirmed it).
- **Android fingerprint enrollment reads the screen again after a failed read.** The Emulator's UiAutomator2 server
  answered HTTP 500 to the read after a sensor touch in 2 of 63 enrollments on the Windows test PC, and the enrollment
  stopped; why was not captured. It now reads the screen again (up to 3 times) before giving up and logs a rescued read
  (`android.biometric.reread`). HelloAgent's Appium test says which apps and texts were on screen when an element does
  not appear. Reads that stay failed are logged too (`android.biometric.reread_failed`), and a UiAutomator2 error now
  carries what the server said (its W3C error and message): on the published rc.15 all four reads after a touch failed
  with a bare HTTP 500, so the cause is still open.
- **Appium biometric commands say why Graftdeck refused, and engine errors count as failures.** On Cuttlefish (no
  fingerprint sensor) `mobile: fingerprint` answered only "device biometric command failed"; it now adds Graftdeck's
  reason, as MCP does. A biometric tool that the engine answered with an error (`isError`) was reported to the Appium
  client as success; it now fails.
- **A failed WebDriver close says why in the log.** The client still gets a plain 500; the server log now records the
  cause (`webdriver.close_failed`), including the automation server's HTTP status and the release error.
- **Face ID and Touch ID matches on x86sim wait for the prompt.** x86sim drops a match sent before its prompt is up:
  on the Windows test PC a match 2 s after the app's tap was dropped 4 of 4 times, and twice in five test runs the
  prompt then ended with the undocumented LocalAuthentication code -1000. Graftdeck now holds a `match` or `nomatch`
  (MCP, panel and the WebDriver gateway) until a snapshot shows the prompt, for up to 6 s, and logs the wait
  (`x86sim.biometric_prompt`). HelloAgent's iOS app shows the error's domain and description, and its Appium test taps
  unlock again after a failed prompt. The cause of -1000 inside x86sim is still open.
- **Before the first account, uploads and tokens say what to do.** On a fresh install the setup key opens sessions,
  but an upload (REST or MCP `upload_start`) failed with "no upload up_…" and a token with "organization not found".
  Both now say that Graftdeck has no organization yet and that the first account is made in the panel with the setup
  code.
- **Appium clients learn why a session was not created.** The gateway's "could not create a device automation
  session" now ends with Graftdeck's reason, such as an engine that does not build Android apps from source (upload an
  APK).
- An isolated Emulator gets the 2 MiB logcat buffer and auto-rotation it can no longer set itself.
- **Emulator NFC events no longer go missing on a busy device**, and NFC status stays bounded (64 events, repeated
  reads counted).
- The Android fingerprint wizard checks that the focused window belongs to Settings (package, uid, user), not just its
  title; isolated Emulators wait for their adb transport after registering; x86sim pool cleanup leaves time for the
  reset and keeps apps the pool's template has.

- **x86sim no longer restarts the app under test for each WebDriver session.** WebDriverAgent's UI target is now its
  own runner: x86sim installs the UI target at every test start, which restarted the session's app even with
  `appium:forceAppLaunch: false`.
- **A pool iPhone no longer keeps the previous session's app.** x86sim's `apps` reset removes only the apps installed
  during the lease it ends, so an app left behind once stayed installed, and running, on every later lease (seen on
  the Windows test PC: HelloAgent still running on a free member hours later). The release now uninstalls the lease's
  apps before returning the member, a take removes any user app an earlier lease left, and a member whose apps cannot
  be removed is erased.
- **Appium can read an iPhone's location.** WebDriverAgent gets "Always" location access when it starts; before, a
  location read failed with "location access for WebDriverAgent must be set to Always".
- **Android fingerprint enrollment only types into Settings.** The wizard checks the focused window before every PIN
  entry, key, tap and sensor touch and stops if another window came to the front; enroll and unenroll take the
  device's lock across processes. The lock PIN it sets is recorded (device, lease, emulator, Android user) before it
  is set, an interrupted `set-pin` is verified and rolled back, and after a restart `unenroll` clears only a PIN that
  record names, never an independently set 1111.
- A release that another process (such as `graftdeck down`) is running is no longer logged as a failed retry.

- **iOS tests run the scheme's test plan.** A test run without a scheme now tests the project's own scheme (named
  after the project, else the first), as a run builds it: without `-scheme`, x86sim tested every target once and left
  the plan's configurations out. On the Windows test PC a plan with two configurations ran both (4 passed, JUnit
  suites named after each configuration).
- **x86sim 0.13.3 keeps a project's dSYM setting in tests.** Graftdeck builds tests with `DEBUG_INFORMATION_FORMAT=dwarf`
  only on x86sim before 0.13.3, which signs around a test bundle's dSYM since x86sim/x86sim#357. A test plan's StoreKit
  file is still left out for every x86sim: 0.13.3 misses the plan in schemes XcodeGen writes (x86sim/x86sim#561).
- **Maestro's missing device leaves evidence.** When Maestro says the session's device is not connected,
  `android.maestro_device_missing` and the test log carry adb's device list and the end of Maestro's debug log.
- **Graftdeck never installs SDK packages through Google's Android CLI.** From Google's command-line tools 24.0,
  `sdkmanager` hands every command to the Android CLI, which installs a package and records its licence as accepted
  without showing it or asking (an `--install` answered "n" still wrote `licenses/android-sdk-license` on the Windows
  test PC, Android CLI 1.1.17205650). Platforms and `android_image_install` now install only with tools that ask, and
  say how to get them; the installer puts the pinned command-line tools 22.0 beside an Android CLI
  (`cmdline-tools/22.0`). Platforms also lists installable images again on such an SDK: the Android CLI's list format
  is different.
- **A cancelled iPhone pool open returns its device.** A session closed (or out of room time) exactly while x86sim
  granted a pool iPhone left that iPhone leased until the lease ran out (15 minutes by default). The grant is now
  found and returned, and the pool's refill also returns leases of sessions that are closed, failed or gone.
- **Waiting sessions keep their order and their deadlines.** Two Android opens promoted from the organization limit
  together could swap places; both queues now follow arrival order. A busy session record lock or the Android engine
  lock could hold an open past its `wait_s`; those waits now end at the deadline (physical phones included), while a
  cold boot that has started is not cut short.
- **iOS and Android cold starts share one view of host memory.** Two cold starts at the same moment could both use the
  same free memory. Each cold start is now recorded (`paths.home/cold-starts`, entries of stopped processes and old
  entries ignored). Android counts every pending start; an iPhone counts Android's (x86sim already admits its own
  starts), and an iPhone refused for memory waits within its room time and says why. A spare Android device that is still booting can be stopped to make room for a session.
- **Switching engines only stops this installation's devices.** Two controllers with the same state path and the same
  remote Cuttlefish account share a device name prefix; Graftdeck now records which groups it made (and recognises
  its own older ones by their spare record or live-link folder) and leaves the rest.
- **A demo at the top of the README and the guide site.** 53 seconds recorded on the Windows test PC: a device opened
  from the panel and used by touch, an app built, run and tapped over MCP on iPhone and Android with its live log,
  XCTest and Maestro results, Platforms, Engines, connecting an agent and the team pages.
- **A public guide site.** The step-by-step guides are on the web at <https://graftdeck.github.io/graftdeck/>, built
  with the panel's own renderer from the same `docs/guide` files on every change; the panel's Docs page links to it.
  Each deploy checks that the live site serves the commit it built.
- **Docs pages number steps across code blocks and link `<https://...>` addresses.** The guides are also linked from
  the README and from the panel's Docs page to GitHub, so they can be read before installing.
- **The Windows installer's tests run.** They only run on Windows and the test package did not build there, so they
  had never run; a Windows CI job runs them now. One of them had a bug of its own (its fake binary sat where the
  installer writes its log), and the installer now checks that its transcript was really written before naming it.
- **Switching the Android engine no longer strands the previous engine's devices.** A session opened on Cuttlefish
  before the installer switched to the Emulator could not close ("invalid Android session device ID", retried every
  30 s) and its VMs kept running (12 crosvm processes on the Windows test PC, 14 Dec 2026). Graftdeck now releases
  such a device through the engine that made it and, when it starts, stops the devices the previous engine left.
- **A rerun of the installer with sessions open is ready at once.** The readiness wait counted a pool device an open
  session held as not ready, and waited until "Readiness wait made no progress" (iPhone pool 1/2 ready, one leased,
  the same PC). Devices in use now count, and the summary says how many.
- **A running job is never dropped from the job list.** The list kept the newest 200 jobs of any state, so many short
  jobs (an agent previewing runtime deletions, say) could push a running install out of sight; it now keeps 200
  finished jobs and every running one. An Xcode download by URL refuses a redirect to http, and a job read with
  `wait` is checked again after the wait (found in a review of the admin tools).
- **An Xcode installed from Platforms › iOS can run tests.** The panel's install set up the SDK, Swift Build and
  XcodeGen but not XCTest's platform files, which the installers copy after their Xcode step, so every test run on that
  SDK stopped with "no XCTest frameworks for iPhoneSimulator" while Engines' fix said to install Xcode there. The
  install now copies them (`x86sim test fetch-platform ios`) from the SDK it registered.
- **New device names Google's Emulator models.** An Emulator model shows its device ("Pixel 7 · 1080 × 2400 · 420
  dpi") instead of a size beside "Phone".
- **The installer no longer waits out its deadline for one late library.** After x86sim's pre-translation run
  finished, the pool's phones loaded one more library (a 0.1 MB watch-face bundle), which x86sim then listed as
  missing; the v0.9.0-rc.7 installer waited for it until "Readiness wait made no progress" although both iPhones were
  ready (a clean WSL2 distro on the Windows test PC, 14 Dec 2026). Once the wait has seen a run finish, such chunks are
  translated as the phones run and the installer says so.
- **A session's close waits for its run or test to stop** before the engine releases the device, and a device tool
  call under way keeps a session from being closed as unused.
- **`device_type_secret` on iOS** types into a SwiftUI password field (x86sim lists it as a text field: Graftdeck
  confirms it is secure with an empty probe first).
- **A hung JavaScript test fails after 60 s** instead of holding CI for 30 minutes.
- `graftdeck init`: a percent-escaped address keeps its escapes. Codex's `url` is written as a proper TOML string, so
  `%22` or `%0A` in the path can no longer break config.toml.
- The hosted stop (`POST /api/backends/{name}/hosted/stop`) and new sessions of that engine now exclude each other
  until the guest has stopped, across Graftdeck processes on Linux and macOS. A session asked for meanwhile, or a
  second stop, gets 409.
- Maestro export: `device_press` back is `- back`, and power and enter are `pressKey`. A long press (`ms` 500 or
  more) is left out with a note instead of being exported as a short press.
- On stdio, `notifications/cancelled` for a numeric id above 2^53 stops that request. Before, such ids could collide
  and the cancellation stopped another call.
- Physical Android phones: an app install (session_install, an instrumentation run, a Maestro flow's app) under way
  when its session closed could land after the release had cleaned the phone and stay for the next session. The
  release now waits for the install and uninstalls it.
- **iOS watch tools stay with viewers when Android is enabled.** On an installation with both engines,
  `device_snapshot` was offered only to people with drive rights, including on iOS sessions where x86sim lists it as a
  watch tool. The same would have happened to `app_logs`, `expect`, `screenshot` and `wait_for` once Android had those
  tools too. Rights are now checked against the session's own engine.
- **Real apps build and test on x86sim** (found with an app using Firebase, RevenueCat and test plans on a Windows
  PC): tests get Swift Build's environment (`'swift' not found on PATH`) and XCTest's platform files; a test plan's
  StoreKit configuration is left out with a note instead of stopping the run; a hosted test bundle's dSYM no longer
  breaks the app's signing; builds started by Graftdeck get the hard open-file limit instead of 1024, at which Xcode's
  build service crashed; and a build whose build system crashed and left a broken module cache is cleaned (keeping the
  fetched packages) and built once more instead of failing on every later run.
- **The installers** add the packages SVG and HEIC asset catalogs need (`librsvg2-bin`, `libheif-plugin-libde265`),
  raise the service's open-file limit, set up XCTest's platform files after the Xcode step, and keep a log of every
  run (a dropped SSH connection took all output with it). **Engines** shows whether SVG, HEIC and XCTest support are
  there.
- **Run again skips an unchanged install** for apps with resource bundles and localizations too: a rebuild re-signs and
  rewrites files with other bytes (76 files in one app), which counted as a change.
- **Devices** shows that an engine is still being prepared (after an install it pre-translates iOS for about ten
  minutes), for every role; a viewer's page was simply empty.
- **A failed step's Activity row names its first error** instead of a cut-off end of the log.
- **The same account can watch a device from two browsers.** Each browser sign-in gets its own live-screen links;
  before, opening the screen in one browser revoked the other's and both kept reconnecting.
- **A session whose device stays lost closes itself** after `session.lost_close` (10 minutes by default), so a dead
  simulator no longer holds one of the installation's session slots.
- **The Emulator engine** accepts current system images (API 35 ships a data folder instead of `userdata.img`) and
  uses `backend.android.sdk_dir` when it has no SDK root of its own.
- **A runtime download waits for enough free memory** (`backend.x86sim.runtime_fetch_min_free_gb`) instead of pushing
  WSL out of memory, and the Windows installer makes `/bin/sh` bash, which React Native's build scripts need.
- **Apple TV sessions start.** Every one failed at boot with "waiting for labelled home-screen app icons": tvOS's home
  screen lists its apps as elements, not icons.
- **xnulinux** boots a session's simulator again when it stopped after its boot (the hosted macOS ends simulator
  processes when it runs short of memory) instead of failing the install, and two runtimes with one name show their
  builds.
- **Android app logs** are kept for an app that has stopped (after an instrumented test, for example), so a closed
  session's History and export have them; an iOS-only device tool called on an Android session says what Android has.
- **An Android app slow to draw its first screen counts as launched** when its process runs. `am start -W` stops
  waiting with "Status: timeout" (after 51 s on the Windows test PC), and Graftdeck reported a failed run although the
  app was on screen a moment later.
- **An Android launch cut short by its session's close says so.** The release drops the device's ADB connection first,
  so a launch under way ended with "launch failed: Starting: Intent …"; it now says the session's device was
  released.
- **`session_open` refuses a device model the engine does not list**, at once and with the models of that name: an
  unknown name such as `iPad` made a session that failed only when the engine created the device, and the error that
  listed the models reached the agent cut off.
- **`graftdeck mcp` on a fresh installation says to create the owner account first** instead of answering every
  tool as unknown: until that account exists there is no organization to act in.
- **Closing a session on a pooled Emulator device frees it.** The Emulator's shared `netsimd` lives in the scope of
  the first device that started it; when the pool had already started the next spare, that scope never went away and
  the release failed with "scope disappearance unconfirmed", keeping the device's slot. Graftdeck now moves `netsimd`
  into a scope of its own. With a pool of one, a session on Google's Emulator is ready in 0.19 s instead of 31–37 s.
  **Engines** now says when Android's ready devices are off: switching the Android engine needs the pool at 0, and it
  stayed off unseen on the test PC afterwards.
- **Long MCP calls no longer time out in Claude Code.** Claude Code ends a tool call that sends nothing for 60 s, so a
  build or test run over MCP failed with "The operation timed out". A call from a client that asks for progress now
  sends a progress notification every 15 s (Streamable HTTP switches that answer to an event stream; stdio adds
  lines); short calls answer as before. Codex ends a call at 300 s even with progress, so the Codex settings that
  **Agents → Connect an agent** makes now set `tool_timeout_sec = 3600`.
- **A test run that stops early keeps the tests that had finished.** When the MCP call that started it is closed (its
  client cancelled it or reached its own time limit), the deadline passes or the engine dies, the result lists the
  passed, failed and skipped tests that had finished (read from the run's log when the engine wrote no report), with
  `partial: true`, and says why it stopped. A tvOS run stopped at 40 minutes reported 0/0 although 734 tests had passed.
- **`graftdeck update` reads a version with build metadata** (`0.9.0-rc.4-dev+4f36185`, as a development build
  carries), and `--force` installs over a version it cannot read; both stopped the update before.
- **MCP actions are checked before they act.** `session_record` and `device_power` accept only `start` and `stop`
  (a typo no longer stops a recording or a device), and `config_set` refuses a missing or empty text instead of
  emptying the configuration.
- **Apps from a `project.yml` get their name on x86sim.** The XcodeGen that x86sim builds on Linux comes without
  XcodeGen's default build settings, so an app whose `project.yml` sets no `PRODUCT_NAME` was built with no name and
  the build failed ("Multiple commands produce '.../.app'"). The installers now fetch these settings for the installed
  XcodeGen version (a rerun adds them to an earlier setup), and **Engines** warns when they are missing, with the
  command that fetches them.

### Security

- **Android Emulator guests can no longer reach the host's loopback.** With the Emulator's user networking,
  `10.0.2.2` is the host's loopback, so an app under test could reach the host's adb server (and through it every
  device on the host, other teams' emulators included), other sessions' UiAutomator2 and scrcpy forwards, and
  WebDriverAgent ports. Each Emulator now runs in its own rootless network namespace (pasta, from the `passt`
  package, which the installer adds) with only its console and ADB ports forwarded in; guests keep Internet access
  and `adb reverse` still reaches a development server on the host. Checked live with two sessions on the Windows test
  PC. `backend.android.emulator.isolate_host_loopback: false` restores the old networking. **Upgrading:** install
  `passt` (`sudo apt install passt`) or turn the setting off; an isolated Emulator does not start without it.
- **Git sources cannot reach private addresses.** A session's app from an https repository is cloned only when every
  address of its host is public: loopback, private, link-local (cloud metadata), CGNAT and other reserved addresses
  are refused, the clone is pinned to the checked address (Git 2.37 or newer), redirects are refused and proxies and
  inherited Git settings are ignored. `uploads.git_allowed_hosts` lists hosts or CIDRs of an internal git server.
- Emulator NFC events are attributed by logcat uid: the app under test cannot mark a tag delivered, change a read-only
  tag or pass its own messages off as Graftdeck's helper.
- Git clones ignore `GIT_SSL_*` overrides (such as `GIT_SSL_NO_VERIFY`) and always verify certificates.
- Automation archives (WebDriverAgent, UiAutomator2) are limited to 32 KiB of tar headers per entry, PAX and GNU
  metadata included, and sparse entries are refused.

- **Signed releases.** From v0.9.0-rc.8, every release's `SHA256SUMS` is signed with the Graftdeck release key
  (`SHA256SUMS.sig`, `ssh-keygen -Y sign` in the namespace `release@graftdeck`, key fingerprint
  `SHA256:4cB1vNFvsvPeLiU7VIpeAB7s5Dsk1SqdOjaPM+zDCLM`). `graftdeck update`, `install.sh` and `install.ps1` install nothing unless the signature
  is that key's and the file's SHA-256 matches: a checksum downloaded from the same place as the file only caught a
  damaged download, the signature also catches a forged one. The key is pinned in the binary and the installers;
  `SECURITY.md` says how to check a release by hand. `install.sh` now needs `ssh-keygen` (openssh-client) to install a
  download; `install.ps1` uses Windows' own OpenSSH Client. Before release, the Windows check ran in Windows PowerShell
  5.1 (64-bit, 32-bit and a UTF-8 console) with OpenSSH for Windows 9.5 against a release signed with the real key:
  it took the signed one and refused a changed `SHA256SUMS`, a missing signature and another key's signature.
- **`graftdeck update` checks the version it installs.** `VERSION` is listed in the signed `SHA256SUMS`, so a mirror
  cannot offer an old release as a newer one.
- Maestro export: text a session recorded is no longer written where Maestro runs it as JavaScript.
  - A `${` in typed text is typed literally (split over two `inputText` commands).
  - A link, app id or other value holding `${` is left out with a note.
  - Only the export's own `${NAME}` variables remain.
  - A recorded `scroll_to` direction can no longer add flow commands.
- Replay recording on Android: `device_type` now says whether its target is a password field ("Input sent into a
  password field" / "... a text field"). Text typed where no screen showed the field is recorded as a variable
  (`${TEXT}` or the field's name), never as plain text, because it may have been a password. The same applies after
  a key, button or gesture may have moved the focus away from the field last tapped.
- Replay recording: typed text shaped like `${...}` no longer becomes a variable's name, which kept the secret in the
  script. Only a replay's own variables keep their names.
- `session_replay`: an engine's error that repeats a variable's value is masked before Graftdeck's log and the
  session's timeline get it, quoted forms (`%q`, JSON) included. A launch or terminate step takes no variables.
- `graftdeck init`:
  - Settings files holding the bearer token are made private (0600) when init writes the entry, and also when it
    finds it already there, and it says so. A linked file's target is named.
  - `http://` to another machine needs `--insecure`.
- **Secrets go only into password fields.** `device_type_secret` reads the screen first and types only
  into a field the engine reports as a password field (iOS `securefield`, Android `password`): the focused
  one, or `target`. It types by that snapshot's ref, so the engine's own label matching cannot pick
  another field. Engines that cannot tell are refused.
- **Exports mask replaced and deleted secrets.** An organization's last 200 old secret values stay sealed
  in the vault for masking exports only, because an app's saved log can still hold them. A secret is now
  at least 8 bytes (without surrounding spaces), the shortest value exports can mask. PINs can no longer
  be stored.
- **The vault does not follow links.** `secrets.key` and `secrets.json` must be regular files: a link
  there is refused. Writes go through
  a new private temporary file instead of the fixed name `secrets.json.tmp`, where a link could redirect
  the write.
- **CI trust rules follow the repository, not its name.** A GitHub Actions trust rule is pinned to GitHub's
  `repository_id` and `repository_owner_id`. An admin can give them when making the rule (`POST /api/org/ci-trusts`).
  Otherwise the first run that signs in pins every rule of the organization for that repository (audited as
  `ci_trust.pin`), and rules added later for it take the same ids. A repository that later takes the name after a
  rename, transfer or deletion is refused, and so is an ID token without these ids.
- **A GitHub ID token signs in once.** `POST /oauth/ci/github` exchanges each ID token once. A replay is refused with
  401 and counts toward the address's throttle. A trust rule gives at most 256 tokens an hour and an organization at
  most 1024 (429 with `Retry-After`).
- **Cached GitHub keys expire.** While GitHub's key endpoint cannot be reached, keys fetched earlier verify for at
  most 24 hours after the last successful fetch (then 502), no longer indefinitely.
- MCP tasks no longer let a caller fill Graftdeck's memory with kept answers.
  - A task tool called with an invalid session id answers at once in its request.
  - The "no session" error quotes at most 64 bytes of the id.
  - Finished task answers are capped in bytes (16 MiB per token, 128 MiB in all). Only the caller's own oldest answers
    make room, and an answer that does not fit is kept as a short error naming its size.
- MCP tasks stop with the credential that started them. The work's deadline is the token's expiry (for an MCP sign-in,
  its grant's end, since refreshes renew the access token). A task whose token is revoked, or whose user is disabled
  or loses the role, is cancelled within 30 s.
- MCP 2026-07-28 over HTTP refuses a request that spells the field mirrored by `Mcp-Name` another way (`NAME`, or
  `taſkId` with U+017F). Before, encoding/json could run a tool other than the one the header named. Such a request now
  gets 400 / -32020.
- Physical Android phones: one phone listed under two adb serials (its USB serial and its Wi-Fi address) is rejected,
  as it could be leased twice, to two organizations. A lease records the phone's `ro.serialno` and holds the phone by
  it, and a release cleans only the phone it leased, even after the configuration changed.
- Secret values are stored with AES-256-GCM under `<home>/secrets.key` (made once, 0600, never regenerated), bound to
  their organization and name; they never appear in API answers, tool results, timelines, Graftdeck's log or the audit,
  and session and log exports mask them, and the old values of replaced or deleted secrets too (an
  organization's last 200), in case the app under test prints what was typed into it; a value is 8 to 4096 bytes.
- CI tokens from a trust rule last at most the rule's `max_ttl_seconds` (5 min to 24 h, default 3 h), are revoked when
  the rule is deleted, and are dropped from `identity.json` a day after they expire. A rule gives at most the developer
  role (an admin token could make long-lived tokens and invitations that outlive it), and no token creates trust rules.
- A failure answer from the device's type tool that shows any 4 bytes of the secret (engines quote typed text,
  shortened or escaped) is replaced by a fixed text.
- 2026-07-28 requests over HTTP must carry `MCP-Protocol-Version`, `Mcp-Method` and `Mcp-Name` equal to the body, so a
  proxy that routes on the headers cannot be sent one call and run another. Task ids are 128-bit random and bound to
  the principal, organization and role that started them.
- **Typed secrets stay out of the timeline.** Text typed into a password field (x86sim `securefield`, Android
  `password`, or a field called password, PIN, passcode, token…) and text that is itself a credential are shown as a
  `${NAME}` placeholder in the timeline's `args` and in exports; the text of a `type` that failed, and the text and
  links inside `fill` and `batch`, show only their length. Before, a typed password was in `events.jsonl` and
  Graftdeck's log in clear (cut at 80 characters). A link with credentials is kept as a variable too.
- **A closed session's calls stop at its Android device.** With `snapshot_reset`, a released device goes back to the
  pool, and on to the next session, under the same ID. Once its release begins, a device call, a live link, a live
  screen, a boot or a copy into the device's workspace made for that session is refused (one that waited while the
  release ran included); live links and live screens carry the session they were made for, and a reset drops the
  device's ADB connection before it stops the device, so a command that picked it earlier cannot reach the device
  afterwards. Releases of a pool device run one at a time; a retried or late one leaves a device that is no longer the
  session's alone, and fails instead of removing one when the pool's records cannot be read. After a restart the pool
  does not take over a device it finds in the middle of a restore, with adbd running as root or with its clock off. A
  session that gets a parked device back no longer leaves records that stop every Android session when its restore
  fails, and its device is leased only once it is ready. On the test PC an app a session had installed, its files and a
  setting it changed were gone after the restore.
- **MCP over HTTP** takes only string or number progress tokens of up to 256 bytes (each notification repeats the
  token), refuses a request body above 32 MiB with 413 instead of cutting it, and a client that stops reading its
  event stream no longer holds the call. A test run that stops early keeps at most 256 bytes of each class, test and
  file name.
- **XcodeGen's default build settings** are installed only when their files match the checksum Graftdeck knows for
  that XcodeGen version (2.49.0) and hold nothing but files and folders; the installers and Engines' fix fetched them
  from a tag that can be moved.
- **Shared device memory (KSM) is the operator's choice.** The Windows installer takes `-Ksm auto|on|off`
  (`GRAFTDECK_KSM`): `auto` turns it on unless an earlier choice turned it off, `on` turns it on in any case, and `off`
  (or `-NoKsm`) leaves it off or turns off what an earlier run turned on, unmerging the shared pages (before, `-NoKsm`
  left an earlier setting on). The installer says which and why it matters: the pages are shared between the devices
  of every organization. **Engines** shows the command that turns KSM the other way in either state.
- **OAuth loopback callbacks** match a registered one only when they differ in the port.
- **Client metadata** is fetched from public addresses only; NAT64, 6to4, Teredo and other non-public IPv6 ranges are
  refused as well.
- **Go 1.27.5 or newer** for builds (GO-2026-7052 in net/http's HTTP/2).

[Unreleased]: https://github.com/graftdeck/graftdeck/compare/v0.10.1...main
[0.10.1]: https://github.com/graftdeck/graftdeck/compare/v0.10.0...v0.10.1
[0.10.0]: https://github.com/graftdeck/graftdeck/compare/v0.9.1...v0.10.0
[0.9.1]: https://github.com/graftdeck/graftdeck/compare/v0.9.0...v0.9.1
[0.9.0]: https://github.com/graftdeck/graftdeck/releases/tag/v0.9.0
