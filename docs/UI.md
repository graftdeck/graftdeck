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
4. **Engines are plumbing.** A developer never has to choose or understand one; it sits under `Advanced` and in Admin.
5. **Names, not ids.** Ids, paths and raw keys live under "For troubleshooting" in a simulator's Info tab.
6. **Creating something is a dialog with a result**: the link, the command or the new row, ready to copy. Never
   "now paste this value into that other box".
7. **The UI shows only what works.** A feature an engine lacks is absent, not disabled with an apology.
8. **Phones are first-class**: a bottom tab bar, lists instead of tables, dialogs as sheets from the bottom.

## Menu

```
Simulators      what is running, history, start one          everyone
Apps            what the team uploaded, run it again          members who may run apps
Agents          connect an AI agent, its tokens               everyone
Team            members, invitations, activity                everyone (changes: admins)
── Admin ──                                                  admins of the installation
Platforms       Xcode, simulator runtimes and Android images, one engine at a time
Engines         health, capacity, devices, what only that engine has
Settings        general · people · teams · activity · logs · advanced
```

- The account button (bottom of the side bar): your account, team switch (only with two or more), theme, sign out.
- Phones: a bottom bar with Simulators, Apps, Agents, Team and "More" (Admin and the account menu).
- The machine's CPU, memory and disk are on Engines, not in a top bar.
- The earlier panel's addresses still work: `#/home` and `#/sessions` open Simulators, `#/xcodes` opens Platforms,
  `#/backends` and `#/devices` Engines, `#/users` and `#/logs` their Settings tabs.

## Screens

### Simulators
- Header: `Simulators` · `[+ New simulator]`.
- `Running | History`; "Only mine" appears when teammates or agents have simulators too.
- Running: a card each, with a small picture of the screen, the app (or "Empty simulator"), the device, and either the
  step it is on while it opens or who opened it and when.
- History: a list (app, opened by, when, how it ended) with a search box.
- Admins with setup left see one strip: "Finish setting up · 2 of 4 done. Next: …".

### New simulator (dialog)
1. **App**: `From Apps` (when the team has any) · `Upload` · `Git repository` · `On the server` · `No app`.
2. **Device** and **iOS version** (the newest installed by default).
3. `Advanced` (only with two or more engines): the engine.

`[Open]` goes straight to the simulator's screen, which shows the steps while it opens. An upload made here is kept
under Apps. A device build shows a note before it is run: built for a real iPhone, it may not start in a simulator.

### A simulator
```
←  WUW TV                          ● running      [Run again] [Screenshot] [Record] [Share] [Stop]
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
- Failed: one sentence on what failed, the steps, and `[New simulator]`. When x86sim itself gives up on a boot (the
  device goes off again), opening fails within `backend.x86sim.boot_off_grace` with that reason instead of waiting
  out `boot_wait`.
- An app that closes right after it opens is a crash with its reason on a red strip, never "running".
- Closed: no device; the tabs stay readable.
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
- Git repositories are chosen when a simulator is opened; they are not kept here.

### Agents
- Header: `Agents` · `[+ Connect an agent]`.
- The dialog: the client (Claude Code, Codex, Gemini CLI, VS Code, another), a name, how long it works, and for team
  admins whether it acts as them or as a team agent with its own role. The result is the finished command or
  settings block with the token in it, and a copy button. The token is shown only there.
- Rows: the connected agents (name, role, last used, expires) · `⋯` disconnect.
- "See the tools" opens a searchable list; the tools are not printed on the page.
- Agents that sign in by themselves (OAuth) are approved on their own consent page and appear in the same list.

### Team
- Header: `Team` · `[+ Invite]`.
- **Invite**, field by field: e-mail (optional: with one, only that person can use the link) · role, four choices with
  one line each · how long the link works. The result: the link with a copy button, until when it works, and
  "Write an e-mail" when an address was given.
- `Members | Activity | Settings`. Members and open invitations are one list; a member's role is changed in place,
  removing them or revoking an invitation is in `⋯`. Activity reads as sentences. Settings holds the team's name and
  "Leave this team".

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
- The machine's CPU, memory and disk, then a card per engine: state, a few facts, devices running.
- An engine: `Overview` · `Devices` · what only it has.
  - Overview: version, host, Xcode, memory and load, how many more simulators fit; pre-translation (x86sim) with its
    state, progress, "stuck" when it stands still, and `Update now` / `Stop`; set-up items that are optional, each
    with the line that adds it.
  - Devices: every device with its state, CPU and memory, who uses it, `Start` / `Stop`.
  - xnulinux › macOS: the hosted macOS's screen. Click it and the mouse and the keyboard go to macOS; `Type text` and
    `Send keys` cover what a browser keeps for itself (⌘ Space, ⌘ Tab, ⌘ W, ⌘ Q). The picture follows about a second
    behind (the hosted kernel renews it once a second).
  - xnulinux › Log: the host kernel's log about the hosted system.
  - x86sim › "Its own console": x86sim's page over the whole window, for its inspector and network tools. Its
    Versions, Pre-translate and Settings pages stay closed there: x86sim opens them only to its owner.

### Settings (admin)
- `General`: name, version, address, settings file; restart; the update and backup commands.
- `People`: every account. `[+ Add person]` is the invite dialog with a name and a team choice; the result is the
  link where the person sets a password. `⋯`: password link, admin right, disable, delete.
- `Teams`: `[+ New team]`; `⋯`: switch to it, its limit of running simulators, delete.
- `Activity`: what happened in the whole installation, as sentences.
- `Logs`: Graftdeck's own log with search, level and part.
- `Advanced`: the settings file with check, save, save and restart; the settings in effect beside it.

## Look
- System font, 14 px. Titles 20 px, section titles 13 px semibold in sentence case.
- Neutral grays, one accent, 8 to 10 px radius, 1 px borders, no gradients. Light and dark follow the system; the
  account menu can fix one.
- Rows 52 px, buttons 32 px (38 px on phones). A focus ring on every control.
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
- Warm devices (x86sim's pool), which would take the minutes out of opening a simulator.
- Saved states, the device's environment in one place (dark mode, language, location, permissions), test runs.
- A faster macOS picture (the hosted kernel's `fb_dump_ms`), text beyond the US layout, an agent tool for macOS input.
- A settings form: General shows values; changes go through Advanced.
