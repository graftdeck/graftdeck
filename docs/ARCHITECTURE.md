# Graftdeck architecture (14 Dec 2026)

Working name "graftdeck" (config `name`). Goal: iOS and Android development for people and AI agents without a Mac,
on any host, managed from one panel by whoever installed it.

```
browser ──► panel :7390 ─────────────┐  JSON API (docs/API.md), page (internal/panel/web/), /mcp (docs/AGENTS.md)
            relay :7391 ──► backend device UI (x86sim serve: live screen, touch, keys, its hub)   [frames: panel only]
agent ────► /mcp  or  `graftdeck mcp` (stdio)
                 │
          graftdeck (one Go binary, stdlib only)
          ├─ session.Manager  sessions on any enabled backend; step deadlines; one operation per session (flock);
          │                   device check (lost/back, lost_close); reaper (dead worker, idle_timeout, max_lifetime)
          ├─ panel            pages: devices, apps, agents, team, platforms, engines, settings; jobs
          ├─ mcp              graftdeck tools + the backends' device tools bound to a session; by role
          ├─ identity         users, organizations, roles, invitations, sessions, tokens, OAuth clients, CI trusts
          ├─ vault            per-organization encrypted secrets (secrets.key, secrets.json) for device_type_secret
          ├─ relay            reverse proxy to the device UI; X-Frame-Options dropped, frame-ancestors = the panel
          └─ backend          interface + optional capabilities (type assertions):
               x86sim    CLI through `command`/`shell` (local, container, VM); serve API (links, phones, audit,
                         limits); pools and saved states; its MCP client (device tools)
               android   Cuttlefish (`cvd`), Google's Android Emulator or physical phones over `adb`; scrcpy live
                         screen; 20 Android device tools; Gradle, instrumentation tests and Maestro flows
               xnulinux  ssh to the hosted macOS (xcodebuild, simctl, optional simslim); ssh to its Linux host
                         (kernel module or vmapple KVM guest, framebuffer → fb2png, hosted input)
state: ~/.graftdeck/{graftdeck.json, identity.json, audit.jsonl, panel.token, secrets.key, secrets.json,
       sessions/<id>/, logs/graftdeck.jsonl, projects/, uploads/, checkouts/, xcodes/, saved-x86sim/, android/}
```

## Backend capabilities
Required: Create, Boot, Release, Sync, Build, Install, Launch, Screenshot, Exec, Health. Optional, each checked at
run time so the panel and the tools show only what works and say why for the rest: AppManager (list, terminate,
uninstall), DeviceLister, DeviceControl, Catalog (device models), ModelNoter, Toolchain (Xcode, runtimes, setup
checks), LiveViewer (device UI links), SessionLiveRelay (panel-hosted live screen relay), DeviceTools (MCP device
tools), Auditor (agent calls), AppLogger, Recorder, Extras (backend pages), LinkManager, Fingerprinter, RuntimeManager,
XcodeInstaller, AppleAccount, LoadReporter, HostedOS (status and screen of a hosted operating system), HostedFramer,
HostedInput, HostedStopper, ImageFetcher, StateSaver, TestRunner, Pooler, ADBTunneler, DeviceBuildRunner.

## Sessions
A session is a lease: a device on one backend, a workspace copy of the project, its own event log. `Prepare` records it
(the caller has the id at once), `Start` creates and boots the device (the worker process is recorded, so a session
whose opener died is closed by housekeeping right away). `Run` syncs, builds, installs and launches with a deadline per
step and an event per step (install and launch apart), holding the session's operation lock. `Down` needs no lock (a
hung run never blocks a close), revokes the session's live links, stops leftover boot waiters and releases the device.
Housekeeping checks live devices (`session.device_check`), closes sessions that stay lost past `session.lost_close`
(default `10m`), reaps sessions stuck preparing or closing, and closes ready sessions unused past
`session.idle_timeout` (default `2h`) or open longer than `session.max_lifetime` (default `12h`).

A person can take a session's device over in the panel (`internal/session/control.go`). The hold is in the session's
record (`control`: who, since, until), so every process sees it. While it lasts, whatever acts on the device for an agent
(a token, local or not) is refused with `ErrHeld`: device tools, runs, tests, app actions, secrets, WebDriver commands, new
control links and adb tunnels, and closing the session. Calls that act and are under way are cancelled; a call registers
first and then reads the record, so neither side misses the other. Tools that only look (`backend.x86sim.watch_tools`,
Android tools marked `readOnlyHint`) go on. It ends on **Hand back**, after `session.takeover` (default `30m`) or with
the session. It keeps people and agents out of each other's way; it is not a security boundary: a build or test that was
already running finishes, and a control link or adb tunnel opened before keeps working.

## Who did what
Every session belongs to an organization and an owner (`user:<id>`, `token:<id>` for an agent token, or `local`). Every
event carries the actor of that call: the signed-in person's name, the token's name (`agent`), or `system:device-check`
/ `system:reaper` from housekeeping. Device tool calls are events too (`tool.<name>`, arguments summarised), and the
backend's own audit of MCP calls is merged into the timeline. Changes to accounts, roles, tokens, Xcode and runtimes go
to `audit.jsonl`.

## Accounts and access (internal/identity, internal/panel/auth.go)
Users, organizations, members with a role, invitations, browser sessions, personal and agent tokens, OAuth clients,
CI trust rules and reset links live in one JSON document (`identity.json`, 0600) written atomically under a file lock,
so the serving process and `graftdeck users` on the machine never overwrite each other. Organization secrets live
encrypted with AES-256-GCM in `secrets.json` under the key in `secrets.key` (`internal/vault`). Secrets are stored as SHA-256 (tokens,
links, sessions) or PBKDF2-SHA256 (passwords). A request resolves to a principal (a user in the organization their
browser works in, a token with its role, or this machine's setup key); every route declares the permission it needs
and session routes also check the session's organization and owner (deny by default; a test walks every route). The
MCP server gets the same principal, so an agent sees exactly what its role allows.

## Apps for sessions (internal/projects)
A file comes in by resumable chunks (`Upload-Offset`), is unpacked with every path and link checked to stay inside its
folder and with size and file-count limits, then recognized: a project (built by the engine) or a built `.app` /
`.ipa` (bundle id read from its Info.plist, XML or binary; installed without a build). A git repository is a shallow
https clone. Uploads and checkouts are removed after `uploads.keep_days` unless a live session uses them. A finished
upload is recognized once and remembered in its `meta.json` (kind, name, bundle id, simulator or device build), so
the organization's library (`GET /api/apps`) lists without unpacking; any member who may open sessions runs from it,
and each run counts as use.

## MCP sign-in and CI OIDC (internal/panel/oauth.go, internal/panel/api_ci.go)
Graftdeck is the protected resource and its own OAuth 2.1 authorization server (MCP revision 2026-07-28): resource and
server metadata, Client ID Metadata Documents (fetched with SSRF guards) and dynamic registration, PKCE S256, resource
indicators, `iss` in the redirect, rotating refresh tokens. Its access tokens are accepted at `/mcp` and the upload
endpoints only. `POST /oauth/ci/github` exchanges a GitHub Actions OIDC ID token matching an organization's CI trust
rule for a short-lived agent token (`viewer` or `developer`).

## Security
The setup key (`panel.token`, 0600) creates the first account and stays a bearer key for the machine itself: a request
from another address, or one a proxy passed on, is refused with it. Browser
actions must come from the panel's origin; cookies are HttpOnly, SameSite=Lax and Secure behind https. Sign-in, setup,
invitation and reset tries are throttled per address and e-mail. The relay keeps the engine's own token checks, hands
out watch-only links to those who may only watch, and allows only the panel to frame its pages. Listen addresses
default to loopback.

## Measured costs that shaped the design (lab, x86sim under FEX, 11 Dec)
A new build's install takes 29–39 s and its first launch 16–22 s; relaunching the same build takes 2.5 s. So `Run`
fingerprints the built app and skips the install when it matches the last install (falling back to an install when
the launch then fails, and forgetting the fingerprint when Graftdeck uninstalls the app).

## Not done yet (open)
- OpenID Connect sign-in, two-factor codes, a container image, an OpenAPI document, Prometheus metrics.
- MCP 2026-07-28 `subscriptions/listen` and `notifications/tasks`: Graftdeck offers no list-change notifications
  (it does not advertise `listChanged`) and tasks are polled; tasks live in memory only.
- Xcode `.xip` preparation by Graftdeck itself for engines that have no installer of their own.
