# Graftdeck for AI agents

Graftdeck gives an agent an iOS simulator and an Xcode build on a machine that may not be a Mac, through one MCP
server. Everything an agent does lands in the session's timeline, which the person who runs Graftdeck watches in the
panel (and can take over: the live screen in the panel is the same device).

## Connect

| Where the agent runs | How |
|---|---|
| On the Graftdeck machine | `claude mcp add graftdeck -- graftdeck mcp` (stdio; every session, no installation tools; `GRAFTDECK_MCP_ADMIN=1` adds them) |
| Anywhere that reaches the panel | `claude mcp add --transport http graftdeck http://<panel>/mcp --header "Authorization: Bearer <agent token>"` |
| Any MCP client | `{"mcpServers":{"graftdeck":{"type":"http","url":"http://<panel>/mcp","headers":{"Authorization":"Bearer <agent token>"}}}}` |

Agent tokens are made in the panel (Agents > Agent tokens): one per agent, with a label (the name the timelines show),
a scope, an expiry (at most `agents.max_ttl_days`, 30 by default) and a Revoke button. The panel token also works
(scope owner) but is the installation's master key: do not give it to agents.

| Scope | Tools | Sessions |
|---|---|---|
| agent | session and device tools | only the ones this token opened |
| team | + `devices_list`, `logs_query` | every session |
| admin | + `config_get`, `config_set`, `restart`, `device_power` | every session |

## The loop

```
session_open {project: "MyApp", device: "iPhone 17 Pro"}      -> {"session": "2026…-ab12cd", "state": "preparing"}
session_wait {session, timeout_s: 300}                        -> ready (a cold device boots in minutes)
session_run  {session}                                        -> {"running": "com.me.MyApp", "build_ms": 14362}
device_snapshot {session}                                     -> the screen as elements with refs (@e3 button "Save")
device_tap {session, target: "@e3"} / device_type {...}       -> the screen after it settled
session_app_log {session, bundle_id}                          -> os_log and the last crash report
(edit code) -> session_run again
session_close {session}
```

- `project` is a folder under Graftdeck's projects folder (`paths.projects`) or an absolute path.
- `session_run` copies the project again every time (only changed files rebuild), builds for the session's own
  simulator, installs and launches it. A build failure returns the end of the build log.
- Every step has a deadline (`session.timeouts.*`); a dead simulator makes the session **lost** (the tools say so)
  instead of hanging.
- One operation runs per session at a time (a second `session_run` during a build is refused with the running
  operation's name); device tools are not blocked by a build.

## Tools

Graftdeck's own tools: `status`, `backends`, `sessions_list`, `session_open`, `session_wait`, `session_get`,
`session_run`, `session_screenshot` (PNG), `session_apps`, `session_app` (launch, terminate, uninstall),
`session_app_log`, `session_timeline`, `session_live_link` (a browser link to the live screen for a person),
`session_record` (MP4), `session_close`, `devices_models`, `devices_list`, `device_power`, `xcodes_list`,
`logs_query`, `config_get`, `config_set`, `restart`, and `session_exec` when `panel.allow_exec` is on.

Device tools (`device_*`): the backend's own MCP tools that act on one device (x86sim: about a hundred: `snapshot`,
`tap`, `type`, `swipe`, `scroll`, `wait_for`, `expect`, `batch`, `app_logs`, `screenshot`, `open_url`, `sim_location`,
`sim_privacy`, `web_*`, `ax_*`, `debug_*`, `xctest_run`, …). Graftdeck replaces their `phone` argument with `session` and
fills in that session's device (in `batch`, every step's own `phone` is removed and a step with a tool Graftdeck does not
offer refuses the call), so an agent never holds the backend's tokens. A tool's arguments were checked on 11 Dec: no
forwarded x86sim tool names a device other than through `phone`. Tools that
act on the host or delete devices are not offered (`backend.x86sim.deny_tools`). Their descriptions are x86sim's own;
`tools/list` shows them all with read-only / destructive hints.

## What Graftdeck never does through MCP

No tool takes an Apple ID, a password or signing keys; Apple's licence and sign-in stay with the person at the machine.
No tool installs Apple software. `config_set` writes only a configuration Graftdeck validates first (the old file is kept
as `.bak`), and it applies after `restart`.
