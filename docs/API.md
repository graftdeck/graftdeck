# Graftdeck panel API

The panel is a page over this JSON API; scripts and agents can use it directly.

**Authentication.** A browser signs in (`POST /api/auth/login`) and gets an HttpOnly cookie. A script sends
`Authorization: Bearer <token>`: a personal or agent token from the AI agents page, or, on the machine itself, the setup
key in `panel.token` (an installation admin; accepted only from the machine Graftdeck runs on, never through a proxy). Tokens from the MCP sign-in work only at `/mcp` and `/api/uploads`.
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
| GET | `/api/me` | signed in | user, role, permissions and organizations (a bearer token sees only its own organization) |
| PUT | `/api/me` | browser session | `{name}` |
| POST | `/api/me/password` | browser session | `{current, new}` (other browsers are signed out) |
| GET | `/api/me/browsers` · POST `/api/me/browsers/{bid}/end` | browser session | where you are signed in |
| POST | `/api/me/org` · `/api/me/leave` | browser session · view to leave | switch organization or leave it |
| GET | `/api/tokens` | signed in | Personal tokens are visible in the owner's browser session. Listing agent tokens requires organization token-management permission. |
| POST | `/api/tokens` | browser session with *use* for a personal token, organization token-management permission for an agent token | `{kind: personal\|agent, label, role, ttl_days}` → `{token, record}` (shown once). The role cannot exceed your own. |
| POST | `/api/tokens/{tid}/revoke` | personal token owner or organization admin in a browser session for personal tokens, organization token-management permission for agent tokens | Revoke the token. |
| GET, PUT | `/api/org` | view · org | members, live sessions; PUT `{name}` |
| PUT, DELETE | `/api/org/members/{uid}` | members | `{role}`; only owners touch owners, nobody grants above their own role |
| GET, POST | `/api/org/invites` · POST `/api/org/invites/{iid}/revoke` | members | `{role, email?, note?, ttl_days}` → `{url}` |
| GET | `/api/audit[?all=1][&limit=N]` | members | the organization's activity (`all`: installation admins) |
| GET | `/api/org/ci-trusts` | tokens (admin) | `{rules, issuer, audience, exchange}`: the organization's GitHub Actions trust rules, the `aud` a workflow must request and the exchange URL |
| POST | `/api/org/ci-trusts` | tokens (admin), a person signed in or the setup key (not a token) | `{repository: "owner/name", repository_id?, repository_owner_id?, ref?, environment?, workflow?, role?: viewer|developer (developer), max_ttl_seconds?: 300–86400 (10800)}` → `{rule, audience}`. `ref` and `workflow` (`job_workflow_ref`) may end in `*`. `repository_id` and `repository_owner_id` (GitHub's numeric ids, numbers or strings, both or neither; `gh api repos/OWNER/NAME --jq '.id, .owner.id'`) pin the rule to that repository at once; without them the rule takes the ids the organization's rules for the repository are already pinned to (400 when those disagree), else the first run that signs in pins every rule of the organization for the repository (audit `ci_trust.pin`). A pinned rule refuses another repository that later takes the name. 409 for a rule with the same repository, ref, environment and workflow |
| DELETE | `/api/org/ci-trusts/{rid}` | tokens (admin) | deletes the rule and revokes the tokens it gave → `{ok: true, revoked_tokens}` (404 when absent) |
| GET | `/api/org/secrets` | tokens (admin) | `{secrets: [{name, by, created, updated}]}`: names only, never values |
| PUT | `/api/org/secrets/{name}` | tokens (admin) | `{value}` (8–4096 bytes of text, not counting spaces at either end) → `{ok: true, name, replaced}`. Names: a letter, then up to 63 letters, digits, `_ . -`. At most 200 per organization |
| DELETE | `/api/org/secrets/{name}` | tokens (admin) | removes it → `{ok: true}`; 404 when absent |

The secrets routes answer 501 when the vault did not open (Graftdeck's log says why).

## Sessions and apps

| Method | Path | Needs | |
|---|---|---|---|
| GET | `/api/sessions[?live=1]` | view | the organization's sessions with `can_drive` and `mine` |
| POST | `/api/sessions` | use | `{backend, device, runtime, ready, pool, state, run, scheme}` and one of `{upload}`, `{git, git_ref}`, `{project}` → 202 job. For x86sim use an installed runtime build (e.g. `24B8117`) or version. Android uses its configured Cuttlefish or Emulator image (leave `runtime` empty for physical phones). Omit `runtime` for the engine's default. `scheme` applies to source builds with `run: true`. On x86sim, scheme selection is supported for builds that use its Xcode project or workspace builder. |
| GET | `/api/states` | view | `{states: [{id, title, backend, model, runtime, ios_version, size_bytes, saved_by, saved_at}]}` for the current organization |
| POST | `/api/sessions/{id}/state` | drive | `{title}` → 201 saved state. The request waits for x86sim to copy the device and restart it to the home screen. |
| DELETE | `/api/states/{state}` | use | 200 `{ok: true}` after deleting a state in the current organization |
| POST | `/api/uploads` | use | `{name, size}` → `{upload: {id, size, received, done, …}, url, chunk}`: PUT the bytes to `url` (`/api/uploads/{upload.id}`) in parts of at most `chunk` bytes; `upload.id` is what `POST /api/sessions {upload}` takes |
| PUT, GET | `/api/uploads/{uid}` | use | PUT a chunk with `Upload-Offset: <bytes sent>` (409 + the right offset when it differs); GET where to resume |
| GET | `/api/apps` | use | the organization's library: `{apps: [{id, name, title, kind, platform, bundle_id, size, created, last_used, expires, owner_name, mine, can_delete, error}], keep_days, max_mb}` (see below) |
| POST | `/api/apps/platform` | use | `{upload}` or `{project}` → `{platform}`: advisory platform preview for a finished upload or server project (empty for git or unrecognized sources) |
| DELETE | `/api/apps/{id}` | use | the uploader or an admin of the organization; 409 while a live session runs from it |
| GET | `/api/sessions/{id}` · `/timeline` · `/events[?follow=1]` · `/apps` · `/applog?bundle=` · `/applog?foreground=1` · `/foreground` · `/files/{kind}/{name}` | watch | |
| GET | `/api/sessions/{id}/export` | watch | `application/zip`: masked session archive (`README.txt`, `activity.txt`, `activity.jsonl`, text logs, terminal recordings, test summaries/JUnit and this session's `graftdeck.jsonl` lines; omits screenshots and recordings). 503 when the secrets vault exists but cannot be read: an export is not sent without masking its stored values |
| GET | `/api/sessions/{id}/test-export[?format=graftdeck\|maestro]` | watch | the session's recorded device actions as a test: `application/json` replay script (default; `session_replay` runs it) or `application/yaml` Maestro flow, as an attachment. 400 for another format, or for a Maestro flow of a session that launched no app |
| POST | `/api/sessions/{id}/live` | watch | `{url, expires, control}`: the live frame. Use `?role=view` for a separate watch-only share link |
| GET | `/api/sessions/{id}/thumb` | watch | `image/jpeg`: a small picture of the device's screen for lists (kept 3 s); 404 when the engine has none or the session is not ready |
| POST, DELETE | `/api/sessions/{id}/control` | drive | take the device over from agents for `session.takeover`; hand it back. Browser sign-in only (a token gets 403); 409 while someone else has it. `GET /api/sessions/{id}` shows the hold as `session.control` and `control_mine` |
| POST | `/api/sessions/{id}/run` · `/screenshot` · `/record/{start\|stop}` · `/apps/{bundle}/{action}` · `/down` | drive | |
| POST | `/api/together` | use | `{sessions, script, vars}` → 202 job `together`: one replay script on 1–8 sessions you may drive, at the same time. `GET /api/jobs/{jid}` has its result from the start: `{running, passed, steps, devices, differs, rerun}` as `session_replay_together` answers it. 400 names every step that cannot run on a session, before any device is touched |
| POST | `/api/sessions/{id}/test` | drive | `{scheme, target, app, test_bundle, component, retry_failed, flow, env, record}` → 202 test job; `retry_failed` (0–3) runs each failed test again, alone; `flow` and `env` run an Android Maestro flow; `record` keeps a video of the run (the result's `video`) |
| POST | `/api/sessions/{id}/adb` | drive | Android only: with `Connection: Upgrade` and `Upgrade: graftdeck-adb`, 101 and the connection becomes a raw TCP tunnel to the device's adbd (what `graftdeck adb` uses); 426 without the upgrade, 409 if the session stops being ready before tracking, 501 if unsupported, 502 if adbd is unreachable. Closes when the session stops being ready |
| GET | `/api/sessions/{id}/test` | watch | `{result, job}` with the latest saved summary and the panel job log |
| GET | `/api/sessions/{id}/test/{run}/{file}` | watch | `junit.xml`, `summary.json` or an image named in the summary |
| POST | `/api/sessions/{id}/exec` | drive + instance | `{cmd}` (only with `panel.allow_exec`) |
| GET | `/api/options` | view | engine labels, platforms and aggregate pools. Callers with `use` also receive `default_platform`, engine/model defaults, installed versions and app sources. `?ready=1` returns the engine list with pool summaries only. |
| GET | `/api/engines/{name}/overview` | view | one engine on one screen (below) |
| GET | `/api/jobs` · `/api/jobs/{jid}[?wait=1]` | view | jobs of sessions you see (and installation jobs for admins), one with its log. `wait=1` waits up to `panel.refresh` for a running job to finish |
| GET | `/api/info` | view | name, version, the current process stamp (`started`), engine health and session counts of your organization |
| GET | `/api/agents/tools` | view | the MCP tools an agent with your role gets |

Send `{"backend":"android","ready":true}` to open a session using the model and runtime reported by
that engine's pool. The API checks current readiness and returns 409 when it cannot find a ready device.
Taking a device uses normal session admission and the engine's pool/reset path. Another session can take the
last device between the check and allocation, in which case the engine's normal cold-start fallback applies.

Send `{"backend":"x86sim","pool":false}` to request an x86sim device of its own, as needed for saving state.
The ready and saved-state modes cannot be combined with this option.

An open waiting for capacity stays `preparing`. `GET /api/sessions/{id}` and MCP `session_wait` include a
`preparing.waiting` object while it is queued.

```json
{"waiting":{"for":"android device","ahead":2,"since":"2026-12-14T11:00:00Z","reason":"android instance limit reached (8 slots)"}}
```

`for` is `android device`, `iphone`, or `organization limit` (a live session slot). `ahead` counts requests ahead
of this session, with `0` next in line. If x86sim cannot report a position, `ahead` is omitted and the reason
identifies the x86sim queue. `since` is the start of this wait. A timeout records a failure reason with what was
full and how long the open waited. `POST /api/sessions/{id}/down` withdraws the open.

Pass `{state: "<id>"}` to `POST /api/sessions` to open a device from a saved state. The state supplies the x86sim
engine, model and runtime. If the request supplies a model or runtime as well, it must match. An app or project
can still be attached to the session. Unknown IDs and IDs from another organization both return 404. Android
saved states are not supported yet. The saved-device commands need x86sim 0.13.0 or newer.

Save clears the source device's clipboard before copying. Restore clears the clipboard before the new session
becomes ready. The copy contains the device's apps, data, accounts
and settings. Restored devices have a new name and UDID and can outlive deletion of either the source device or
the saved state. Graftdeck audits successful saves and deletes as `state.save` and `state.delete`.

`backend.x86sim.saved` defaults to 10 states per organization and 60 decimal GB for Graftdeck's saved states on
the engine. A limit returns 409. x86sim reports apparent size rounded up to MiB. On filesystems that lack
reflinks, a rejected save can temporarily use space during the copy. Housekeeping removes states of deleted
organizations.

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
| GET | `/api/engines/{name}/account` | the engine's Apple Account status |
| POST | `/api/engines/{name}/xcode/download` | `{version}` → 202 job |
| GET | `/api/engines/{name}/runtimes[?fresh=1]` | the runtime catalogue (installed marked) |
| POST | `/api/engines/{name}/runtimes/{build}/{fetch\|check-delete\|delete}` | → 202 job |
| POST | `/api/engines/{name}/image/fetch` | fetch or update the Cuttlefish AOSP image and fetch/verify the scrcpy server (on `emulator` and `physical`, fetches/verifies the scrcpy server only) → 202 job with kind `image.fetch` |
| GET | `/api/engines/{name}/pretranslation` | the engine's pre-translation (below); `{"supported": false}` for an engine without one |
| POST | `/api/engines/{name}/pretranslation/{action}` | one of the `actions` the GET lists (x86sim: `start`, `stop`) → the new state |
| GET | `/api/devices` · POST `/api/devices/{backend}/{id}/{start\|stop}` | every engine's devices |
| GET | `/api/backends` · `/api/backends/{name}/extras` · `/screen` · `/log` | engine health, state, hosted screen and kernel log |
| POST | `/api/backends/{name}/ui` | creates a console link and ends the previous one |
| GET | `/api/backends/{name}/hosted` | what the engine's hosted system offers a page: `{screen, frame, input, stop}` (`stop`: a vmapple guest the panel can stop) |
| GET | `/metrics` | Prometheus text metrics, per `panel.metrics`: off (404), `local` (this machine only, not through a proxy), `token` (an installation admin's bearer token) |
| GET | `/api/backends/{name}/hosted/frame?q=70` | the hosted screen as `image/jpeg` (quality 30 to 90), never cached |
| POST | `/api/backends/{name}/hosted/input` | mouse and keyboard into the hosted system (below) → `{"sent": N}` |
| POST | `/api/backends/{name}/hosted/stop` | shut down the hosted system cleanly (xnulinux in vmapple mode) → `{"stopped": true}`; 400 if sessions are open, 409 if already stopping, 501 if unsupported |
| POST | `/api/backends/{name}/links/{id}/revoke` | revoke an engine access link |
| GET | `/api/agents` | agents seen in the engines' MCP audits |
| GET | `/api/logs?q=&level=&component=&session=&limit=` | Graftdeck's own log, newest first |
| GET | `/api/logs/export?q=&level=&component=&session=&since=&until=` | `application/gzip`: masked lines of Graftdeck's log matching the filters, oldest first |
| GET | `/api/engine-settings` | supported engine kinds, enabled or blocked choices, form settings, pool sizes, memory estimate inputs, `host_arch` and `open_devices` per engine |
| POST | `/api/engine-settings/check` | the Add engine payload → read-only host checks with operator commands |
| POST | `/api/engine-settings` | enable one engine kind and save its settings; with `"switch": true`, replace the other Android engine. For the engine in use it changes the given settings, once nothing of that engine runs; a request that changes nothing is refused |
| POST | `/api/engine-settings/remove` | `{backend}` takes an engine out of `backend.enabled` |
| PUT | `/api/engine-settings/pools` | `{backend, size}`, where backend is `x86sim` or `android`. Size zero turns off that pool. |
| PUT | `/api/engine-settings/defaults` | any of `{platform, ios_engine, ios_model, android_model}` to update New device defaults |
| GET, PUT | `/api/config` · POST `/api/restart` | settings (PUT `{text, dry_run, restart}` validates first) |

Engine settings endpoints require an installation admin. The Add request accepts `kind` plus these optional fields.
Omitted fields retain their configured values.

| Kind | Fields |
|---|---|
| `x86sim` | Uses the existing x86sim command and workspace. A configured loopback engine listener can supply the live viewer URL when the relay is enabled. |
| `cuttlefish` | `build`, `image_dir`, `sdk_dir` |
| `emulator` | `sdk_root`, `system_image`, `sdk_dir` |
| `physical` | `sdk_dir` (configure `backend.android.phones` in `graftdeck.json`; `pool.size` stays 0) |
| `xnulinux` | `host`, `user`, `key_file`, `jump`, `linux_host` |

Cuttlefish, Emulator and physical phones use the same `backend.enabled` entry, `android`, so an installation runs one of them. Adding
another is refused; send `"switch": true` to replace the enabled one. A switch, like a removal, is refused while the
engine has open sessions, a pool size above zero in the file, or (Android) devices that still run: after the restart
nothing would own them. Turn the pool off, restart, then switch or remove. A removal also refuses the last engine and
moves `backend.kind`, `session.default_ios_engine` and `session.default_platform` off the removed engine. Nothing on the
engine's machine is deleted. The host checks use the engine's configured account and read-only probes. An operator
runs the suggested setup commands and handles licence acceptance.

Mutations accept only the listed fields, reject writes controlled by environment overrides and validate the resulting
configuration. The previous file is saved as `.bak` before replacing it. The installation audit records
`config.engine.add`, `config.engine.update`, `config.engine.switch`, `config.engine.remove`, `config.pool.set` and `config.device.defaults`. Successful saves return
`{saved, restart_required, can_restart, restart_command}`. Call `POST /api/restart` to apply when `can_restart` is true,
or run `restart_command` on the host. Compare the returned `started` stamp with `/api/info` to confirm the restart.
The defaults write `session.default_platform`, `session.default_ios_engine`, `session.default_device` and
`backend.android.default_model`. An empty platform or iOS engine follows the installation default when available.

## Shapes the pages read

**A session** (`GET /api/sessions/{id}`) carries `progress`: the steps of opening it and running its app, in order.

```json
"progress": [{"id": "device", "state": "done", "ms": 358000, "note": ""},
             {"id": "copy", "state": "done", "ms": 1500, "note": ""},
             {"id": "build", "state": "skipped", "ms": 0, "note": ""},
             {"id": "install", "state": "now", "ms": 100000, "note": "x86sim is pre-translating (6 of 10 parts) and the install waits for it."},
             {"id": "launch", "state": "todo", "ms": 0, "note": ""}]
```

- `id`: `device` (start until the home screen), `copy` (the project), `build`, `install`, `launch`. An empty simulator
  has only `device`; a session with an app has `device` and `copy`, and the other three once a run was asked for
  (`run: true` when it was opened, or a first run).
- `state`: `todo`, `now`, `done`, `failed`, `skipped` (no build for a built app; no install of an unchanged app).
  `now` appears only while someone works on the session (it is being opened, or a run holds its lock).
- `ms`: how long the step took; for `now`, how long it has been going.
- `note`: why it failed, or what it waits for when the engine says so (a held device start, the engine's
  pre-translation, a build for a real iPhone being converted).

A launch that worked is checked again after `session.launch_check` (default `5s`, `0` turns it off): when the engine
says the app is no longer running, the timeline's `app.launch` has `ok: false, crashed: true, reason`, the run fails
with "The app closed right after it opened: <reason>", and the session's `stats.crash` holds the reason until a later
launch stays up. For a device build that could not load a library the message adds what to upload instead.

### Test runs

Open a session with a project or app upload and wait for it to be ready. Send `POST /api/sessions/{id}/test`
with an empty object or the options for the engine. This operation takes the session's build lock.

- **x86sim source** takes a shared Xcode `scheme` and an optional XCTest `target` (a target or Xcode test
  identifier). Swift packages use `target` and leave `scheme` empty. XCUITest requires the device's
  `xctest` feature and the matching XCTest frameworks on the engine host.
- **x86sim prebuilt** takes a zipped simulator `.app` with hosted tests. Include an XCUITest
  `-Runner.app` or logic `.xctest` in the same upload and name it in `test_bundle` to run it.
- **Android source** builds one debug app APK and one instrumentation APK with `assembleDebug` and
  `assembleAndroidTest`, subject to `backend.android.source_builds`.
- **Android prebuilt** takes a zip with the app and instrumentation APKs. Pass the test APK's relative
  path as `test_bundle`. Both APKs are installed before running instrumentation. Graftdeck discovers the
  runner declared by the test APK for that app. Use `component` (for example
  `com.example.app.test/androidx.test.runner.AndroidJUnitRunner`) when there are several matching runners.
- **Android Maestro flows** pass `flow` (a flow file or folder inside the upload or project), optional `env`
  (`${NAME}` variables whose values never reach the test log), and optional `app` (an APK to install first). Leave
  `scheme`, `target`, `test_bundle` and `component` empty. Requires `backend.android.maestro` and permission under
  `backend.android.source_builds`.
- For either prebuilt format, pass `app` to select the main app if the upload contains multiple apps.
- Pass `retry_failed` (0–3) to rerun each failed test alone up to that many times (at most 20 failed tests per run). A
  test that passes on a retry counts as passed, appears under `retries`, and increments `flaky`. The JUnit report stays
  the first run's.

Poll `GET /api/jobs/{jid}?wait=1` for the log and final result. A job in state `done` has a completed
test run. Use `result.failed` for the test verdict. State `failed` is a build, runner, or infrastructure
error and may still include a partial report. A completed report looks like this.

```json
{
  "id": "test-1260202594",
  "passed": 7,
  "failed": 1,
  "skipped": 2,
  "duration_ms": 1234,
  "failures": [{"class":"LoginTests","test":"testLogin","message":"Expected an error","file":"LoginTests.swift","line":42}],
  "junit": "junit.xml",
  "screenshots": ["screenshot-1.png"],
  "log": "test-1260202594.log"
}
```

`file`, `line`, `screenshots`, `retries` (`[{class, test, attempts, passed, skipped?}]`) and `flaky` appear when applicable. `error` describes an
interrupted or unsuccessful run and starts with the log's first error lines, which `errors` lists. A run that stopped
before it finished (the call that started it was closed, the deadline passed, the engine died) has `partial: true`:
its counts and failures are the tests that had finished, from the engine's report or else read from its log. `log_truncated`
flags a capped log: it keeps its start, a line saying how many bytes were left out, and its end. A run job's result
(`POST /api/sessions/{id}/run`) has `log` and, for a failed build, `errors` too. The latest saved summary and its
artifacts remain readable after the session closes. Download the log from
`/api/sessions/{id}/files/logs/{log}`. Tests reuse the existing `session.timeouts.build` deadline
(the default applies if builds disable their deadline) and `uploads.inspect_bytes` for log and report bounds.

### Android sessions

Enable `android` in `backend.enabled` and optionally set `backend.kind` to `android`. The Android host needs
Cuttlefish, ADB and read/write access to `/dev/kvm` as the engine user. Engines › android reports host checks and
device models. Platforms › Android · Cuttlefish shows the configured image build and its state. Fetch it there or
run `graftdeck android-image fetch`. A fetch job streams progress and publishes the new image after Cuttlefish
finishes successfully. Close this installation's Android sessions before fetching or updating. Use a dedicated
`image_dir` per installation.

Upload an APK with its original `.apk` extension, then open with
`{"backend":"android","device":"Phone","upload":"up_…","run":true}`. The models are screen sizes on the same image:
`Phone` (the image's own size, 720 × 1348 on the current AOSP image), `Tablet` (1600 × 1000), `Phone (Full HD)` (1080 × 2400) and
`Foldable (open)` (2208 × 1840). On a Ryzen 9 5900X under WSL2 (2 vCPUs, 3 GB each) every size booted in 55–56 s,
used about 200 % CPU for the first minutes after boot and 11–14 % at rest six minutes later; Settings opened cold in
1.2 s (Phone), 1.3 s (Tablet) and 1.7 s (Phone (Full HD)), one run each. `/api/options` gives
each model's size in `model_notes` and the image's release in `runtime_note` ("Android 17 · security patch
2026-12-05"). A non-pooled session (or one with `snapshot_reset: "off"`) owns a fresh one-instance Cuttlefish group
that is stopped and removed on close; with the default `snapshot_reset: "on"` and `pool.size` above 0, a released pool
device is restored from its snapshot instead.
APK package names come from the binary manifest. The API keeps the fields `bundle_id`, `bundle` and
`prebuilt_bundle`; for Android they carry the package name. For example use
`GET /api/sessions/{id}/applog?bundle=com.example.app` or
`POST /api/sessions/{id}/apps/com.example.app/terminate`. Android app logs follow the running app's PID, and
non-follow requests fall back to UID-filtered logcat when the app has stopped.

`GET /api/sessions/{id}/foreground` names the app in front however it was opened (Graftdeck's launch, an agent, a
tap on its icon): `{app: {id, pid, name}}`, `id` empty on the home screen. `GET /api/sessions/{id}/applog?foreground=1`
follows that app's log until the client goes: each time another app comes to the front, or the same app starts again
(a new pid), a line `── ID in front (pid N) ──` (or `── no app in front (home screen) ──`) says so and the new app's
last `lines` lines follow. Every line the engine keeps is sent, debug level included: x86sim writes each process's
os_log unfiltered (CFPreferences' debug lines are in it), and logcat's default shows every level. The session's
`caps.foreground` says whether its engine can tell the app in front (x86sim and the Android engines can).
Use the screenshot route for PNG files.

`POST /api/sessions/{id}/live` returns an expiring browser link through Graftdeck's Android screen relay. By default
the viewer streams H.264 video through the scrcpy device server (falling back to screenrecord or PNG screenshots over
ADB) and sends touch, swipe, key and printable ASCII text input for drive
links. A share link made with `?role=view` carries watch permission. The viewer is served under
`/android-live/` on the panel by default. An optional `backend.android.live_screen_url` sets a public base
URL for the viewer when a reverse proxy forwards requests to that route.

Source builds use a trusted Gradle project's `./gradlew --no-daemon --build-cache assembleDebug` and require a single
installable debug APK under `build/outputs/apk`. Install the Android SDK command-line tools, the project's
platform and build-tools, accept the SDK licences yourself using `sdkmanager --licenses`, and set
`backend.android.sdk_dir` to that SDK on the engine host. Setting this path enables user-supplied Gradle projects
to execute under the Android engine account.

The Android settings are in `backend.android`. `cvd` and `adb` are command argv arrays. `shell` is an argv
prefix that receives one POSIX shell command, for example `["ssh","engine-host"]`. The image, SDK and workspace
paths are on that host. `instance_base` and `max_instances` define the instance slots. ADB reaches a slot at
`adb_host:adb_port_base + instance_number - 1`. Set a different base when forwarding ports. The remaining
settings cover the build spec, boot and fetch deadlines, CPU and memory per device, maximum frame bytes, and
model display settings. See `config/graftdeck.example.json` for defaults.

**The library** (`GET /api/apps`): one entry per finished upload of your organization; every member who may open
sessions sees them and runs them (`POST /api/sessions {upload: id}`), the uploader or an admin deletes them.
`kind` is `project` or `app`. `platform` is `simulator` or `device` for a built iOS app and `android` for an APK
or recognized Gradle project. `title` is the app's display name or the project's name. An APK can include a
`version` when the manifest contains a literal version name. `error` says why an upload holds
nothing usable. `expires` is when it is removed unless used before (absent with `uploads.keep_days: 0`); starting a
session from it counts as use. An upload is unpacked and recognized once, when its last chunk arrives.

**Pre-translation** (`GET /api/engines/{name}/pretranslation`):

```json
{"supported": true, "state": "running", "auto": true, "chunks_done": 6, "chunks_total": 10, "stale": 10, "missing": 0,
 "up_to_date": 240, "total": 250, "eta_ms": 90000, "elapsed_ms": 25000, "workers": 3, "cores": 3, "max_cores": 6,
 "updated": "2026-12-11T16:45:00Z", "actions": ["stop"], "stalled": true, "stalled_for_ms": 1200000}
```

`state` is `idle`, `running` or `paused`. `stalled`: a running one whose numbers have not moved for longer than
`panel.pretranslation_stall` (default `5m`); Graftdeck samples it in the background, so the log has
`pretranslation.stalled` when it began. `actions` are what the engine takes now: x86sim `start` (translate what
changed, `x86sim aot update`) while idle and `stop` (ends the run's own process) while running. `error` is set
when the engine does not answer.

**Input into a hosted system** (`POST /api/backends/{name}/hosted/input`, xnulinux's macOS): `{"events": [...]}`, sent
in order; one wrong event and nothing is sent. Points are pixels of the hosted screen (the frame's natural size).

```json
{"events": [{"type": "click", "x": 640, "y": 400},
            {"type": "down", "x": 100, "y": 100}, {"type": "move", "x": 300, "y": 100}, {"type": "up"},
            {"type": "scroll", "dy": 1},
            {"type": "key", "keys": ["cmd", "space"]},
            {"type": "key", "keys": ["ShiftLeft"], "press": "down"},
            {"type": "text", "text": "hello"}]}
```

`button` is `left` (default), `right` or `middle`; `count: 2` makes a double click. `keys` take names (`cmd`, `return`,
`a`) or a browser's `KeyboardEvent.code` (`MetaLeft`, `KeyA`); `press` `down` or `up` does one half of a key press.
`text` is typed on a US layout. One wheel notch per event (macOS scales distance by rate). The pointer's image is not
in the frame: a page draws its own. `panel.hosted_timeout` (default `15s`) bounds one frame or one batch.

**An engine** (`GET /api/engines/{name}/overview`): `name`, `default`, `caps`, `health` (`ok`, `error`, `checked`,
`checking`, `facts`), `toolchain` (`xcode`, `version`, `runtimes`, `checks`, and `problems`: the checks that are not
ok, each with its `fix`), `host` (`os`, `cpus`, `memory_mb`, `free_mb`), `devices` (`list` of `{device, session}`;
a device has `id, model, os, state, running, cpu_pct, memory_mb, home, build, waiting`), `capacity` (`value`:
`can_start`, `reasons`, `max_devices`, `running`, `starting`, `waiting`, `room_for`, `device_cost_mb`,
`mem_available_mb`, `min_free_mb`, `load`, `max_load`, `cpus`; only for an engine that reports it) and
`pretranslation`. Slow parts are answered from the last check; `checking: true` means a first answer is on its way.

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
| POST | `/oauth/ci/github` | `{token: <GitHub Actions OIDC ID token>, org?, ttl_seconds?}` → `{token, expires, ttl_seconds, org, role, rule, label}`. No cookie or Origin needed. 400: bad body, missing `token`, or invalid `ttl_seconds`; 401: the token was refused (signature, issuer, audience, expiry, no `repository_id`/`repository_owner_id`) or was already exchanged (each ID token signs in once); 403: no trust rule accepts it (the answer names the token's repository, its ids, ref, environment and workflow); 409: rules of several organizations accept it, name `org`; 429 after 5 refusals from one address, or when the rule gave 256 tokens or the organization 1024 in the last hour (`Retry-After` says when); 502: GitHub's keys could not be read (cached keys verify for at most 24 h after the last successful fetch); 503: no OIDC audience configured (set `panel.public_url` or `agents.ci_audience`) |
