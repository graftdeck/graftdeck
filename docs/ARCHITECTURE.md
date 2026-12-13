# Graftdeck architecture (11 Dec 2026)

Working name "graftdeck" (config `name`). Goal: iOS development for people and AI agents without a Mac, on any host,
managed from one panel by whoever installed it.

```
browser ──► panel :7390 ─────────────┐  JSON API (docs/API.md), page (web/), /mcp (agents, docs/AGENTS.md)
            relay :7391 ──► backend device UI (x86sim serve: live screen, touch, keys, its hub)   [frames: panel only]
agent ────► /mcp  or  `graftdeck mcp` (stdio)
                 │
          graftdeck (one Go binary, stdlib only)
          ├─ session.Manager  sessions on any enabled backend; step deadlines; one operation per session (flock);
          │                   device check (lost/back); reaper (dead worker → closed at once); timeline
          ├─ panel            pages: overview, sessions, simulators, agents, xcode, backends, logs, settings; jobs
          ├─ mcp              graftdeck tools + the backends' device tools bound to a session; by role
          ├─ identity         users, organizations, roles, invitations, sessions, tokens, OAuth clients
          ├─ relay            reverse proxy to the device UI; X-Frame-Options dropped, frame-ancestors = the panel
          └─ backend          interface + optional capabilities (type assertions):
               x86sim    CLI through `command`/`shell` (local, container, VM); serve API (links, phones, audit,
                         limits); its MCP client (device tools)
               xnulinux  ssh to the hosted macOS (xcodebuild, simctl); ssh to its Linux host (module, conf,
                         framebuffer → fb2png)
state: ~/.graftdeck/{graftdeck.json, identity.json, audit.jsonl, panel.token, sessions/<id>/, logs/graftdeck.jsonl, projects/, uploads/, checkouts/, xcodes/}
```

## Backend capabilities
Required: Create, Boot, Release, Sync, Build, Install, Launch, Screenshot, Exec, Health. Optional, each checked at
run time so the panel and the tools show only what works and say why for the rest: AppManager (list, terminate,
uninstall), DeviceLister, DeviceControl, Catalog (device models), Toolchain (Xcode, runtimes, setup checks),
LiveViewer (device UI links), DeviceTools (MCP device tools), Auditor (agent calls), AppLogger, Recorder, Extras
(backend pages), LinkManager, HostedOS (status and screen of a hosted operating system).

## Sessions
A session is a lease: a device on one backend, a workspace copy of the project, its own event log. `Prepare` records it
(the caller has the id at once), `Start` creates and boots the device (the worker process is recorded, so a session
whose opener died is closed by housekeeping right away). `Run` syncs, builds, installs and launches with a deadline per
step and an event per step (install and launch apart), holding the session's operation lock. `Down` needs no lock (a
hung run never blocks a close), revokes the session's live links, stops leftover boot waiters and releases the device.

## Who did what
Every session belongs to an organization and an owner (`user:<id>`, `token:<id>` for an agent token, or `local`). Every
event carries the actor of that call: the signed-in person's name, the token's name (`agent`), or `system:device-check`
/ `system:reaper` from housekeeping. Device tool calls are events too (`tool.<name>`, arguments summarised), and the
backend's own audit of MCP calls is merged into the timeline. Changes to accounts, roles, tokens, Xcode and runtimes go
to `audit.jsonl`.

## Accounts and access (internal/identity, internal/panel/auth.go)
Users, organizations, members with a role, invitations, browser sessions, personal and agent tokens, OAuth clients and
reset links live in one JSON document (`identity.json`, 0600) written atomically under a file lock, so the serving
process and `graftdeck users` on the machine never overwrite each other. Secrets are stored as SHA-256 (tokens,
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

## MCP sign-in (internal/panel/oauth.go)
Graftdeck is the protected resource and its own OAuth 2.1 authorization server (MCP revision 2026-07-28): resource and
server metadata, Client ID Metadata Documents (fetched with SSRF guards) and dynamic registration, PKCE S256, resource
indicators, `iss` in the redirect, rotating refresh tokens. Its access tokens are accepted at `/mcp` and the upload
endpoints only.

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
- Warm simulators through x86sim's pools; with one simulator running, a second cold boot on the lab's 6-vCPU FEX VM ran
  past 15 minutes (load 31–67). A failed boot now records the engine's load in the timeline.
- xnulinux input (xnulinux's `xnu-input.py` events showed no visible effect when tried); its console is watch only.
- OpenID Connect sign-in, two-factor codes, a container image, an OpenAPI document, Prometheus metrics.
- MCP 2026-07-28 `subscriptions/listen` and `notifications/tasks`: Graftdeck offers no list-change notifications
  (it does not advertise `listChanged`) and tasks are polled; tasks live in memory only.
- Xcode `.xip` preparation by Graftdeck itself for engines that have no installer of their own.
