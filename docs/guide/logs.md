# Logs and session export

Graftdeck collects live and saved app logs, per-run build and test logs, and a masked zip export of each session.

## Where logs live

All session logs, build logs, test logs, and Graftdeck's own service log are stored on the **engine machine**:

- **Your own PC (Windows)**: inside the `Graftdeck` WSL2 distro under `~/.graftdeck/`.
- **Your own PC (Linux)**: on that Linux machine under `~/.graftdeck/`.
- **A Linux server**: on the server, not on the computer whose browser shows the panel.

You read and download them from your browser or through an AI agent over MCP.

## 1. App logs

### Follow the app in front

1. Open a live device session in the panel.
2. Open the **Logs** pane.
3. The Logs pane follows **the app in front by itself**, however that app was opened (launched by Graftdeck, opened by an agent, or tapped on the home screen).
4. Every log level is streamed, including debug lines (`os_log` unfiltered on `x86sim`; all `logcat` levels on Android).
5. When another app moves to the front, or the same app restarts with a new PID, the stream prints a divider line (`── ID in front (pid N) ──`, or `── no app in front (home screen) ──`) and shows the new app's recent lines.

Through MCP, call `session_app_log` without `bundle_id` to read the foreground app's log and its last crash report. Over the HTTP API, `GET /api/sessions/{id}/applog?foreground=1` streams the foreground app's log.

### Read logs for a named app

1. In the **Logs** pane, clear **Follow the app in front**, type the app's iOS bundle ID (such as `com.example.MyApp`) or Android package name (such as `com.example.app`), and choose **Show** (its recent lines) or **Follow** (live). **Show its log** in an app's menu under **Apps** opens this view for that app.
2. Through MCP, call `session_app_log {session, bundle_id: "com.example.app"}`.
3. Over the HTTP API, call `GET /api/sessions/{id}/applog?bundle=com.example.app`.


### Saved app logs

1. In a session's **Logs** pane, pick a file under **Saved app logs**. Graftdeck saves an app's log when the session closes and when an app closes right after its launch.
2. Closed sessions keep their logs readable afterwards.
3. On Android, non-follow app log requests also work after an app has stopped (Graftdeck falls back from PID-filtered `logcat` to UID-filtered `logcat`).

## 2. Build and test logs

Every app build and test run writes its own log file on the engine machine. Each log starts with what ran where and ends with how it finished.

1. **In the panel**: open the session's **Tests** tab (and session timeline) to read test results, JUnit summaries, and build or test logs.
2. **Through an agent**:
   - Failed builds and test runs include the first error lines and the log URL directly in their answer.
   - Use `session_log {session, name?, grep?, tail?}` to read a build or test log without downloading the entire file. By default it reads the newest build or test log (last 200 lines, up to 2000; capped at 60 KB per answer). Pass `grep` (for example `"error:"`) for case-insensitive matching lines with line numbers.
   - Use `session_get {session}` to list all saved files and download URLs (`GET /api/sessions/{id}/files/logs/{name}`).
   - Fetch JUnit XML for a test run from `GET /api/sessions/{session}/test/{id}/junit.xml`.
3. **Graftdeck's own service log (admins)**: installation admins can inspect and export Graftdeck's service log from **Settings > Logs** (API: `GET /api/logs` and `GET /api/logs/export`, which returns a masked `.gz` archive).

## 3. Export a session

1. Open the session's page in the panel.
2. Click **Export** (API: `GET /api/sessions/{id}/export`).
3. Graftdeck downloads a single `.zip` archive containing:
   - `README.txt`
   - `activity.txt` and `activity.jsonl` (the session timeline)
   - Text logs (build, test, and app logs)
   - Terminal recordings
   - Test summaries and JUnit reports
   - This session's lines from `graftdeck.jsonl`

Screenshots and video recordings are omitted from the export zip.

### Secret masking in exports

- Graftdeck masks stored organization secrets (from **Team > Secrets**) across every file in the export zip, including old values of secrets that were replaced or deleted.
- If the secrets vault exists on the server but cannot be read, Graftdeck refuses the export (`503`) rather than sending unmasked logs.
- Note that live app logs in the browser and `session_app_log` show whatever the app itself prints; masking is applied to exports.

## Ask your agent

Paste this prompt to inspect the foreground app's logs and recent build or test errors on a session:

```text
For Graftdeck session "<SESSION_ID>", read the foreground app's logs and latest crash report with `session_app_log` (without passing `bundle_id`), and check the newest build or test log with `session_log` using `grep: "error:"`. Summarize the errors with exact log lines and file names. Never print tokens, passwords, or secrets, and ask me before accepting any licence on my behalf.
```

To inspect a specific app's logs and list downloadable session artifacts:

```text
For Graftdeck session "<SESSION_ID>", call `session_app_log` with `bundle_id: "<BUNDLE_OR_PACKAGE_ID>"` and call `session_get` to list the session's saved logs and test reports. Tell me what went wrong and which log files are available. Never print tokens, passwords, or secrets, and ask me before accepting any licence on my behalf.
```
