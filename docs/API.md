# Graftdeck panel API

The panel is a page over this JSON API; scripts and agents can use it directly.

**Authentication.** A browser signs in (`POST /api/auth/login`) and gets an HttpOnly cookie. A script sends
`Authorization: Bearer <token>`: a personal or agent token from the AI agents page, or, on the machine itself, the setup
key in `panel.token` (an installation admin). Tokens from the MCP sign-in work only at `/mcp` and `/api/uploads`.
Actions (POST, PUT, DELETE) carried by a cookie must come from the panel's own origin; a bearer token needs none.

**Permissions.** Every route declares one (a test walks them all): *public*, *signed in*, or a role in the
organization the caller works in (*view*: viewer and up, *use*: developer, *manage*/*members*/*tokens*: admin,
*org*: owner) or *instance* (installation admin). A session route also checks the session: another organization's
session is a 404; watching needs *view*, driving needs to be its owner or an admin.

**Errors** are `{"error": "..."}` with 400 (bad input), 401 (sign in), 403 (your role may not), 404, 409 (busy or at a
limit), 429 (too many sign-in tries: `Retry-After`), 501 (the engine cannot do it: the message says why) or 500.
Long actions answer `202` with a job (`{"id","kind","session_id","title","state":"running"}`); follow it in
`GET /api/jobs/{jid}` (with its log) or in the session's timeline.

## Signing in (public)

| Method | Path | |
|---|---|---|
| GET | `/api/auth/state` | `{setup_needed, signed_in, name, version}` |
| POST | `/api/auth/setup` | `{code, email, name, password, org}`: the first account (code = `panel.token`) |
| POST | `/api/auth/login` · `/api/auth/logout` | `{email, password}` |
| POST | `/api/auth/invite` · `/api/auth/invite/accept` | `{secret}` → the invitation; accept `{secret, email, name, password}` (or signed in: `{secret}`) |
| POST | `/api/auth/reset` · `/api/auth/reset/use` | `{secret}` → the account; use `{secret, password}` |

Secrets travel in bodies, never in paths (the access log records paths).

## You and your organization

| Method | Path | Needs | |
|---|---|---|---|
| GET, PUT | `/api/me` | signed in | user, organizations, role, permissions; PUT `{name}` |
| POST | `/api/me/password` | signed in | `{current, new}` (other browsers are signed out) |
| GET | `/api/me/browsers` · POST `/api/me/browsers/{bid}/end` | signed in | where you are signed in |
| POST | `/api/me/org` · `/api/me/leave` | signed in · view | switch organization · leave it |
| GET, POST | `/api/tokens` · POST `/api/tokens/{tid}/revoke` | signed in | personal tokens; agent tokens for admins: `{kind: personal\|agent, label, role, ttl_days}` → `{token, record}` (shown once) |
| GET, PUT | `/api/org` | view · org | members, live sessions; PUT `{name}` |
| PUT, DELETE | `/api/org/members/{uid}` | members | `{role}`; only owners touch owners, nobody grants above their own role |
| GET, POST | `/api/org/invites` · POST `/api/org/invites/{iid}/revoke` | members | `{role, email?, note?, ttl_days}` → `{url}` |
| GET | `/api/audit[?all=1][&limit=N]` | members | the organization's activity (`all`: installation admins) |

## Sessions and apps

| Method | Path | Needs | |
|---|---|---|---|
| GET | `/api/sessions[?live=1]` | view | the organization's sessions with `can_drive` and `mine` |
| POST | `/api/sessions` | use | `{backend, device, runtime, run, scheme}` and one of `{upload}`, `{git, git_ref}`, `{project}` → 202 job |
| POST | `/api/uploads` | use | `{name, size}` → `{upload, url, chunk}` |
| PUT, GET | `/api/uploads/{uid}` | use | PUT a chunk with `Upload-Offset: <bytes sent>` (409 + the right offset when it differs); GET where to resume |
| GET | `/api/sessions/{id}` · `/timeline` · `/events[?follow=1]` · `/apps` · `/applog?bundle=` · `/files/{kind}/{name}` | watch | |
| GET | `/api/sessions/{id}/live` | watch | `{url, expires, control}`: the live screen (watch-only for those who may not drive) |
| POST | `/api/sessions/{id}/run` · `/screenshot` · `/record/{start\|stop}` · `/apps/{bundle}/{action}` · `/down` | drive | |
| POST | `/api/sessions/{id}/exec` | drive + instance | `{cmd}` (only with `panel.allow_exec`) |
| GET | `/api/options` | use | engines with device models, server projects, app sources |
| GET | `/api/jobs` · `/api/jobs/{jid}` | view | jobs of sessions you see (and installation jobs for admins), one with its log |
| GET | `/api/info` | view | name, version, engines' health, session counts of your organization |
| GET | `/api/agents/tools` | view | the MCP tools an agent with your role gets |

## Installation (installation admins)

| Method | Path | |
|---|---|---|
| GET, POST | `/api/admin/users` | accounts; POST `{email, name, org, role}` → `{url}` (a link where the person sets a password) |
| PUT, DELETE | `/api/admin/users/{uid}` · POST `/api/admin/users/{uid}/reset` | `{instance_admin, disabled}`; a reset link |
| GET, POST | `/api/admin/orgs` · PUT, DELETE `/api/admin/orgs/{oid}` | organizations; `{name}`; `{limits: {live_sessions}}` |
| GET | `/api/xcodes` | the Xcode each engine uses, what it can do, the Xcode library |
| POST | `/api/xcodes/uploads` · PUT, GET `/api/xcodes/uploads/{uid}` | an .xip into the library (resumable, like uploads) |
| POST | `/api/xcodes/add` | `{url}` (https, resumable) or `{path}` on the machine → 202 job |
| DELETE | `/api/xcodes/files/{file}` | |
| POST | `/api/engines/{name}/xcode/install` | `{file}` → 202 job: the engine builds with it |
| GET, POST | `/api/engines/{name}/account` · `/api/engines/{name}/xcode/download` | the engine's Apple Account status; `{version}` → 202 job |
| GET | `/api/engines/{name}/runtimes[?fresh=1]` | the runtime catalogue (installed marked) |
| POST | `/api/engines/{name}/runtimes/{build}/{fetch\|check-delete\|delete}` | → 202 job |
| GET | `/api/devices` · POST `/api/devices/{backend}/{id}/{start\|stop}` | every engine's simulators |
| GET | `/api/backends` · `/api/backends/{name}/extras` · `/screen` · `/log` · `/ui` | engines: health, own state, hosted screen and kernel log, console link |
| POST | `/api/backends/{name}/links/{id}/revoke` | revoke an engine access link |
| GET | `/api/agents` | agents seen in the engines' MCP audits |
| GET | `/api/logs?q=&level=&component=&session=&limit=` | Graftdeck's own log, newest first |
| GET, PUT | `/api/config` · POST `/api/restart` | settings (PUT `{text, dry_run, restart}` validates first) |

## MCP and its sign-in (public endpoints for MCP clients)

| Method | Path | |
|---|---|---|
| POST, DELETE | `/mcp` | Graftdeck's MCP server, Streamable HTTP (docs/AGENTS.md); 401 with `WWW-Authenticate: Bearer resource_metadata=…` |
| GET | `/.well-known/oauth-protected-resource[/mcp]` | RFC 9728 |
| GET | `/.well-known/oauth-authorization-server` | RFC 8414: S256 PKCE, Client ID Metadata Documents, dynamic registration |
| POST | `/oauth/register` | RFC 7591 for public clients |
| GET | `/oauth/authorize` | checks the request, then the consent page (`/#/authorize?…`) |
| POST | `/oauth/token` | `authorization_code` (PKCE, resource) and `refresh_token` (rotating) |
| POST | `/api/oauth/consent` · `/api/oauth/decide` | the consent page's calls (signed in) |
