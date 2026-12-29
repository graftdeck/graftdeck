# Graftdeck for AI agents

Graftdeck gives an agent an iOS simulator and an Xcode build on a machine that may not be a Mac, through one MCP
server. Everything an agent does lands in the session's timeline, which the person who runs Graftdeck watches in the
panel. They can use the same live screen, and **Take over** on the session's page keeps agents from acting on the device
until it is handed back.

## Connect

**One step.** On the agent's machine, `graftdeck init --all --skill --url https://<panel> --token-file <file>` writes the
entries below into every client it finds (Claude Code `~/.claude.json`, Codex `~/.codex/config.toml`, Gemini CLI
`~/.gemini/settings.json`, VS Code's user `mcp.json`, Cursor `~/.cursor/mcp.json`) and installs the Graftdeck skill for
Claude Code (`~/.claude/skills/graftdeck`) and Codex (`~/.agents/skills/graftdeck`). `--dry-run` shows the changes;
every changed file is backed up as `<file>.bak-<time>`; a different existing `graftdeck` entry is replaced only with
`--force` (so a renewed token needs `--force`); the token is never printed. Settings files that hold the token are made readable by you only (mode
0600, also when the entry was already there; a linked file is changed where it points). The address must be https, or
http on this machine (`localhost`, `127.0.0.1`); `--insecure` accepts http to another machine on a network you trust:
the token then crosses it unencrypted. Run `graftdeck init` alone to see what it finds.

Make a token on the panel's **AI agents** page (or let the client sign in through the browser, below), then:

| Client | How (tested on 11 Dec 2026 where marked) |
|---|---|
| Claude Code | `claude mcp add --transport http graftdeck http://<panel>/mcp --header "Authorization: Bearer <token>"`, then start a **new** Claude Code session: a running session loads MCP servers only when it starts (seen 12 Dec 2026). `-s user` adds Graftdeck for every folder. (Tested 12 Dec: a new `claude -p` in that folder called `status`.) |
| Codex | `~/.codex/config.toml`: `[mcp_servers.graftdeck]` `url = "http://<panel>/mcp"` `bearer_token_env_var = "GRAFTDECK_TOKEN"` `tool_timeout_sec = 3600` (tested with `-c` overrides: `status` answered; the timeout carried a 400 s call, 13 Dec 2026) |
| Paperclip | A Claude Code agent (`claude_local`) given Graftdeck with `--mcp-config`: [Agents in Paperclip](#agents-in-paperclip) (tested 13 Dec 2026) |
| Gemini CLI | `~/.gemini/settings.json`: `{"mcpServers": {"graftdeck": {"httpUrl": "http://<panel>/mcp", "headers": {"Authorization": "Bearer <token>"}}}}` (checked 15 Dec 2026 with Gemini CLI 0.67.0: `gemini mcp list` shows `graftdeck ... Connected`; the folder must be trusted, or Gemini CLI disables MCP servers; a model call needs a Google sign-in and was not tried) |
| VS Code | `.vscode/mcp.json`: `{"servers": {"graftdeck": {"type": "http", "url": "http://<panel>/mcp", "headers": {"Authorization": "Bearer <token>"}}}}` (format from VS Code's docs; not tested) |
| Cursor | `~/.cursor/mcp.json`: `{"mcpServers": {"graftdeck": {"url": "https://<panel>/mcp", "headers": {"Authorization": "Bearer <token>"}}}}` (written by `graftdeck init`; format from add-mcp, not tested) |
| agent-device | `agent-device plugins add <graftdeck-agent-device-provider tarball>`, then `GRAFTDECK_URL`, `GRAFTDECK_TOKEN` (an agent or personal token with the developer role: tokens from the MCP browser sign-in work only at /mcp, and the plugin opens sessions through /api/sessions) and `agent-device connect graftdeck --platform ios` ([integrations/agent-device](../integrations/agent-device/README.md); tested against a local stand-in of the panel, not a live one yet) |
| Any MCP client (Cursor, Zed, …) | Streamable HTTP at `http://<panel>/mcp` with `Authorization: Bearer <token>` |
| On the Graftdeck machine | `claude mcp add graftdeck -- graftdeck mcp` (stdio: an admin of the first organization, `GRAFTDECK_ORG` picks another; installation tools only with `GRAFTDECK_MCP_ADMIN=1`) |

**Plugins.** The repository is a Claude Code plugin (`/plugin marketplace add graftdeck/graftdeck`,
`/plugin install graftdeck@graftdeck`): the skill plus an MCP server at `${GRAFTDECK_URL}/mcp` (default
`http://127.0.0.1:7390`) with `Authorization: Bearer ${GRAFTDECK_TOKEN}` (Claude Code 2.1.319 expanded both in a
plugin's server, 14 Dec 2026; with that header set Claude Code does not fall back to browser sign-in). It is also a
Codex plugin with the skill only, since Codex's plugin servers take a fixed address. `npx skills add graftdeck/graftdeck`
installs the skill for other agents.

**Long calls.** Builds, runs and test runs can take minutes. A client that sends a progress token with its call (Claude
Code does; a string or a number of up to 256 bytes) gets a progress notification every 15 s while the call runs, over Streamable HTTP as an event stream and on
stdio as extra lines; a call that ends sooner answers as plain JSON. Claude Code 2.1 ends a call that sends nothing for
60 s ("The operation timed out"); with these notifications a 400 s call finished (13 Dec 2026, against a test server).
Codex 0.177 ends a tool call after 300 s whether or not progress arrives ("timed out awaiting tools/call after 300s";
with `tool_timeout_sec = 3600` a 400 s call finished), so the Codex settings that **Agents → Connect an agent** makes
set `tool_timeout_sec = 3600`; add it to an older entry. Closing a call stops its run (a test run keeps the tests that finished); over stdio, `notifications/cancelled` does
the same.

**Tasks.** A 2026-07-28 client that declares the tasks extension (`io.modelcontextprotocol/tasks`) gets
`session_run`, `session_test`, `session_wait` and `state_save` back at once as a task. It polls `tasks/get` (every
5 s is suggested) until the task is `completed` (the call's normal result, an error result included) or `failed`;
`tasks/cancel` stops the work, and `tasks/update` is acknowledged as a no-op (Graftdeck tasks never ask for input).
The work does not depend on the connection, and the result is kept for an hour after the task ends. Only the token
that started a task can read or cancel it, and a Graftdeck restart forgets running tasks. A principal has at most 8
tasks running; a further call answers in its request as before. A task's work ends with the token that started it: at
the token's expiry (for a browser sign-in of the MCP client, at the end of that sign-in, since refreshes keep it
going), and within 30 s once the token is revoked or its user is disabled or loses the role (the task is then
`cancelled`). Stored results are capped at 16 MiB per principal and 128 MiB across all principals; a result that does
not fit (even if ≤ 16 MiB when other principals' stored results leave too little room) comes back as an error result
that names its size, and `session_get` and `session_log` read the run's files.

Graftdeck speaks MCP 2026-07-28 and the earlier revisions 2025-11-25, 2025-06-18, 2025-03-26 and 2024-11-05. A
client that sends its protocol version with each request (2026-07-28) needs no `initialize` and gets no session:
`server/discover` lists the revision and the capabilities, and every request carries the token as before. A client
that starts with `initialize` gets the revision it asked for when Graftdeck knows it, otherwise 2025-11-25.

After connecting, ask the client to call the Graftdeck `status` tool with `{}`. A working connection returns the
configured backends, visible live sessions and the caller's role. If the client cannot use browser sign-in at that address, create
a token on **Agents** and configure the same Streamable HTTP URL with the header `Authorization: Bearer <token>`.
For Codex, set `GRAFTDECK_TOKEN` in the shell that starts it.

```bash
export GRAFTDECK_TOKEN="<token>"
```

```powershell
$env:GRAFTDECK_TOKEN = "<token>"
```

**Tokens.** A *personal* token acts as you: your role in the organization (or less, if you cap it), your sessions.
An *agent* token (made by an organization's admin) is a team member of its own with a role: viewer, developer or
admin. Every token has a name (shown in every timeline), an expiry (1 day to `agents.max_ttl_days`, 30 by default) and a
Revoke button; only its SHA-256 is stored.

| Role | Tools | Sessions |
|---|---|---|
| viewer | read-only tools (`status`, `backends`, `devices_models`, `sessions_list`, `session_wait`, `session_get`, `session_apps`, `session_app_log`, `session_timeline`, `session_log`, `session_export_test`, `states_list`, `secrets_list`, `webdriver_info`, `webdriver_sessions`, watch-safe device tools) | sees the organization's sessions |
| developer | + `session_open`, `session_run`, `session_test`, `session_screenshot`, `session_app`, `session_live_link`, `session_record`, `session_close`, `session_replay`, `session_replay_together`, `state_save`, `state_delete`, `upload_start`, `device_type_secret`, device tools that act | drives its own sessions |
| admin | session tools across the organization | drives every session of the organization |
| installation admin (personal token of one, or stdio with `GRAFTDECK_MCP_ADMIN=1`) | installation tools in [Administering Graftdeck](#administering-graftdeck), plus `devices_list`, `device_power`, `hosted_screen`, `hosted_input` and `session_exec` when `panel.allow_exec` is on | every session |

**Sign in through the browser (MCP authorization).** A client that supports it needs only the address: add
`http://<panel>/mcp` without a header; on its first call Graftdeck answers 401 with `WWW-Authenticate: Bearer
resource_metadata=".../.well-known/oauth-protected-resource/mcp"`, the client registers (Client ID Metadata Document or
dynamic registration), opens the panel's consent page, and you choose the organization, the highest role and how long
it lasts. Access tokens last `agents.oauth_access` (8 h) and are refreshed by the client (rotating refresh tokens); they
work only at `/mcp` and the upload endpoints. Disconnect them under Agents. The browser flow has automated test coverage.

### Agents in Paperclip

Tested on 13 Dec 2026 with [Paperclip](https://github.com/paperclipai/paperclip) v2026.1207.0 on macOS and Graftdeck on
the Windows test PC: a Claude Code agent (`claude_local`) took an issue, uploaded the HelloWorld example, opened an
iPhone, built and ran it, read a screenshot, closed the session and reported on the issue.

Connect the agent's own CLI to Graftdeck. Paperclip's MCP connections under **Apps** go through its gateway, which
stops a tool call after 30 s (60 s at most), and builds and test runs take longer.

1. Keep the token in a Paperclip secret, not in the agent's arguments:
   `paperclipai secrets create --company-id <company> --name graftdeck-token --value-env GRAFTDECK_TOKEN`.
2. Give the agent an MCP file that reads the token from its environment:

   ```json
   {"mcpServers": {"graftdeck": {"type": "http", "url": "http://<panel>/mcp", "timeout": 3000000,
     "headersHelper": "printf '{\"Authorization\":\"Bearer %s\"}' \"$GRAFTDECK_TOKEN\""}}}
   ```

3. Create the agent with that file and the secret (`paperclipai agent create --company-id <company> --payload-json …`):

   ```json
   {"name": "SimTester", "adapterType": "claude_local",
    "adapterConfig": {"engine": "cli", "cwd": "/path/to/work", "timeoutSec": 0,
      "instructionsFilePath": "/path/to/instructions.md",
      "extraArgs": ["--mcp-config", "/path/to/graftdeck-mcp.json", "--strict-mcp-config"],
      "env": {"GRAFTDECK_TOKEN": {"type": "secret_ref", "secretId": "<secret id>", "version": "latest"},
              "MCP_TIMEOUT": "60000"}}}
   ```

   Assigning an issue to the agent starts its run. Paperclip starts Claude Code with permission prompts skipped and
   with your own `~/.claude` settings; the tested agent also had `--setting-sources project,local` and
   `--disallowedTools Edit,Write,NotebookEdit,WebFetch,WebSearch` in `extraArgs`, so it only used Graftdeck, reading
   and the shell.

For a `codex_local` agent (not tested), pass `-c mcp_servers.graftdeck.url="http://<panel>/mcp"`,
`-c mcp_servers.graftdeck.bearer_token_env_var="GRAFTDECK_TOKEN"` and `-c mcp_servers.graftdeck.tool_timeout_sec=3000`
in `extraArgs` (Codex ends a tool call after 300 s otherwise), with the same secret in `env`.

Other ways to join the two, none tested yet: a Paperclip skill that drives the `graftdeck` command line (no MCP time
limits), Paperclip's `process` or `http` adapters, a Paperclip routine webhook that Graftdeck calls, or Graftdeck
opening issues and comments through Paperclip's REST API.

## Administering Graftdeck

Use the running panel's `/mcp` endpoint on your own machine or a remote server. With local stdio, set
`GRAFTDECK_MCP_ADMIN=1` for installation tools, and set `GRAFTDECK_ORG` to choose an organization. For
`org_create`, use an installation admin's personal credential over HTTP so its user account becomes the first owner.

| Tools | Permission | What they do |
|---|---|---|
| `engine_list` | Installation admin | List enabled engines with their overviews. |
| `engine_overview` | Viewer | Report engine name and aggregate pool counts. Installation admins also see health, setup, toolchain and device details. |
| `engine_settings_get`, `engine_settings_check` | Installation admin | Read saved engine settings or check a proposed configuration. |
| `engine_add`, `engine_switch_android`, `engine_remove`, `engine_pool_set`, `engine_defaults_set` | Installation admin | Add or update an engine, switch the Android engine, remove an idle engine, or save pool sizes and device defaults. The response says whether to restart. |
| `xcodes_list`, `xcode_account` | Installation admin | List the Xcode library and engine capabilities, or read an engine's Apple Account status. |
| `xcode_add`, `xcode_install`, `xcode_download` | Installation admin | Copy a host file or fetch an HTTPS URL into the .xip library, install a library .xip on an engine, or download Xcode using its Apple Account. Each returns a job. |
| `xcode_delete` | Installation admin | Delete a library .xip. |
| `runtime_list`, `runtime_fetch`, `runtime_check_delete`, `runtime_delete` | Installation admin | Read the iOS runtime catalogue with installed builds marked. Fetch, preview deletion, and delete each return a job. |
| `android_image_fetch` | Installation admin | Fetch or update the Cuttlefish image and verify scrcpy. On the Emulator and physical engines, verify or fetch scrcpy. Returns a job. |
| `pretranslation_get`, `pretranslation_start`, `pretranslation_stop` | Installation admin | Read, start or stop an engine's pre-translation. |
| `job_get` | Viewer for visible session jobs, installation admin for installation jobs | Read the job's state, result and log tail. |
| `user_list`, `user_create`, `user_update`, `user_reset` | Installation admin | List users, create a user and set-password link, enable or disable accounts, set or clear their installation admin flag, and create reset links. |
| `org_list`, `org_create`, `org_limits_set`, `org_delete` | Installation admin | List or create organizations, set live-session limits, or delete an organization after its sessions close. |
| `org_rename` | Organization owner or installation admin | Rename the current organization. |
| `member_list` | Viewer | List members of the current organization. |
| `member_role_set`, `member_remove` | Organization admin or installation admin | Set a member's role or remove them. The panel's owner and role limits apply. |
| `invite_list`, `invite_create`, `invite_revoke` | Organization admin or installation admin | List invites, create a join link, or revoke an invite for the current organization. |
| `token_list`, `token_revoke` | Signed-in caller, with the panel's token access rules | Organization admins and installation admins can list agent token records and revoke agent tokens. Personal-token access follows the panel rules. MCP exposes no token creation tool. |
| `logs_query`, `config_get`, `config_set`, `restart` | Installation admin | Query installation logs, read or replace saved configuration, or restart the running panel through HTTP MCP. |

For a returned job, pass its `id` to `job_get {"job":"…","wait":true}`. Poll until `state` is `done` or
`failed`. A job's ID belongs to the process that started it. With the running panel's MCP endpoint, panel and MCP
share the same jobs and logs. Finish engine jobs before restarting. Treat set-password, reset and invite links as
credentials and share them only with their intended recipients.

## The loop

```
session_open {project: "MyApp", device: "iPhone 17 Pro"}      -> {"session": "2026…-ab12cd", "state": "preparing"}
session_wait {session, timeout_s: 300}                       -> repeat while state is preparing
session_run  {session}                                        -> {"running": "com.me.MyApp", "build_ms": 14362}
device_snapshot {session}                                     -> the screen as elements with refs (@e3 button "Save")
device_tap {session, target: "@e3"} / device_type {...}       -> the screen after it settled
session_app_log {session, bundle_id?}                         -> os_log (every level) and the last crash report; no bundle_id: the app in front
(edit code) -> upload_start the project again -> session_run {session, upload}
session_close {session}
```

- An open waits for a free device or live session slot for up to `session.room_wait` (10 minutes by default).
  Pass `wait_s` to `session_open` to cap that wait at 0–3600 seconds. Use `wait_s: 0` to fail immediately when full.
  While queued, `session_wait` can return `preparing.waiting`, for example
  `{"for":"android device","ahead":2,"since":"2026-12-14T11:00:00Z","reason":"android instance limit reached (8 slots)"}`.
  If you no longer need the device, call `session_close`. Stateless HTTP opens remain active after the response
  so you can poll them in later requests.
- A cold device can take several minutes after it gets room. Call `session_run` only after `session_wait` returns
  `ready`. If it returns `failed`, `lost`, or `closed`, check its reason.
- The app comes from `upload` (see below), `git` (an https repository, `git_ref` for a branch or tag) or `project` (a
  folder under Graftdeck's projects folder; an absolute path only for an installation admin).
- **Sending your app**: `upload_start {name: "MyApp.zip", size}` returns an address; PUT the file there with your
  `Authorization` header and `Upload-Offset: 0` (chunks of at most 64 MB, each with the bytes already sent; a GET tells
  where to resume). Over 64 MB, `upload_start`'s `example` is a shell loop (dd + curl) that sends the chunks; set
  `TOKEN` first. A project (.zip, .tar.gz) is built; a built `.app` (zipped), `.ipa` or `.apk` is installed as it is.
- **New code in the same session**: upload the changed project and call `session_run {session, upload}`. The session
  takes it on the same device, and uploads of one project by one owner share a build folder, so only changed files
  rebuild. Opening a new session instead takes another device (a person watching loses the screen) and builds from
  scratch. A project folder on the server is copied again by every `session_run`; a git repository needs a new
  `session_open`.
- `session_run` builds for the session's own simulator, installs and launches it; an unchanged app is not installed
  again (`install_skipped`). A failed build's answer starts with the build log's first error lines, then the engine's
  error, the log's name and address, and the log's end.
- **Logs**: `session_get` lists each file as a server path (`files`) and as an address your token can GET (`urls`:
  `GET /api/sessions/{id}/files/logs/{name}` with `Authorization: Bearer <token>`). `session_log {session, name?, grep?,
  tail?}` reads a log without downloading it: the last `tail` lines (default 200, at most 2000), or with `grep` the
  lines containing the text (case-insensitive, with line numbers); at most 60 KB per answer, the newest build or test
  log by default. Each build and test log starts with what ran where and ends with how it ended.
- Every step has a deadline (`session.timeouts.*`); a dead simulator makes the session **lost** (the tools say so)
  instead of hanging. A recovered device returns the session to **ready**. Housekeeping closes sessions that stay
  **lost** past `session.lost_close` (default `10m`, disabled by `"0"` or an empty string).
- One operation runs per session at a time (a second `session_run` during a build is refused with the running
  operation's name); device tools are not blocked by a build.
- For a password or API key, ask an admin to store it under **Team › Secrets** (or `PUT /api/org/secrets/{name}`) and call
  `device_type_secret {session, name, target?}`. You never see the value. It types only into a password
  field: the focused field, or `target` (a ref from `device_snapshot`, `id:<identifier>` or the field's
  label). Graftdeck reads the screen first and refuses any field the engine does not report as a
  password field (iOS `securefield`, Android `password`). Tap the password field first, or pass its ref.
  The app under test still receives the value: what the app does with it (a show-password toggle, its
  own log through `session_app_log`) can be seen by whoever drives or watches the device.
- Close a session when you are done with it. A ready session nobody used for `session.idle_timeout` (default `2h`: no
  tool call, run, test, app action, or live screen opened or renewed) is closed and its device goes back to the pool,
  and so is one open longer than `session.max_lifetime` (default `12h`, `"0"` turns it off). A session with a build or
  a test run still going is left until it ends.
- When a person takes the device over, every call that acts on it (taps, runs, tests, app actions, WebDriver commands,
  `session_close`) fails with "NAME has taken this device over until HH:MM UTC at the latest", and a device tool that was
  running stops. Snapshots, screenshots and logs still work. Do not retry in a loop and do not open another session to get
  around it: call `session_wait`, which returns once the device is handed back, then look at the screen again before you
  go on. `session_get` and `session_wait` show the hold as `control`. A token cannot take a device over or hand one back.
  `session.takeover` (default `30m`) is how long a hold lasts at most.

### Android workflow

Use `devices_models {backend:"android"}` to list models, then upload the original APK with
`upload_start {name:"MyApp.apk", size}`. Open with `session_open {backend:"android", device:"Phone", upload}`
and call `session_wait` until ready, then `session_run`. You can also set `run:true` to install and launch after
boot. An administrator fetches the AOSP image under Platforms › Android · Cuttlefish or with `graftdeck android-image fetch`.

Call `device_snapshot {session}` to read the Android screen as text, then `device_tap {session,ref}` with an
element reference from that snapshot. Take another snapshot after each action. The output shows labels,
resource IDs, state and pixel bounds. If Android reports a stale reference, take a new snapshot. Use
`device_open_url {session,url}` for an HTTP(S) link or app deep link.

Use `session_screenshot` to get the Android screen in pixels. Android input tools also accept
`device_tap {session,x,y}`, `device_swipe {session,x1,y1,x2,y2,duration_ms}`,
`device_key {session,key}` (for example `"Back"`, `"Enter"` or `"66"`), and `device_type {session,text}`
(printable ASCII). `session_live_link` gives a person a browser link with touch and keys.
`session_apps`, `session_app` and `session_app_log` preserve the `bundle_id` field. Pass the Android package
name, such as `com.example.app`. Close the session to release its Android device (Cuttlefish, Emulator or physical phone).

Android has most iOS device tools, with the same arguments. Coordinates are pixels, and a target is a ref from the
latest snapshot (`@e3`), `id:<resource-id>` (in full or just the name after `:id/`), or label text matched against
text or content description: exact first, then prefix, then substring.

- `device_tap {session,target|ref|x,y,hold_ms}`: `hold_ms` of 500 or more is a long press.
- `device_type {session,text,target,submit}`: `target` is tapped first, and `submit` presses Enter afterwards.
  `clear` and `keys` are refused.
- `device_long_press {session,target|x,y,ms}`: touch and hold, 800 ms by default.
- `device_swipe {session,direction}`: a quick swipe up, down, left or right through the middle of the screen. The
  form with `x1…y2` and `duration_ms` (or `ms`) still works.
- `device_scroll {session,direction,amount,target}`: a slow swipe. `direction` is where you want to see more, and
  `amount` is in screens.
- `device_scroll_to {session,target,direction,max_steps}`: scrolls the largest scrollable view until the target is
  on screen. It fails when the target never shows or the content stops moving.
- `device_wait_for {session,target,gone,timeout}`: reads the screen about every 0.25 s and answers with the
  snapshot. The timeout is at most 60 s.
- `device_expect {session,target,exists,label,value,contains,enabled,selected,focused,count,timeout}`: answers
  PASS, or FAIL as an error result that shows what is there instead.
- `device_wait {session,seconds}`: lets time pass.
- `device_batch {session,steps,stop_on_error}`: checks every step before the first one runs. A batch holds the
  device for at most 90 s, and a step that alone needs longer (such as `wait` of 120 s) is refused up front.
- `device_press {session,button,ms}`: `home`, `back`, `recents` (`app_switch`), `power` (`lock`, `side`), `volup`,
  `voldown`, `mute`, `enter`, `menu`, `playpause` or `select`. `ms` ≥ 500 sends a long press.
- `device_screenshot {session,target|region,scale,format,quality}`: returns the picture in the answer (`format` `png` or
  `jpeg`, `quality` 1–100, default 80).
- `device_screen_compare {session,baseline,tolerance,threshold,masks,mask_elements,diff,record_missing}`:
  baselines are kept per session under their file name (a path's folders are ignored) and removed when the
  session closes.
- `device_sim_orientation {session,set|rotate}`: sets or rotates the display orientation, or reports it.
- `device_sim_location {session,action:"set",lat,lon}`: Android Emulator only.
- `device_app_clear_data {session,bundle_id}`: runs `pm clear`.
- `device_app_logs {session,bundle_id,lines}`: crash and ANR reports, then the app's last log lines.
- `device_sim_ui {session,setting,value}`: appearance (`light`, `dark`), `content_size` (x86sim's Dynamic Type names
  as Android's font scale) or `reduce_motion`; without `value` it reports the setting, without both all three.
- `device_sim_privacy {session,action,service,bundle_id}`: grant or revoke a runtime permission the app declares
  (`camera`, `microphone`, `location`, `contacts`, `photos`, `calendar`, … or an `android.permission.*` name), or reset.
- `device_sim_timezone {session,zone}`: sets an Olson name such as `Europe/Paris`, or reports it.
- `device_sim_locale {session}`: reports the locale and language order (setting them over ADB is not possible).
- `device_sim_shake {session}`: Android Emulator only.
- `device_sim_biometric {session,action,kind}`: `enroll`, `unenroll`, `match` or `nomatch` for an app's biometric
  prompt. On iOS (x86sim) `kind` is `face`, `touch` or `optic` (default: the device's) and answers `LAContext` as
  Apple's simulator does. On Android only Google's Emulator has a sensor: `kind` `touch` or empty; `enroll` sets a
  PIN Graftdeck owns (`1111`), walks the Settings wizard and touches the sensor (about 20 s), `match` touches the
  enrolled finger, `nomatch` another one, `unenroll` clears the PIN and with it the fingerprints.
- `device_nfc_tag {session,action,tag,seconds,package}` and `device_nfc_apdu {session,apdus}`: NFC without hardware
  (docs/guide/automation.md#nfc-android). On Cuttlefish (Android 15+) a presented NDEF tag is read by the phone's own
  NFC stack over its virtual radio (reads and the app's writes come back in `status`) and APDUs reach the app's
  `HostApduService` (screen on); on Google's Emulator a tag arrives as an NFC intent, and tag I/O needs the
  graftdeck-nfc library in a debuggable build; not on physical phones or iPhones.
- `device_snapshot {session,json}`: on Android too, `json: true` adds the whole UI dump as structured content (every
  node, parents, refs, pixel bounds), as x86sim's JSON snapshot does for iOS.
  On physical phones these tools only report: Graftdeck does not put a phone's settings back after a session.

Most Android input tools answer `"Input sent"`. `device_type` with `target` answers `"Input sent into a password
field"` or `"Input sent into a text field"`, `device_open_url` answers `"URL opened"`, `device_scroll_to` and
`device_wait_for` answer with the screen, `device_expect` answers `PASS` or `FAIL`, and `device_wait` answers
`"waited <duration>"`. Take a snapshot to see the screen after input; `after` is accepted but ignored.

For an Android source project, supply the Gradle wrapper. Source builds are enabled when the administrator
installs Android SDK components on the engine host, accepts the SDK licences themselves and sets
`backend.android.sdk_dir`. Use a prebuilt APK when SDK builds are disabled.

### Your own adb on a session's device

`graftdeck adb SESSION` on your computer opens a local port (`-listen`, default `127.0.0.1:0`) that tunnels to the session's Android device through the
panel, so Android Studio, `adb reverse`, an Appium or Maestro suite or any other adb tool uses it like a device
plugged in. Set `GRAFTDECK_URL` (or `-url`) to the panel's address and `GRAFTDECK_TOKEN` (or `-token-file`) to a token from
the **AI agents** page whose role may drive the session, run the `adb connect` line it prints, and stop it with Ctrl-C. The
tunnel ends when the session closes (before its device is reset or replaced for anyone else), and when the token is
revoked or expires. It needs the Android engine on the panel's machine (not reached through `ssh`). The panel address must be https, or http on this machine; `-insecure` accepts http to another machine on a network you trust.

## Reuse a prepared device

On x86sim, prepare a ready device once, then call `state_save {session, title}`. The call clears the device
clipboard, stops the device during the copy and restarts it to the home screen. The result includes the state
ID, model, iOS version, size in bytes, author and time. Full copies on hosts without reflinks can take several
minutes. The state includes any accounts signed in on the device and is available to the current organization.

Call `states_list` to find a state, then `session_open {state: "<id>"}` and `session_wait` as usual. The saved
model and runtime are used automatically. Explicit choices must match the state. Each session gets its own
device. Developers can save a session they can drive and call `state_delete {state: "<id>"}` for states in their
organization. Viewers can list states. Android saved states are not supported yet.

## Run tests

Open a session with your project or built app/test bundle. Wait for `ready`, then call
`session_test {session, scheme, target}` for x86sim, `session_test {session, target}` for Android source,
or `session_test {session, test_bundle: "test.apk", target}` for a prebuilt Android upload.
A completed call returns passed, failed and skipped counts, duration, and assertion messages with source
locations when available. Treat a positive `failed` count as a test failure. A run that gave no verdict has
`error` (starting with the test log's first error lines), `errors` and `log_url`. The panel's **Tests** tab shows
the log and result. The JUnit report is available at
`GET /api/sessions/{session}/test/{id}/junit.xml` using the returned run `id` and the agent token.

- **iOS source** uses a shared Xcode scheme or the Swift package in the project. Set `target` to narrow
  the run. **Prebuilt iOS** uses a simulator app zip containing hosted XCTest tests, or a zip with the
  app plus an XCUITest `-Runner.app` or logic `.xctest` named in `test_bundle`.
- **Android source** uses the Gradle wrapper and debug app and test variants when
  `backend.android.source_builds` permits Gradle. **Prebuilt Android** uses a zip containing both
  APKs. Name the instrumentation APK in `test_bundle` and use `app` if the upload contains multiple apps.
  Graftdeck discovers the runner targeting the app, or accepts `component` to select one.
  Leave `scheme` empty on Android. For either workflow, use `target` to run a test class such as
  `com.example.LoginTest`, one method such as `com.example.LoginTest#signsIn`, or a package such as
  `com.example.` or `com.example.*`. Omit `target` to run the whole suite.

**Maestro flows (Android).** `session_test {session, flow: "flows/login.yaml", env: {"PASSWORD": "..."}}` runs a
[Maestro](https://maestro.dev) flow file or folder of the upload or project with `maestro test` against the session's
device, instead of instrumentation tests; `app` installs that APK of a prebuilt upload first (otherwise run the app
with `session_run`). Each flow is one test case, a failed one has Maestro's message and its screenshot, and a flow's
`takeScreenshot` pictures come back too. `env` holds the flow's `${NAME}` variables: their values never reach the test
log. It needs `backend.android.maestro` (the operator installs Maestro on the engine host) and, because a flow's
`runScript` and `http` steps run there, the same permission as Gradle source builds (`backend.android.source_builds`).
`session_export_test {format: "maestro"}` makes such a flow from a session.

Set `record: true` to record the device's screen for the run: the result names `video` (`video.mp4` in the run's
folder, served like the JUnit report), also for a run that failed or was stopped. A recording a person started is
left alone (the run is then not recorded and says so), and a run longer than the recording limit keeps what was
recorded. Android has no recorder yet and refuses `record`. Checked on 14 Dec 2026: a real app's 16 unit tests on x86sim
gave a 150 s video.

Set `retry_failed` (1–3) to run each failed test again, alone, up to that many times; at most 20 failed tests are
retried. A test that passes on a retry counts as passed, and the result lists it under `retries` and counts it in
`flaky`, so a flaky test is reported instead of failing the run or being hidden. A run that gave no verdict, or a
stopped one, is not retried.

### GitHub Actions

Sign in either way. **Without a stored secret (recommended):** an organization admin adds a trust rule for the
repository under **Team › CI sign-in** (or `POST /api/org/ci-trusts {repository, role, ref?, environment?,
workflow?, max_ttl_seconds?}`), and the job grants `permissions: id-token: write` (plus `contents: read`); leave
`agent-token` out. The action asks GitHub for an ID token with the panel URL as its audience (or `oidc-audience`,
which must equal the panel's `agents.ci_audience` when that is set) and exchanges it for an agent token that lasts the
run (`timeout-seconds` + `request-timeout-seconds` + 60 s, at most the rule's `max_ttl_seconds`; with less, the run's
deadline shrinks so the session is still released in time). With trust rules of several organizations, set
`oidc-org`. **With a stored token:** make a developer agent token in **Agents** and save it as `GRAFTDECK_AGENT_TOKEN`.

A rule's role (viewer or developer) is what every matching run gets; CI never signs in as an admin, so it cannot
make tokens, invitations or secrets. Restrict `ref` (for example `refs/heads/main`) or `environment` for workflows that
also run on `pull_request_target` or on branches others can push.

A rule is bound to the repository, not just its name: GitHub reuses names after a rename, transfer or deletion,
never ids. Give `repository_id` and `repository_owner_id` when making the rule
(`gh api repos/OWNER/NAME --jq '.id, .owner.id'`) to bind it from the start; otherwise the first run that signs in
binds every rule of the organization for that repository, and rules added later for it take the same ids. After
renaming the repository, or to trust a new repository under an old name, delete all of the organization's rules
for that repository and make them again (or give the new ids). Each run's ID token signs in once.

Use a runner with network access to the panel. Replace `OWNER`, the action ref, and the example
repository and scheme with your own values.

```yaml
name: Simulator tests
on: [workflow_dispatch]
jobs:
  ios:
    runs-on: ubuntu-latest
    steps:
      - uses: graftdeck/graftdeck/.github/actions/graftdeck-test@YOUR_GRAFTDECK_REF
        with:
          panel-url: ${{ vars.GRAFTDECK_URL }}
          agent-token: ${{ secrets.GRAFTDECK_AGENT_TOKEN }}
          backend: x86sim
          git: https://github.com/YOUR_ORG/public-ios-app.git
          scheme: App CI
```

For a prebuilt Android job, set `backend: android`, supply `bundle: dist/app-with-tests.zip`,
`app: app.apk` and `test-bundle: test.apk`, and omit the Git and scheme inputs. The zip is produced
by an earlier step or job. The action uploads JUnit to the workflow's artifacts, requests session
release after the run, and fails the job for test failures or a run that could not complete.

**Pull request previews.** With `preview: true` the action builds and launches the pull request's app instead of
running tests, makes a live link to the device and posts it as one comment on the pull request (updated on every
push). The job needs `pull-requests: write`. The link is watch-only unless `preview-access: touch`; anyone who can read
the pull request can open it until it expires (`backend.x86sim.serve.link_ttl`, 2 h, for watch links;
`panel.control_ttl`, 15 min, for touch links), so keep `view` on public repositories. The session stays open for the
link and is closed by housekeeping after `session.idle_timeout`; a later run cannot close an earlier run's session
(each run signs in as its own token), so close stale previews in the panel when that matters. Pull requests from
forks get no `id-token: write` or write access to comments under `pull_request`.

```yaml
on: pull_request
permissions: { contents: read, id-token: write, pull-requests: write }
jobs:
  preview:
    runs-on: ubuntu-latest
    steps:
      - uses: graftdeck/graftdeck/.github/actions/graftdeck-test@YOUR_GRAFTDECK_REF
        with:
          panel-url: ${{ vars.GRAFTDECK_URL }}
          preview: true
          backend: android
          bundle: dist/app.apk
```

## Turn a session into a test

Everything an agent does on a device through Graftdeck's device tools is recorded so it can run again without a
model. `session_export_test {session, format}` returns the session as a test file:

- `format: "graftdeck"` (default): a replay script (`schema: "graftdeck.replay/v1"`). Each step is one tool call:
  `{action, args, element, vars}`, where `action` is one of `tap`, `long_press`, `type`, `key`, `press`, `swipe`,
  `scroll`, `scroll_to`, `open_url`, `wait_for`, `expect`, `wait` (the `device_<action>` tools) or `launch` /
  `terminate` (`session_app`).
- `format: "maestro"`: a Maestro flow (`appId`, then `launchApp`, `tapOn`, `inputText`, `swipe`, `scroll`,
  `scrollUntilVisible`, `extendedWaitUntil`, `assertVisible`, `pressKey`, `openLink`, `stopApp`, ...) for
  `maestro test`. It needs the session's app: run or launch it in the session first.
- `format: "appium"`: a Python test (Appium-Python-Client 5) for Graftdeck's WebDriver gateway: it reads
  `GRAFTDECK_URL` and `GRAFTDECK_TOKEN`, and `GRAFTDECK_SESSION`, `GRAFTDECK_PROJECT` or `GRAFTDECK_APP` for the
  device and app; elements are found by accessibility id or resource id, then by label or text, typed variables come
  from the environment, and biometric steps use Appium's `mobile:` commands.

Refs (`@e17`) do not survive a new session, so a step keeps the element a ref named by its accessibility identifier
(Android: resource-id) and label, and by the point it was touched only when it has neither. Calls that failed, reads
(snapshots, screenshots, logs) and calls an agent made to the engine directly are not steps. Actions without a replay
step yet (`fill`, `batch`, `drag`, `set_value`, hardware settings) are listed in the file's notes.

Text typed into a password field, text that is itself a credential and links with credentials are never recorded:
the step holds `${NAME}` (for example `${PASSWORD}`) and the file lists the names in `vars`. Pass the values when the
test runs: `session_replay {..., vars: {"PASSWORD": "..."}}` or `maestro test -e PASSWORD=... flow.yaml`.
On Android, text typed where no snapshot showed the field (no target, after a tap on a point) is also a variable,
`${TEXT}` or the field's name, because it may have been a password; take a snapshot before typing to keep plain text.
A Maestro flow never holds an expression a session typed: `${` in typed text is typed as it is (two `inputText`
commands), and a step whose link or app id holds `${` is left out with a note. A launch or terminate step takes no
`vars`.

`session_replay {session, script, vars, wait_s}` runs a replay script on a session you may drive, step by step
through the same device tools (the session's lease, your role and the timeline apply to every step). It looks for a
step's element for up to `wait_s` seconds (default 5, at most 60): engines with `wait_for` (both x86sim and Android)
find it by `id:` or label themselves, and other engines read new snapshots and tap the element's fresh ref. It stops at the first failing step and
answers each step's result (`ok`, `attempts`, `ms`, `error`), the failure with what the step `before` it answered (a tap
answers with the screen it left) and a screenshot (`file`, and `url` your token can GET). A replayed session is recorded too, with the same variables.

```
session_export_test {session: "2026…-ab12cd"}               -> {"schema": "graftdeck.replay/v1", "steps": [...]}
session_open {...} -> session_wait -> session_run {session}     (install the app on a fresh device)
session_replay {session, script, vars: {"PASSWORD": "..."}}  -> {"passed": true, "results": [...]}
```

### The same test on an iPhone and an Android device

`session_replay_together {sessions, from | script, vars, wait_s}` runs one script on up to 8 sessions of an organization
at the same time and compares them step by step. `from` takes the script from a session's recorded actions, `script`
passes one. In the panel it is **Devices › Side by side › Run on both**. The idea comes from
[mobile-runner](https://github.com/nassim-arifette/mobile-runner)'s `run_matrix`.

A script recorded on one platform is adapted to the other:

- `launch` and `terminate` of the script's own app act on the app each session runs, whatever its bundle id or package.
  A launch starts the app from the beginning on every device (alone, `session_app` brings an Android app that already
  runs forward as it was).
- An element is found by the name of its id (`dev.shop:id/login` on Android is `login` on iOS), else by its label. Give
  both apps the same ids and the test does not depend on the text.
- What belongs to one platform cannot be adapted: a tap on a bare point, or the launch of an app other than the
  script's own. The answer then names every such step, and nothing runs on any device.

You must be allowed to drive every session, and no person may have taken one over. A session that fails does not stop
the others. The answer:

```
{"passed": false, "steps": [{"step": 2, "action": "tap", "what": "tap button \"Buy\" id=buy"}, ...],
 "devices": [{"session": "…", "platform": "iOS", "state": "passed", "ms": 2140, "results": [...]},
             {"session": "…", "platform": "Android", "state": "failed", "failed": {"step": 2, "error": "…", "screenshot": {...}}}],
 "differs": [2],            the steps some sessions passed and others failed
 "rerun": ["…"]}            pass these as sessions to run only the failed ones again
```

## Appium tests, locators and biometrics

Graftdeck is an Appium server and device farm ([docs/guide/automation.md](guide/automation.md)): an Appium or W3C
WebDriver client connects to the panel's `/wd/hub` (Appium 1) or `/` (Appium 2+) with a token, and each session
gets a device with Appium's own WebDriverAgent (iOS) or UiAutomator2 server (Android) on it. Agents set this up and
look after it through MCP:

```
webdriver_info {}                                   -> URLs, auth, capabilities, server versions, and the Appium
                                                       commands the gateway serves / translates / refuses per platform
session_inspect {session, ref? | using?+value?,     -> elements with attributes and verified locators (Appium,
                 source?, max?}                        XCUITest, Espresso, UiAutomator, Maestro); using+value: only the
                                                       elements an Appium locator matches; source: page source XML
session_locate {session, using, value}              -> how many elements an Appium locator matches now, and which
device_sim_biometric {session, action, kind?}       -> enroll / unenroll / match / nomatch (Face ID, Touch ID,
                                                       Optic ID on x86sim; fingerprint on Google's Android Emulator)
device_nfc_tag {session, action, tag?, seconds?}    -> present / remove / status of an NDEF tag (Android: Cuttlefish
                                                       radio, Emulator intents)
device_nfc_apdu {session, apdus}                    -> APDUs to the app's HostApduService (Cuttlefish), responses
session_export_test {session, format: "appium"}     -> the session as a Python Appium test for the gateway
webdriver_sessions {}                               -> WebDriver sessions open now: commands, last command, idle end
webdriver_end {session}                             -> stop the WebDriver session on a session you drive
```

- `webdriver_info` is built from the gateway's own routing tables, so what it lists is what the code does. It answers
  `available: false` on the stdio server (`graftdeck mcp`), which has no gateway: use the panel's `/mcp`.
- `session_inspect` and `session_locate` take a new snapshot (as `device_snapshot` does: they need drive rights and
  refresh the session's refs). Locators are checked against the whole screen: each matches only its element. Password
  fields never show their text or value.
- Refs on Android change with every snapshot and are forgotten after every input, so a ref from one
  `session_inspect` is gone in the next: select an element there with a locator (`using: "id", value: "<resource
  id>"`) and act on it with `target: "id:<resource id>"` or its label, which stay valid. iOS refs (`@e8`) stay while
  the UI does.
- An exported Appium test restarts the app at its launch step (terminate, then activate), so it does not inherit
  the state the session left; repeated biometric matches become one `match_biometric` call, which retries until the
  prompt answers.
- Biometrics: a match answers the prompt the app shows. On x86sim, Graftdeck holds a match or no-match until a
  snapshot shows the Face ID or Touch ID prompt (up to 6 s, then it sends it anyway): x86sim drops an answer sent
  before the prompt is up (2 s after the tap: 4 of 4 dropped; 3.6 s or later: 22 of 22 unlocked). If the app is
  still locked, match again; if it shows a LocalAuthentication failure, tap its unlock control again for a new prompt. Android enrollment sets PIN 1111 (recorded, so `unenroll` clears only
  that PIN), walks Settings, stops if another window comes to the front, and brings the app back.
- A WebDriver session ends when its client deletes it, after `appium:newCommandTimeout` (default 300 s, at most an
  hour), or when its Graftdeck session closes; attached sessions (`graftdeck:session`) stay open. On iOS a
  WebDriver session relaunches the app when it starts and closes it when it ends, as Appium does; pass
  `appium:forceAppLaunch: false` to find the app as the session left it and `appium:shouldTerminateApp: false` to
  keep working in it after an attached test (both checked live on x86sim). Appium's location read works on iPhones
  (WebDriverAgent gets "Always" location access). Every WebDriver command lands in `session_timeline`.

## What differs from Xcode on a Mac

Builds run with Apple's open-source Swift Build on Linux (x86sim's `xcodebuild`). Found with a real app (Firebase,
RevenueCat, test plans) on 12 Dec 2026:

- **Build configuration.** A plain Xcode project or workspace builds with its scheme's own build configuration, as
  Xcode's Run does (for example `Development`), and its tests with the scheme's test configuration. Projects that x86sim
  prepares first (XcodeGen `project.yml`, Tuist, Carthage) and the other kinds it builds (Flutter, React Native, Expo,
  …) go through `x86sim dev build`, which uses `Debug`.
- **Run Script phases run in Linux bash.** macOS paths such as `/usr/bin/ditto` or `/usr/libexec/PlistBuddy` do not
  exist ("No such file or directory"). The build's PATH has x86sim's stand-ins for some tools (`ditto`, `PlistBuddy`,
  `plutil`, `xcrun`, `codesign`, `lipo`, …); `defaults`, `sw_vers` and `dwarfdump` have none. Skip steps a simulator
  build does not need (`[ "$PLATFORM_NAME" = iphonesimulator ] && exit 0`).
- **Tests.** A test plan's StoreKit configuration (`storeKitConfigurationFileReference`) is left out, because x86sim's
  `xcodebuild` refuses it; the test log says so. Test builds keep debug information in place
  (`DEBUG_INFORMATION_FORMAT=dwarf`): a dSYM of a hosted test bundle broke the app's signing. A test plan with several
  configurations runs each of them, as Xcode does.
- **Asset catalogs** with SVG or HEIC images need `rsvg-convert` and libheif's HEVC decoder on the engine host
  (RevenueCat's paywalls have both). **Engines › x86sim** shows whether they are there, and so does XCTest's platform
  files.

## Tools

Graftdeck's own tools: `status`, `backends`, `sessions_list`, `session_open`, `states_list`, `state_save`,
`state_delete`, `upload_start`, `session_wait`, `session_get`, `session_run`, `session_test`, `session_screenshot`
(PNG), `session_apps`, `session_app` (launch, terminate, uninstall), `session_app_log`, `session_timeline`,
`session_log`, `session_export_test`, `session_replay`, `session_replay_together`, `session_inspect`, `session_locate`, `webdriver_info`,
`webdriver_sessions`, `webdriver_end`, `device_type_secret` (types a stored secret of the session's
organization into a password field only (the focused one or `target`); the answer and the timeline say only "typed
secret NAME"), `secrets_list` (names only), `session_live_link` (a browser link to the live screen for a person),
`session_record` (MP4), `session_close`, `devices_models`, `devices_list`, `device_power`, `hosted_screen` and
`hosted_input` (the macOS that xnulinux hosts: its screen as a picture, and mouse and keyboard events into it),
`xcodes_list`, `logs_query`, `config_get`, `config_set`, `restart`, and `session_exec` when `panel.allow_exec` is on.

Device tools (`device_*`): the backend's own MCP tools that act on one device (x86sim: about a hundred: `snapshot`,
`tap`, `type`, `swipe`, `scroll`, `wait_for`, `expect`, `batch`, `app_logs`, `screenshot`, `open_url`, `sim_location`,
`sim_privacy`, `web_*`, `ax_*`, `debug_*`, `xctest_run`, …). Graftdeck replaces their `phone` argument with `session` and
fills in that session's device (in `batch`, every step's own `phone` is removed and a step with a tool Graftdeck does not
offer refuses the call), so an agent never holds the backend's tokens. A tool's arguments were checked on 11 Dec: no
forwarded x86sim tool names a device other than through `phone`. Tools that
act on the host or delete devices are not offered (`backend.x86sim.deny_tools`), and x86sim's own test flows (`flow_run`,
`flow_shrink`, `flow_record`) never are: they can run a shell command on the host and restore saved states of the whole
engine. Use `device_batch`, `session_replay` and `session_export_test` instead. Their descriptions are x86sim's own;
`backend.x86sim.watch_tools` lists the tools a viewer may use. Every other device tool requires drive rights. Options
that write a screenshot to a path, restart an app, clear a log, change text size, or reload a page also require drive rights.

`backends` returns the last MCP health and toolchain check. Before the first check, each backend has `checked: false`.
An installation admin can pass `{"fresh":true}` to refresh the results for everyone.

## What Graftdeck never does through MCP

Apple Account sign-in stays on the engine. `xcode_install` uses an archive from the installation's library,
and `xcode_download` uses the engine's existing Apple Account. `config_set` validates the replacement first, keeps
the old file as `.bak`, and takes effect after `restart`.
