# Panel design

How the panel is laid out and why. The code follows this file: when a screen changes, this file changes with it.

## Who uses it and for what

| Person | Wants to |
| --- | --- |
| Developer without a Mac | run their app on an iPhone simulator, use it, see why it failed |
| Someone with an AI agent | connect the agent, watch what it does, take over |
| Team owner | invite people, give them a role, see who did what |
| Installation admin | add an Xcode or iOS version, keep the engines healthy, change settings |

## Rules

1. **The task comes first.** The first screen shows what is running and one button to start something.
2. **One primary action per screen**, top right. Everything else is secondary or in a `⋯` menu.
3. **No paragraphs of explanation.** A label, a one-line empty state, and a `?` hint where a word needs it.
4. **Engines are plumbing.** A developer never has to choose or understand one; it shows as a small label and in Admin.
5. **Names, not ids.** Ids, paths and raw keys live in an "Info" tab for troubleshooting.
6. **Creating something is a dialog with a result**: the link, the command or the new row, ready to copy. Never
   "now paste this value into that other box".
7. **The UI shows only what works.** A feature an engine lacks is absent, not disabled with an apology.
8. **Phones are first-class**: bottom tab bar, lists instead of tables, dialogs as full-height sheets.

## Menu

```
Simulators      what is running, history, start one          everyone
Apps            uploaded apps, projects and repositories      everyone
Agents          connect an AI agent, its tokens               everyone
Team            members, invitations, activity                everyone (changes: admins)
── Admin ──                                                  installation admins
Xcode & iOS     Xcode and simulator versions, per engine
Engines         health, devices, engine features, macOS
Settings        general · people · organizations · logs · advanced
```

- The account menu (bottom of the side bar): your account, organization switch (only with two or more), theme, sign out.
- Phones: a bottom bar with Simulators, Apps, Agents, Team and "More" (Admin and the account).
- Host CPU, memory and disk move from the top bar to Engines.

Old → new: Home + Sessions → Simulators. Simulators (admin) → Engines › Devices. Xcode → Xcode & iOS.
Users & organizations → Settings › People, Organizations. Logs → Settings › Logs. Your account → account menu.

## Screens

### Simulators
- Header: `Simulators` · `[+ New simulator]`.
- `Running | History`, and `Mine | Everyone` when the team has other sessions.
- Running: cards (app or "Empty simulator", device · iOS, who, since, state). A card that is still opening shows the
  step it is on. Click opens the simulator.
- History: a list (app, device, who, when, how it ended) with a search box.
- Empty: "No simulator is running" and the button. Admins with setup left see a slim "Finish setup" strip.

### New simulator (dialog)
1. **App**: `No app` · `From Apps` · `Upload` · `Git repository` · (`Folder on the server`, admins).
2. **Device** and **iOS version** (newest by default).
3. `Advanced`: engine, scheme.
`[Open]` goes straight to the simulator screen, which shows the steps while it opens.

### A simulator
```
← Simulators   WUW TV · iPhone 17 Pro · iOS 27.2   ● running      [Run again] [Screenshot] [Record] [Share] [Stop]
┌──────────────────────────────┬──────────────────────────────────────────┐
│                              │  Activity | Logs | Apps | Files | Info   │
│        the device, live      │  (scrolls on its own)                    │
│                              │                                          │
└──────────────────────────────┴──────────────────────────────────────────┘
```
- Opening: the left side shows the steps (copy · start device · build · install · open) with their times.
- Failed: the left side says what failed in one sentence, what to do, and the last log lines; `[Try again]`.
- Closed: no device; the tabs stay readable.
- An app that closes right after it opens is reported as a crash with its reason, not as "running".
- Phones: the device takes the width; actions fold into `⋯`; the tabs open as a sheet from the bottom.

### Apps
- Header: `Apps` · `[+ Add app]` (upload, or a Git repository). Dropping a file on the page uploads it.
- Rows: name, kind (project · simulator app · device build), bundle id, size, added by, when · `[Run]` · `⋯` delete.
- A device build carries a note: built for a real iPhone, may not start in a simulator.

### Agents
- Header: `Agents` · `[+ Connect an agent]`.
- The dialog: pick the client (Claude Code, Codex, Gemini CLI, VS Code, other), then "sign in from the agent" (no token)
  or "with a token" (name, role, expiry). The result is the finished command with the token in it, and a copy button.
- Rows: connected agents and tokens (name, role, last used, expires) · `[Revoke]`.
- "What agents can do" opens a searchable list of the tools; it is not printed on the page.

### Team
- Header: `Team` · `[+ Invite]`. The dialog: e-mail (optional), role as four choices with one line each, expiry.
  The result is the link with copy and "send by e-mail".
- `Members | Activity | Organization`. Members and open invitations are one list. Activity reads as sentences.

### Xcode & iOS (admin)
- With two or more engines: an engine switch at the top. Everything below belongs to that one engine.
- **Xcode**: the version in use · `[Change Xcode]` (a dialog: upload a .xip, a link, the Apple Account, or a file
  already in the library).
- **iOS versions**: Installed (with `[Remove]`), then Available (`[Download]`), filtered to iOS; other platforms and
  betas are filters.
- **Xcode files**: the .xip files kept on this machine.
- Running downloads and installs show as a strip at the top of the page, wherever they were started.

### Engines (admin)
- A card per engine: state, host, CPU · memory · disk, simulators running. Click opens the engine.
- An engine: `Overview` (checks in plain words) · `Devices` · the engine's own features (x86sim: pre-translation,
  warm devices, Apple Account, its console; xnulinux: the macOS screen with mouse and keyboard, restart, its log).

### Settings (admin)
- `General` (name, address, version and how to update) · `People` · `Organizations` · `Logs` · `Advanced` (the file).
- People: `[+ Add person]` uses the same dialog as Team › Invite, with an organization choice.

## Look
- System font, 14 px base. Titles 20 px, section titles 13 px semibold in sentence case (no small caps).
- Neutral grays, one accent, 8 px radius, 1 px borders, no gradients. Light and dark follow the system.
- Rows 44 px, buttons 32 px (40 px on phones). Focus rings on every control.
- Loading shows the shape of what comes (skeleton rows), never a blank page.

## Code
- `web/index.html`, `web/app.css`, and one script per area in `web/js/`: `core.js` (helpers, router, dialog, menu,
  tabs), `auth.js`, `simulators.js`, `apps.js`, `agents.js`, `team.js`, `versions.js`, `engines.js`, `settings.js`.
- No build step and no third-party code: plain scripts served from the binary.
