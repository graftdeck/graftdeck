---
name: graftdeck
description: Drive iOS simulators and Android devices on a Graftdeck server through its MCP tools - open a session, build and run an app (Xcode project, Swift package, .app/.ipa, APK, Gradle project), read the screen as text, tap and type, run XCTest/XCUITest or Android instrumentation tests, run Appium / WebDriver tests against it as a device farm, find stable locators for an element, simulate Face ID, Touch ID and fingerprints, read build and app logs, save and reuse device states. Use when the graftdeck MCP server is connected and the task is to run, test, debug or look at a mobile app, including on a machine without a Mac, or to administer a Graftdeck installation.
---

# Driving devices with Graftdeck

Graftdeck runs iOS simulators (`x86sim` or `xnulinux`) and Android devices (Cuttlefish, the Android Emulator or
physical phones) on a server and gives you one MCP server for them. Everything you do lands in the session's timeline,
which a person may be watching in the panel; they see and can use the same device.

Start with `status` (`{}`): it names the backends (the default first, and what each can do), the live sessions you can
see and your role. A viewer only reads; a developer drives its own sessions; an admin drives the organization's.
`devices_models` lists the models a session can ask for (`{backend: "android"}` for one backend).

## Administering Graftdeck

Use `tools/list` to see what your credential permits. Installation admins can inspect and configure engines
(`engine_*`), manage Xcode (`xcodes_list`, `xcode_*`), iOS runtimes (`runtime_*`), Android images
(`android_image_fetch`), pre-translation (`pretranslation_*`), users (`user_*`) and organizations (`org_*`).
Engine settings return restart information. Use the running panel's HTTP MCP endpoint to call `restart`.

Poll `job_get {"job":"<id>","wait":true}` after an operation returns a job. It returns the state and last log lines.
An organization admin manages members, invites and agent-token records with `member_*`, `invite_*`, `token_list`
and `token_revoke`. The current organization's owner can rename it with `org_rename`. Treat reset and invite links
as credentials. For local stdio, installation tools require `GRAFTDECK_MCP_ADMIN=1`.

## The loop

```
session_open    {project|upload|git, device, backend?}   -> {"session": "...", "state": "preparing"}
session_wait    {session, timeout_s: 300}                 -> repeat while state is "preparing"
session_run     {session}                                 -> {"running": "com.me.App", "build_ms": ...}
device_snapshot {session}                                 -> the screen as text: @e3 button "Save" ...
device_tap      {session, target: "@e3"}                  -> the screen after it settled (iOS)
session_app_log {session, bundle_id?}                     -> os_log/print output and the last crash report (no bundle_id: the app in front)
(edit code) -> upload_start again -> session_run {session, upload}
session_test    {session, scheme?, target?, retry_failed?, flow?, env?} -> passed / failed / skipped, failures
session_close   {session}
```

- Every session-bound tool takes `session` (the id `session_open` returned). Graftdeck fills in the device: you never
  name a simulator or hold an engine token.
- A cold device can take several minutes. `session_wait` waits at most `timeout_s` (default 120, at most 900) and may
  still answer `preparing`: call it again. Call `session_run` only after it answers `ready`. Its optional `preparing`
  object shows engine progress.
- `session_run` builds for the session's own device, installs and launches the app (as Xcode's Run). An unchanged app
  is not installed again (`install_skipped`). `run: true` on `session_open` does this as soon as the device is up.
- Always `session_close` when you are done: a session holds a device and its memory until it is closed (housekeeping
  also closes ready sessions unused past `session.idle_timeout`, default 2 h, or open longer than
  `session.max_lifetime`, default 12 h). Its timeline, logs and media stay readable afterwards.

## Getting the app onto the server

Pick one source in `session_open`:

- `project`: a folder under Graftdeck's projects folder on the server.
- `git` (+ `git_ref` for a branch or tag): an https repository, fetched shallow. New code needs a new session.
- `upload`: `upload_start {name: "MyApp.zip", size}` returns an upload id and an address. PUT the file there with the
  same `Authorization: Bearer <token>` header your MCP connection uses (Codex and the Claude Code plugin read it from
  `GRAFTDECK_TOKEN`), in chunks of at most 64 MB, each with `Upload-Offset: <bytes already sent>` (0 for the first);
  a GET tells where to resume. Over 64 MB, the answer's `example` is a ready shell loop (set `TOKEN` first). Never
  print the token.

A project (`.zip`, `.tar.gz`) is built; a built `.app` (zipped), `.ipa` or `.apk` is installed as it is.

**New code, same session.** Upload the changed project and call `session_run {session, upload}`: the same device and
an incremental build (uploads of one project by one owner share a build folder). Opening a new session instead takes
another device, builds from scratch, and a person watching loses the screen.

## Reading the screen: text first

`device_snapshot` is the cheap way to see the screen: one line per element with a ref, role, label, value, id and
position. Use it to decide every action. Take a picture only when the text cannot answer the question (layout,
colours, images, a game or canvas the snapshot does not describe, or to show a person what happened):

- `session_screenshot` returns a PNG on every backend and saves it in the session's screenshots.
- `device_screenshot` crops to one element (`target`) or `region` on both iOS and Android (on Android, also `scale`,
  `format` `png`/`jpeg`, `quality` 1–100; on iOS, `marks: true` draws each element's ref on the picture).
- On iOS, `device_snapshot` takes `diff: true` (only what changed since the last snapshot) and `all: true` (also
  elements scrolled out of view).

## Refs, ids and labels (iOS, x86sim)

A target is one of:

- a ref from the snapshot, `@e3`: stable while that element stays on screen, across snapshots and calls (they reset
  when the device reboots);
- `id:<accessibilityIdentifier>`: best for your own app's controls;
- label text: matched exactly, then by prefix, then as a part of the label; an alert over the app wins.

Every action answers with the screen after it settled: read that answer instead of taking a new snapshot. Useful tools:

- `device_tap {session, target}`, `device_long_press`, `device_swipe` (`direction`, or a system gesture such as
  `back`), `device_scroll` / `device_scroll_to {session, target}`, `device_key`, `device_press` (hardware buttons),
  `device_open_url {session, url}` (web pages and deep links).
- `device_type {session, text, target?, clear?, submit?}` types into the focused field, or into `target` after tapping
  it and waiting for the focus. `device_fill {session, fields: [{target, text}], submit}` fills a whole form.
- `device_set_value {session, target, value}` sets sliders, switches, steppers, pickers and date pickers.
- `device_wait_for {session, target, timeout}` waits for an element (or `gone: true`); `device_expect {session,
  target, value?|contains?|enabled?|count?, timeout?}` checks the screen and fails with what is there instead. Prefer
  these to sleeping and eyeballing a snapshot.
- `device_batch {session, steps: [{"tool": "tap", "target": "Log In"}, {"tool": "wait_for", "target": "Welcome"}]}`
  runs steps in one call. A step whose tool Graftdeck does not offer refuses the whole call.

The x86sim device tools are about a hundred (`device_app_logs`, `device_sim_location`, `device_sim_privacy`,
`device_web_*`, `device_ax_*`, ...); their descriptions in the tool list are the engine's own. Tools that act on the
host or delete devices are not offered.

## Android

Android sessions offer 20 device tools: `device_snapshot`, `device_tap`, `device_long_press`, `device_swipe`,
`device_scroll`, `device_scroll_to`, `device_wait_for`, `device_expect`, `device_wait`, `device_key`, `device_press`,
`device_type`, `device_open_url`, `device_batch`, `device_screenshot`, `device_screen_compare`,
`device_sim_orientation`, `device_sim_location` (Android Emulator only), `device_app_clear_data` and `device_app_logs`.
Any other `device_*` tool answers that it is not available on Android.

- `device_snapshot` shows labels, resource ids, state and pixel bounds, with refs. Coordinates are device pixels.
- A target is a ref from the **latest** snapshot (`@e3`), `id:<resource-id>` (in full or just the name after `:id/`),
  or label text (text or content description: exact, then prefix, then substring). `device_tap` also takes `ref` or
  pixel coordinates `{session, x, y}` and `hold_ms` (500 or more is a long press).
- Input actions forget the refs: take a new snapshot after acting (`after` is accepted and ignored). Most input actions
  answer `"Input sent"`; `device_type` with `target` answers `"Input sent into a password field"` or `"Input sent into
  a text field"`, `device_open_url` answers `"URL opened"`, `device_scroll_to` and `device_wait_for` answer with the
  screen, `device_expect` answers `PASS` or `FAIL`, and `device_wait` answers `"waited <duration>"`. If Android reports
  a stale reference, take a new snapshot.
- `device_swipe` takes `direction` (`up`, `down`, `left`, `right`) or `x1, y1, x2, y2` with `duration_ms` (or `ms`).
  `device_type {session, text, target?, submit?}` types printable ASCII only (`clear` and `keys` are refused).
  `device_key {session, key}` (`"Back"`, `"Home"`, `"Enter"` or a keycode such as `"66"`) refuses `hold_ms` and
  `action` (`down`/`up`); use `device_press {session, button, ms?}` for hardware buttons and long presses (`ms` ≥ 500).
- `session_apps`, `session_app` and `session_app_log` take the package name (`com.example.app`) in `bundle_id`.
- Open with `session_open {backend: "android", device: "Phone", upload}`. A source project needs its Gradle wrapper
  and an administrator who enabled SDK builds; otherwise upload a prebuilt APK. Saved states are not supported yet.

## Long calls and progress

`session_run`, `session_test`, `session_wait` and `state_save` can take many minutes.

- On MCP 2026-07-28, a client that declares `io.modelcontextprotocol/tasks` gets these four calls back at once as a
  task and polls `tasks/get` until `completed` or `failed` (`tasks/cancel` stops the work; the call runs independently
  of the request). Other clients block until the call finishes.
- When blocking, a client that sends a progress token (Claude Code does) gets a progress notification every 15 s, so
  the call is not cut off for silence. Codex ends a call after 300 s unless its settings have
  `tool_timeout_sec = 3600` (`graftdeck init` and the panel's Connect an agent dialog write it).
- One operation runs per session at a time: a second `session_run` during a build is refused with the running
  operation's name. Device tools still work during a build.
- Closing a blocking call stops its run. If a call ended on your side (a client timeout), read `session_get` or
  `session_timeline` before starting it again rather than starting a second run.

## Tests

Open a session with the project (or built app plus test bundle), wait for `ready`, then:

- iOS: `session_test {session, scheme, target?, retry_failed?}`. A source project uses a shared Xcode scheme or its
  Swift package. A prebuilt upload is an app zip with hosted XCTest tests, or the app plus an XCUITest `-Runner.app`
  or logic `.xctest` named in `test_bundle`.
- Android source: `session_test {session, target?, retry_failed?}` (Gradle wrapper; leave `scheme` empty).
- Android prebuilt: a zip with both APKs, `session_test {session, test_bundle: "test.apk", app?, component?, target?,
  retry_failed?}`.
- Android Maestro flows: `session_test {session, flow: "flows/login.yaml", env?: {"PASSWORD": "..."}, app?}` runs
  `maestro test` against the session's device when `backend.android.maestro` and `backend.android.source_builds` allow
  it; `env` values never reach the test log. Leave `scheme`, `target`, `test_bundle` and `component` empty.
- `target` narrows the run: a class (`com.example.LoginTest`), a method (`com.example.LoginTest#signsIn`), a package
  (`com.example.*`) or an iOS test target or identifier. Omit it for the whole suite.
- `retry_failed` (0–3) reruns each failed test alone up to that many times (at most 20 failed tests). A test that passes
  on a retry counts as passed, is listed in `retries`, and increments `flaky`.
- `session_export_test {session, format?: "graftdeck"|"maestro"}` turns a session's recorded device actions into a
  replay script or Maestro flow (password-field text becomes `${NAME}` variables). `session_replay {session, script,
  vars?, wait_s?}` runs it on one session, `session_replay_together {sessions, from: SESSION | script, ...}` on several
  at once, iPhone and Android mixed: `differs` lists the steps they disagree on, `rerun` the sessions to repeat. Record
  taps by `id:` or label: a bare point cannot run on the other platform.

Reading the answer:

- `failed` > 0 is a test failure; `failures` has the assertion messages with file and line when available.
- `retries` lists retried tests and `flaky` counts those that passed on a retry.
- `error` means the run gave no verdict; `errors` holds the test log's first error lines and `log_url` the log.
  `session_log` reads it.
- `partial: true` means the run stopped early (the call was closed, a deadline passed, the engine died). The counts
  are only the tests that had finished: never report a partial run as a full pass.
- The JUnit report is at `GET /api/sessions/{session}/test/{id}/junit.xml` (the run's `id`, your token).

## Appium tests, locators and biometrics

Graftdeck is an Appium server and device farm: clients connect to the panel's `/wd/hub` (or `/`) with a token.
- `webdriver_info {}`: URLs, auth, capabilities (`graftdeck:project`, `graftdeck:session`, ...), server versions and
  the Appium commands served, translated or refused per platform. Read it before writing a test.
- `session_inspect {session, ref?, using?, value?, source?, max?}`: elements with locators verified to match only them
  (Appium, XCUITest, Espresso, UiAutomator, Maestro; the first is the most stable); `source: true` adds the page
  source. Android refs change with every snapshot and input: select with `using: "id", value: "<resource id>"`.
- `session_locate {session, using, value}`: how many elements an Appium locator matches now; check each one you use.
- `device_sim_biometric {session, action, kind?}`: enroll / unenroll / match / nomatch (iOS face, touch, optic;
  Android fingerprint on the Emulator, PIN 1111). On x86sim Graftdeck holds a match until the Face ID or Touch
  ID prompt shows (up to 6 s); match again if the app stays locked, tap unlock again if it shows a failure.
- `device_nfc_tag {session, action: present|status|remove, tag?, seconds?, package?}` and
  `device_nfc_apdu {session, apdus}`: Android NFC without hardware. Cuttlefish: the phone reads the tag over its
  virtual radio, writes come back in status, APDUs reach the HostApduService. Emulator: tags arrive as intents; tag I/O
  needs the graftdeck-nfc library. Not on iPhones.
- `session_export_test {session, format: "appium"}`: the session as a Python Appium test for the gateway.
- `webdriver_sessions {}` lists running WebDriver sessions; `webdriver_end {session}` stops one (the session stays).

## Logs

- `session_app_log {session, bundle_id?, lines?}`: the app's log (every level, debug included) and the crash report of its
  last run. Leave `bundle_id` out for the app in front, however it was opened (a tap on its icon too); the first line
  names it.
- `session_log {session, name?, grep?, tail?}`: a build or test log on the server, the newest by default; `grep`
  returns matching lines with line numbers (try `"error:"`), `tail` the last lines (default 200, at most 2000). An
  answer holds at most 60 KB: narrow it with `grep`.
- `session_get {session}` lists the session's logs, screenshots and recordings (`urls` your token can GET) and its
  last timeline entries. `session_timeline` is the full history.

## Saved states (x86sim)

Prepare a device once (sign in, accept prompts, seed data), then reuse it:

1. Open it with `session_open {..., pool: false}`: a device of the session's own, which a state can be saved from.
2. `state_save {session, title}` clears the clipboard, stops the device to copy it and restarts it to the home screen
   (minutes). The state includes any signed-in accounts and is shared with your organization.
3. `states_list`, then `session_open {state: "<id>"}` and `session_wait`: the saved model and runtime are used.
4. `state_delete {state}` removes it from the catalog.

## When something fails

- `session_wait` answers `failed`, `lost` or `closed`: read `reason`. **lost** means the device died; a recovered
  device returns the session to `ready`, and housekeeping closes sessions that stay lost (10 minutes by default).
- A build failure's answer starts with the build log's first error lines, then the engine's error and the log's end.
  Fix the code, upload it, `session_run {session, upload}` again. `session_log {session, grep: "error:"}` for more.
- Builds run with Apple's open-source Swift Build on Linux: Run Script phases run in Linux bash, so macOS-only tools
  (`/usr/libexec/PlistBuddy`, `defaults`, `sw_vers`) may be missing. Skip such steps for simulator builds
  (`[ "$PLATFORM_NAME" = iphonesimulator ] && exit 0`).
- `unknown device model`: the answer lists the models with a similar name; `devices_models` lists all.
- "not yours to drive": the session belongs to someone else, or your role only lets you watch.
- A device tool that is not offered, or an iOS-only tool on Android: use the tools in the list for that backend.
- Do not loop on a failing call. After two failures with the same message, report what you saw (the message, the
  log lines, `session_get`) to the person.

## Working with a person

- `session_live_link {session}` gives an expiring browser link to the live screen with touch and keys, for a person
  to watch or use. `session_record {session, action: "start"|"stop"}` records an MP4 (at most 300 s).
- "NAME has taken this device over" means a person pressed **Take over**: you can look but not act. Do not retry and do
  not open another session to get around it. Call `session_wait` (it returns once the device is handed back), then take a
  new snapshot before you go on: the screen has probably changed.
- For a password or API key an app needs, use your organization's stored secrets: `secrets_list` lists their names
  (an admin stores them under **Team › Secrets** or `PUT /api/org/secrets/{name}`), and `device_type_secret {session,
  name, target?}` types one into a password field only (iOS `securefield`, Android `password`) without showing you the
  value.
- No tool takes an Apple ID, a raw password or signing keys, and none installs Apple software. Do not ask for them;
  if no stored secret covers a sign-in, the person signs in on the live screen.
