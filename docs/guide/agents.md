# Connecting AI agents

Graftdeck exposes an MCP server at `/mcp` so AI agents—Claude Code, Codex, Gemini CLI, VS Code, Cursor, and other Streamable HTTP MCP clients—can open devices, build and run apps, inspect screens, run tests, and read logs. Everything an agent does appears in the session timeline, and you can watch or take over the same live screen in your browser.

Several agents can work in parallel with one device each. When the engine or team reaches capacity, new sessions wait for room in arrival order. Agents can see the queue in `session_wait` and should close their sessions as soon as they finish so the next agent can use the slot.

## Where the agent runs

Configure the MCP client on **your computer** (where Claude Code, Codex, or your editor runs).

- **Graftdeck on your own PC**: your panel URL is usually `http://127.0.0.1:7390`.
- **Graftdeck on a server**: use the server's reachable HTTPS URL (or `http://127.0.0.1:7390` over an SSH tunnel). Set up remote access first; see [Running on a server](server.md).

Even when your agent runs on your laptop, builds, simulators, and Android devices still run on the **engine machine**.

## 1. Create a token (or use browser OAuth)

1. Open **Agents > Connect an agent** in the panel.
2. Create a token, choose its role, and set an expiry (1 to 30 days by default).
3. Copy the token once and save it in a file only you can read (for example `~/.config/graftdeck/token` with `chmod 600`). Graftdeck stores only its SHA-256 hash and cannot show it again.

If your MCP client supports MCP OAuth (browser sign-in), you can skip creating a static token and add `https://<panel>/mcp` without an `Authorization` header. On the first call, the client opens the panel's consent page where you pick the organization, highest role, and duration.

## 2. Connect your client

### Fastest option on Linux and macOS: `graftdeck init`

On the machine where your agent runs, download the `graftdeck` binary for your OS and CPU from the releases page (verify it against `SHA256SUMS` and `SHA256SUMS.sig` per [SECURITY.md](../../SECURITY.md#release-signatures)), then run:

1. Check which clients are installed:

```bash
graftdeck init
```

2. Preview the changes:

```bash
graftdeck init --all --skill --url https://your-panel --token-file ~/.config/graftdeck/token --dry-run
```

3. Apply the changes:

```bash
graftdeck init --all --skill --url https://your-panel --token-file ~/.config/graftdeck/token
```

`graftdeck init` writes the Graftdeck MCP server into Claude Code, Codex, Gemini CLI, VS Code, and Cursor, backs up every modified file first, sets mode `0600` on files that store a token, and installs the Graftdeck skill for Claude Code and Codex. Add `--force` when replacing an existing entry (for example after rotating an expired token). Pass `--insecure` only if you intentionally connect over plain HTTP to a trusted private-network server.

On Windows, use the panel's **Agents > Connect an agent** dialog instead (`graftdeck` release binaries are built for Linux and macOS).

### Claude Code

1. Run the command from **Agents > Connect an agent** (add `-s user` to enable it in all folders):

```bash
claude mcp add --transport http graftdeck https://<panel>/mcp --header "Authorization: Bearer <token>"
```

2. Start a **new** Claude Code session. Running sessions load MCP servers only when they start.

Alternatively, install the Claude Code plugin (`/plugin marketplace add graftdeck/graftdeck`, then `/plugin install graftdeck@graftdeck`) and set `GRAFTDECK_URL` and `GRAFTDECK_TOKEN` in the shell that starts Claude Code. Use the plugin **or** `graftdeck init --client claude`, not both.

Long builds and test runs stay connected because Graftdeck sends progress notifications every 15 seconds (Claude Code ends silent calls after 60 seconds).

### Codex

1. Add the `[mcp_servers.graftdeck]` entry from **Agents > Connect an agent** to `~/.codex/config.toml`:

```toml
[mcp_servers.graftdeck]
url = "https://<panel>/mcp"
bearer_token_env_var = "GRAFTDECK_TOKEN"
tool_timeout_sec = 3600
```

   Keep `tool_timeout_sec = 3600` so Codex does not time out long builds or tests at its default 300-second limit.
2. Export `GRAFTDECK_TOKEN` in the shell that starts Codex:
   - Linux/macOS: `export GRAFTDECK_TOKEN="<token>"`
   - Windows PowerShell: `$env:GRAFTDECK_TOKEN = "<token>"`
3. Optionally install the skill with `codex plugin marketplace add graftdeck/graftdeck` and `codex plugin add graftdeck@graftdeck`.

### Any other Streamable HTTP MCP client

Point your client at `https://<panel>/mcp` with `Authorization: Bearer <token>` (or browser OAuth). See [Agent guide](../AGENTS.md) for JSON snippets for Gemini CLI, VS Code, Cursor, Paperclip, and local stdio (`graftdeck mcp`).

## 3. Verify the connection

1. Start a new session in your AI agent.
2. Ask the agent to call the Graftdeck `status` tool with `{}`.
3. Confirm it returns your configured backends, visible live sessions, and your role.

## Tokens and roles

Graftdeck has two token types:

- **Personal token**: acts as you, with your role in the organization (or a lower cap you choose).
- **Agent token**: created by an organization admin as a dedicated team member with its own name and role.

Every token's name is recorded in session timelines, expires automatically, and can be revoked anytime under **Agents**.

| Role | What the token can do |
| --- | --- |
| `viewer` | Read-only tools across the organization: status, models, sessions, logs, timeline, and watch-safe device tools. |
| `developer` | Opens sessions, uploads apps, builds, runs, tests, drives devices, saves/deletes states, and types stored secrets into password fields—for its own sessions. |
| `admin` | Organization admin: drives every session in the organization. |
| Installation admin | A personal token of an installation admin (or local stdio with `GRAFTDECK_MCP_ADMIN=1`): adds the Graftdeck admin tools across the installation. |

## What agents can do

With a `developer` or `admin` token, an agent can:

- Open iOS or Android sessions, wait for ready, upload source projects or prebuilt apps (`.zip`, `.tar.gz`, `.app`, `.ipa`, `.apk`), build, launch, and rebuild incrementally in the same session.
- Read screens as text (`device_snapshot`), tap, type, swipe, scroll, check assertions (`device_expect`), and take screenshots.
- Type encrypted organization secrets (stored under **Team > Secrets**) into password fields using `device_type_secret` without ever seeing the secret values.
- Run XCTest, Android instrumentation tests, and Android Maestro flows, read build/test/app logs, and export or replay recorded sessions as tests (a Graftdeck replay script, a Maestro flow or a Python Appium test).
- Prepare and look after Appium testing: read the gateway's URLs, capabilities and supported commands (`webdriver_info`), get verified locators for every element on the screen (`session_inspect`), check a locator before using it (`session_locate`), enroll and match Face ID, Touch ID or a fingerprint (`device_sim_biometric`), and list or stop running WebDriver sessions (`webdriver_sessions`, `webdriver_end`). See [Test automation](automation.md#with-an-ai-agent-mcp).
- Create a live browser link (`session_live_link`) so you can watch or use the device.

**Take over.** Press **Take over** on a device's page when you want it to yourself: the agent's taps, runs, tests and
WebDriver commands are refused with your name and the time, while it can still read the screen and the logs. Press **Hand
back** when you are done and a waiting agent goes on. The hold ends by itself after 30 minutes (`session.takeover`); press
**Take over** again after that if you need longer. A batch of taps stops after
the step under way; a build or test that was already running finishes first.

Graftdeck never takes an Apple ID, raw Apple password, or signing keys through MCP, and never accepts third-party licences on your behalf.

## Admin work through agents

Everything an admin does in the panel has an MCP tool with the same permission, checks and audit entry, so an agent can
run the whole installation for you, on your own PC or on a server. Long work (installing Xcode, fetching a runtime or an
image) returns a job ID at once, and `job_get` reads its progress.

- **Installation admin token** (a personal token of an installation admin): engines (`engine_list`, `engine_add`,
  `engine_switch_android`, `engine_remove`, `engine_pool_set`, `engine_defaults_set`, settings checks), Xcode
  (`xcodes_list`, `xcode_add`, `xcode_install`, `xcode_download`, `xcode_account`, `xcode_delete`), iOS runtimes
  (`runtime_list`, `runtime_fetch`, `runtime_check_delete`, `runtime_delete`), the Android image (`android_image_fetch`),
  pre-translation, users (`user_list`, `user_create`, `user_update`, `user_reset`), organizations (`org_list`,
  `org_create`, `org_limits_set`, `org_delete`), configuration (`config_get`, `config_set`), service logs and `restart`.
- **Organization admin token**: members (`member_list`, `member_role_set`, `member_remove`), invites (`invite_list`,
  `invite_create`, `invite_revoke`) and token records (`token_list`, `token_revoke`). No tool creates a token: a token is a
  secret, and you create it yourself under **Agents**.

Use a `developer` or `viewer` token for day-to-day app work. Give an agent an admin token only when you want it to
administer Graftdeck, and keep it short-lived. Local stdio (`graftdeck mcp`) offers the installation tools only with
`GRAFTDECK_MCP_ADMIN=1`.

## Ask your agent

To connect your computer to Graftdeck using `graftdeck init` (fill in `<PANEL_URL>` and `<TOKEN_FILE>`):

```text
Connect this machine to my Graftdeck server at <PANEL_URL>; my token is in the file <TOKEN_FILE>, and you must never print, echo, or paste the token or any password. If `graftdeck` is not on PATH, download the binary for this OS and CPU (graftdeck-linux-amd64, graftdeck-linux-arm64, graftdeck-darwin-arm64, or graftdeck-darwin-amd64) from the newest release at https://github.com/graftdeck/graftdeck/releases (pre-releases included), verify it against SHA256SUMS and SHA256SUMS.sig as SECURITY.md shows (Release signatures), and put it in ~/.local/bin. Run `graftdeck init` to see which agents are here, then run `graftdeck init --all --skill --url <PANEL_URL> --token-file <TOKEN_FILE> --dry-run`, show me what it would change, and after I agree run it again without --dry-run (ask me before adding --force if an existing entry differs). Ask me before accepting any licence on my behalf. Finally tell me to start a new session (and set GRAFTDECK_TOKEN from that file in the shell for Codex), then call `status` with {} and report the backends and my role.
```

Once connected, paste this prompt in a project folder to build, run, and inspect your app on Graftdeck:

```text
Call Graftdeck `status` with {} to check the available backends, then open a session for the mobile app in this folder (upload it with `upload_start`, wait for `session_wait` to return `ready`, and run it with `session_run`). Take a `device_snapshot` once the app launches, report what is on screen and any errors in `session_app_log`, and close the session with `session_close` when finished. Never print tokens, passwords, or secrets, and ask me before accepting any licence on my behalf.
```
