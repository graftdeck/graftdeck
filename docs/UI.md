# Panel design

How the panel is laid out and why. The code follows this file: when a screen changes, this file changes with it.

## Who uses it and for what

| Person | Wants to |
| --- | --- |
| Developer without a Mac | run their app on an iPhone simulator, use it, see why it failed |
| Someone with an AI agent | connect the agent, watch what it does, take over |
| Team owner | invite people, give them a role, see who did what |
| Installation admin | manage platform versions and images, keep the engines healthy, change settings |

## Rules

1. **The task comes first.** The first screen shows what is running and one button to start something.
2. **One primary action per screen**, top right. Everything else is secondary or in a `⋯` menu.
3. **No paragraphs of explanation.** A label, a one-line empty state, a short hint under a field where it needs one.
4. **Choose a platform first.** Show the engine choice when the platform has more than one enabled engine. Put host setup in Admin.
5. **Names, not ids.** Ids, paths and raw keys live under "For troubleshooting" in a device's Info tab.
6. **Creating something is a dialog with a result**: the link, the command or the new row, ready to copy. Never
   "now paste this value into that other box".
7. **The UI shows only what works.** A feature an engine lacks is absent, not disabled with an apology.
8. **Phones are first-class**: a bottom tab bar, lists instead of tables, dialogs as sheets from the bottom.

## Menu

```
Devices         what is ready, running, and in history          everyone
Apps            what the team uploaded, run it again          members who may run apps
Agents          connect an AI agent, its tokens               everyone
Team            members, invitations, activity, CI sign-in, secrets   everyone (changes: admins)
── Admin ──                                                  admins of the installation
Platforms       Xcode, simulator runtimes and Android images, one engine at a time
Engines         health, capacity, devices, what only that engine has
Settings        general · people · teams · activity · logs · advanced
```

- The account button (bottom of the side bar): your account, team switch (only with two or more), theme, sign out.
- Phones: a bottom bar with Devices, Apps, Agents, Team and "More" (Admin and the account menu).
- The machine's CPU, memory and disk are on Engines, not in a top bar.
- `#/devices` opens Devices. `#/simulators`, `#/home` and `#/sessions` redirect there. Device links keep their
  session, tab and query. `#/xcodes` opens Platforms, `#/backends` opens Engines, and `#/users` and `#/logs` open
  their Settings tabs.

## Screens

### Devices

- Header `Devices` · `[+ New device]`. Ready devices are grouped by engine and show the count, model and image when
  reported. `[Open]` starts a session with the pool's model and image for people who can use devices.
- `Running | History`. "Only mine" appears when teammates or agents have devices too. Running cards show the app or
  empty simulator/emulator, the device, and the current step or who opened it and when.
- `[Side by side]` appears with two or more running devices.
- History shows closed sessions with a search box. Installation admins see the setup checklist while it is incomplete.

### Side by side

`#/together/<session>/<session>`: two live screens, each with a list to choose its device, and **Same test on both**
beside them. The test is what was recorded on one of the two, or a replay file; its variables are asked for in a dialog.
The result fills while the devices work: one row a step, one column a device, a step they did not agree on marked. A
failed device shows its error, its screen and `[Run again on …]`. The last run of the two devices is there again after a
reload, without that button (the page keeps the script and its values only while it is open).

### New device (dialog)

1. **Platform** shows iOS and Android when they have an enabled engine.
2. **Engine** appears when the selected platform has a choice. **Device model** and **iOS version** or **Android image**
   follow. Android uses the image configured for its engine.
3. **App or project** offers From Apps, Upload, Git repository, On the server or No app, based on available sources.
   A recognized app or project selects a compatible platform. An iPhone device build shows the compatibility note.
4. **Start from a saved state** appears on iOS when the team has states. **Device of its own (needed to save a state)**
   on x86sim opens a device outside the pool.

`[Open]` goes to the device screen and shows each step as it runs. Uploads are kept under Apps. The dialog starts with
installation defaults and remembers the last successful platform, engine and model for each signed-in browser user.

### A device session
```
←  HelloWorld                      ● running      [Run again] [Screenshot] [Record] [Share] [Stop]
   iPhone 17 Pro · You · 9 min ago
┌──────────────────────────────┬──────────────────────────────────────────┐
│                              │  Activity | Logs | Apps | Files | Info   │
│   the device's screen and    │  (scrolls on its own)                    │
│   a bar of its buttons       │                                          │
└──────────────────────────────┴──────────────────────────────────────────┘
```
- The left side is Graftdeck's own viewer, served by the device relay: the screen alone, with Home, Volume, Rotate
  and "Type text". There is no Lock: a device locked from the viewer did not wake again through it (11 Dec 2026). x86sim's own page (its header, toolbar and statistics) is not shown. The viewer loads
  x86sim's `engine.js`, which is not a documented interface: if a new x86sim drops it, the viewer says so and
  `panel.device_viewer_path: ""` brings x86sim's page back.
- Opening: the steps (start the device · copy the app · build · install · open the app) with their times and, when
  the engine says so, why it is waiting.
- Failed: one sentence on what failed, the steps, and `[New device]`. When x86sim itself gives up on a boot (the
  device goes off again), opening fails within `backend.x86sim.boot_off_grace` with that reason instead of waiting
  out `boot_wait`.
- An app that closes right after it opens is a crash with its reason on a red strip, never "running".
- Closed: no device; the tabs stay readable.
- `Logs › App` shows the live app log and any saved snapshots. On supported engines, Graftdeck saves app logs when
  an app closes just after launch, before releasing the device, and when exporting a live session. The saved logs
  are available from History and included in the session export.
- The page polls every few seconds but never reloads the screen: the frame is made once.
- `Share` gives a link to the screen alone (use or watch, by your role), valid until it expires.
- The full-screen button puts the screen over the whole window (and the whole display where the browser allows it),
  with a bar to leave. The hosted macOS has the same, with `Type text` and `Send keys` on that bar.
- Phones: the screen takes the width, action labels drop to icons, the tabs follow under the screen.

### Apps
- Header: `Apps` · `[+ Add app]`. Dropping a file anywhere on the page uploads it.
- Rows: name, kind (project · simulator app · device build), size, who added it and when · `[Run]` · `⋯` delete.
- Everyone who may run apps sees and runs the team's uploads; the uploader or an admin deletes them. An app nobody
  runs for `uploads.keep_days` is removed, and the page says so.
- Git repositories are chosen when a device is opened; they are not kept here.

### Agents
- Header: `Agents` · `[+ Connect an agent]`.
- The dialog: the client (Claude Code, Codex, Gemini CLI, VS Code, another), a name, how long it works, and for team
  admins whether it acts as them or as a team agent with its own role. The result is the finished command or
  settings block with the token in it, and a copy button. The token is shown only there.
- Rows: the connected agents (name, role, last used, expires) · `⋯` disconnect.
- "See the tools" opens a searchable list; the tools are not printed on the page.
- Agents that sign in by themselves (OAuth) are approved on their own consent page and appear in the same list.

### Team
- Header: `Team` · primary action top right: `[+ Invite]` on Members/Activity/Settings (when allowed), `[+ Add rule]`
  on CI sign-in, and `[+ Add or replace]` on Secrets.
- **Invite**, field by field: e-mail (optional: with one, only that person can use the link) · role, four choices with
  one line each · how long the link works. The result: the link with a copy button, until when it works, and
  "Write an e-mail" when an address was given.
- `Members | Activity | CI sign-in | Secrets | Settings` (`Activity` for member admins; `CI sign-in` and `Secrets` for
  organization admins with token-management permission). Members and open invitations are one list; a member's role is
  changed in place, removing them or revoking an invitation is in `⋯`. Activity reads as sentences. Settings holds the
  team's name and "Leave this team".
- `CI sign-in`: shows the OIDC audience, exchange URL and issuer (with copy buttons), lists GitHub Actions trust rules
  (repository, repository/owner ID pin state, ref/environment/workflow scope, role, max lifetime, created, `Delete`),
  and `[+ Add rule]` adds a rule.
- `Secrets`: lists stored organization secret names (added by, created, updated; `Replace` and `Delete`; values are
  never shown) for agents to type into password fields with `device_type_secret`, and `[+ Add or replace]` stores an
  encrypted secret (8 to 4096 bytes).

### Platforms (admin)
- Header **Platforms** at `#/versions`. With two or more engines, tabs below the header identify the configured engines.
  The tab bar scrolls horizontally on phones when needed. A single engine is named below the header.
- **iOS · x86sim** shows **Xcode**, **Simulator versions**, and **Xcode files on this machine**.
- **Xcode** shows the version in use. `[Change Xcode]` can upload an .xip and install it in one step, pick a file already
  here, or let the engine download one with its Apple Account.
- **Simulator versions**: installed first, then what Apple offers, with `[Download]`. iOS by default; other platforms
  and betas are filters. Removing a version first asks the engine what goes with it.
- **Xcode files on this machine**: the .xip files kept here · `[+ Add file]` (upload, a link, a path on the server).
- **Android · Cuttlefish** shows the configured build, image and scrcpy server states, and `[Fetch or update]`.
  The source-build SDK note shows the licence command to run on the Android host.
- **Android · Emulator** shows the configured system-image package, its state, and the SDK checks with commands
  the admin can copy. `[Verify or fetch scrcpy server]` uses the image job. The admin runs SDK setup and licence commands.
- **macOS · xnulinux** shows the hosted Xcode, reported simulator versions and the shared Xcode files.
- Running downloads and installs show as a strip at the top, with progress and their log on request.

### Engines (admin)
- `[+ Add engine]` opens a sheet with iOS · x86sim, Android · Cuttlefish, Android · Emulator, Android · Physical phones
  and macOS · xnulinux.
  The selected kind supplies the settings and read-only host checks, with commands to copy. Android has one engine slot.
  Saving keeps the previous config as `.bak` and records the change in Activity. Restart Graftdeck from the result or
  copy the host command.
- The machine's CPU, memory and disk, then a card per engine with its health and running devices.
- `[Settings]` on Android and xnulinux changes the settings of the engine in use (SDK and image paths, SSH details),
  with the same host checks. It saves only once the engine has no open device and no ready devices (Pool size 0).
- `[Pool size]` on x86sim and Android sets how many devices to keep ready. The estimate allows 3.5 GiB per iPhone
  simulator, 3.5 GiB per Android emulator and 6 GiB for the host by default. Set zero to turn that pool off.
- An engine: `Overview` · `Devices` · what only it has.
  - Overview: version, host, Xcode, memory and load, how many more devices fit; pre-translation (x86sim) with its
    state, progress, "stuck" when it stands still, and `Update now` / `Stop`; set-up items that are optional, each
    with the line that adds it.
  - Devices: every device with its state, CPU and memory, who uses it, `Start` / `Stop`.
  - xnulinux › macOS: the hosted macOS's screen. Click it and the mouse and the keyboard go to macOS; `Type text` and
    `Send keys` cover what a browser keeps for itself (⌘ Space, ⌘ Tab, ⌘ W, ⌘ Q). When the engine can stop its guest
    (`hosted.stop`, vmapple mode), `Stop macOS` shuts it down cleanly once no sessions are open. The picture follows
    about a second behind (the hosted kernel renews it once a second).
  - xnulinux › Log: the host kernel's log about the hosted system.
  - x86sim › "Its own console": x86sim's page over the whole window, for its inspector and network tools. Its
    Versions, Pre-translate and Settings pages stay closed there: x86sim opens them only to its owner.

### Settings (admin)
- `General` shows name, version, address, settings file, restart, update and backup. **New device defaults** sets
  the platform, iOS engine and iOS or Android model.
- `People`: every account. `[+ Add person]` is the invite dialog with a name and a team choice; the result is the
  link where the person sets a password. `⋯`: password link, admin right, disable, delete.
- `Teams`: `[+ New team]`; `⋯`: switch to it, its limit of running devices, delete.
- `Activity`: what happened in the whole installation, as sentences.
- `Logs`: Graftdeck's own log with search, level and part.
- `Advanced`: the settings file with check, save, save and restart; the settings in effect beside it.

## Look
- System font, 14 px. Titles 20 px, section titles 13 px semibold in sentence case.
- Neutral grays, one accent, 8 to 10 px radius, 1 px borders, no gradients. Light and dark follow the system; the
  account menu can fix one.
- Rows 52 px, buttons 32 px (38 px on phones). A focus ring on every control. The panel and Android viewer show a caret in writable text fields.
- Loading shows the shape of what comes (skeleton rows).

## Code
- `web/index.html`, `web/app.css`, and one script per area in `web/js/`: `core.js` (helpers, dialog, menu, menu bar,
  router), `auth.js`, `simulators.js`, `apps.js`, `agents.js`, `team.js`, `versions.js`, `engines.js`, `settings.js`,
  `boot.js`. No build step and no third-party code: plain scripts served from the binary.
- Every value that reaches the page goes through `esc()`. The page is served with a content security policy: scripts
  only from this server, frames only from the device relay. So no script and no `on…=` attribute is written into
  markup; handlers are attached in code (`web_test.go` checks the page and the headers).
- The device viewer is its own small page in `internal/relay/viewer/`, served on the relay's origin.

## Not built yet
- The device's environment in one place (dark mode, language, location, permissions).
- A faster macOS picture (the hosted kernel's `fb_dump_ms`), text beyond the US layout.
