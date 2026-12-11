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
          ├─ mcp              graftdeck tools + the backends' device tools bound to a session; scopes agent/team/admin
          ├─ tokens           agent tokens (hash only, label, scope, expiry, revoke)
          ├─ relay            reverse proxy to the device UI; X-Frame-Options dropped, frame-ancestors = the panel
          └─ backend          interface + optional capabilities (type assertions):
               x86sim    CLI through `command`/`shell` (local, container, VM); serve API (links, phones, audit,
                         limits); its MCP client (device tools)
               xnulinux  ssh to the hosted macOS (xcodebuild, simctl); ssh to its Linux host (module, conf,
                         framebuffer → fb2png)
state: ~/.graftdeck/{graftdeck.json, panel.token, agent-tokens.json, sessions/<id>/, logs/graftdeck.jsonl, projects/, xcodes/}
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
Every event carries the actor of that call: `human:<name>` from the panel or the CLI, `agent:<token label>` from MCP,
`system:device-check` / `system:reaper` from housekeeping. Device tool calls are events too (`tool.<name>`, arguments
summarised), and the backend's own audit of MCP calls is merged into the timeline.

## Security
The panel token is the owner's (0600, made on first start). Agents get their own tokens; an agent-scope token reaches
only the sessions it opened. Browser actions must come from the panel's origin. The relay keeps the backend's own token
checks and allows only the panel to frame its pages. Listen addresses default to loopback.

## Measured costs that shaped the design (lab, x86sim under FEX, 11 Dec)
A new build's install takes 29–39 s and its first launch 16–22 s; relaunching the same build takes 2.5 s. So `Run`
fingerprints the built app and skips the install when it matches the last install (falling back to an install when
the launch then fails, and forgetting the fingerprint when Graftdeck uninstalls the app).

## Not done yet (open)
- x86sim's hub (`x86sim serve`) once restarted a slow first boot under FEX and the restarted boot stalled; another
  boot with the hub running and one without it finished (notes/upstream-issues.md #24, one case, cause not verified).
  simbox's docs report ~26 s boots on a native x86 laptop (not measured by us).
- x86sim's own pools, limits editing and runtime downloads are reached through its hub (embedded), not rebuilt.
- MCP progress notifications, cancellation and file upload URLs (x86sim has them; Graftdeck passes results only).
- xnulinux live input (its stream page needs GStreamer webrtc on the Linux host); the panel shows its framebuffer.
- Upgrades (`graftdeck upgrade`, verify, rollback) and Xcode .xip preparation into a backend.
