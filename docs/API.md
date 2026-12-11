# Graftdeck panel API

The panel is a page over this JSON API; scripts and agents can use it directly. Authentication: `Authorization:
Bearer <panel token>` (or the cookie a browser gets from `?t=<token>`). Actions (POST, PUT) from a browser must come
from the panel's own origin (`panel.public_url`); a bearer token needs no origin. Agent tokens are accepted at `/mcp`
only. Errors are `{"error": "..."}` with 400 (bad input), 404, 409 (the session is busy: the message names the running
operation), 501 (the backend cannot do it: the message says why) or 500.

Long actions answer `202` with a job (`{"id","kind","session_id","title","state":"running"}`); follow it in
`GET /api/jobs` or in the session's timeline.

## Sessions
| Method | Path | |
|---|---|---|
| GET | `/api/sessions[?live=1]` | sessions, newest first |
| POST | `/api/sessions` | `{backend, device, project, run, scheme}` → 202 job (the session exists at once, preparing) |
| GET | `/api/sessions/{id}` | record, files (logs, screenshots, recordings), jobs, the backend's capabilities |
| GET | `/api/sessions/{id}/timeline` | Graftdeck events and the agents' MCP calls on its device, oldest first |
| GET | `/api/sessions/{id}/events[?follow=1]` | raw events.jsonl (SSE with follow) |
| POST | `/api/sessions/{id}/run` | `{scheme}` → 202 job: sync, build, install, launch |
| POST | `/api/sessions/{id}/screenshot` | → `{file}` |
| GET | `/api/sessions/{id}/live` | → `{url, expires}`: the live screen (touch, keys) through the relay |
| GET | `/api/sessions/{id}/apps` | installed apps |
| POST | `/api/sessions/{id}/apps/{bundle}/{launch\|terminate\|uninstall}` | |
| GET | `/api/sessions/{id}/applog?bundle=B[&lines=N][&follow=1]` | SSE, one JSON string per line, `event: end` last |
| POST | `/api/sessions/{id}/record/{start\|stop}` | `{max_secs}`; stop → `{file}` |
| POST | `/api/sessions/{id}/exec` | `{cmd}` → `{exit, output}` (only with `panel.allow_exec`) |
| POST | `/api/sessions/{id}/down` | → 202 job: release the device, archive |
| GET | `/api/sessions/{id}/files/{logs\|screenshots\|recordings\|terminal}/{name}[?download=1]` | |

## Installation
| Method | Path | |
|---|---|---|
| GET | `/api/info` | name, version, backends (health, capabilities), host load, session counts, recent jobs |
| GET | `/api/options` | backends with their device models, projects, default device (the new-session form) |
| GET | `/api/devices` | every backend's simulators and the session owning each |
| POST | `/api/devices/{backend}/{id}/{start\|stop}` | → 202 job |
| GET | `/api/backends[?refresh=1]` | health and toolchain of each backend |
| GET | `/api/backends/{name}/extras` | the backend's own state: x86sim host check, limits, access links, pools, version; xnulinux hosted macOS |
| GET | `/api/backends/{name}/screen` | PNG of a hosted system's screen (xnulinux) |
| GET | `/api/backends/{name}/ui` | → `{url, expires}`: the backend's own panel through the relay (x86sim's hub) |
| POST | `/api/backends/{name}/links/{id}/revoke` | revoke a backend access link |
| GET | `/api/xcodes` | Xcode .xip files and each backend's Xcode, runtimes and setup checks |
| GET | `/api/agents` | agents seen in the backends' MCP audits, latest calls, who opened sessions |
| GET, POST | `/api/agent-tokens` | list; `{label, scope: agent\|team\|admin, ttl_days}` → `{token, record}` (shown once) |
| POST | `/api/agent-tokens/{id}/revoke` | |
| GET | `/api/logs?q=&level=&component=&session=&limit=` | Graftdeck's own log, newest first |
| GET, PUT | `/api/config` | the file, effective settings, defaults; PUT `{text, dry_run, restart}` validates then saves (.bak kept) |
| POST | `/api/restart` | restart Graftdeck with the saved configuration |
| POST | `/mcp` | Graftdeck's MCP server (docs/AGENTS.md) |
