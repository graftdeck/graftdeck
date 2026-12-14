# @graftdeck/agent-device-provider

Use your own [Graftdeck](https://github.com/graftdeck/graftdeck) panel's iOS simulators (x86sim) and
Android devices (Cuttlefish, the Google Emulator or physical phones) from [agent-device](https://github.com/callstack/agent-device),
beside the cloud providers it supports. Each agent-device lease opens one Graftdeck session; closing
the lease closes the session. Everything the plugin does shows up in the session's timeline on the
panel, where a person can watch it.

Status: built for agent-device 0.22 (plugin API version 3, checked against callstack/agent-device at
`496995bc`, the commit in `AGENT_DEVICE_REF`). Not published to npm.

## Configuration

| Variable | Option | |
|---|---|---|
| `GRAFTDECK_URL` | `url` | The panel's address, e.g. `https://graftdeck.example.com` (a path prefix is kept). No user, password, query or fragment. Use https outside a trusted network: the token travels in a header. |
| `GRAFTDECK_TOKEN` | `token` | An **agent token** or a **personal token** with the developer role or higher, from the panel's **Agents** page. A token from the MCP browser sign-in does not work: Graftdeck accepts those only at `/mcp` and `/api/uploads`, and the plugin opens sessions through `/api/sessions`. |
| `GRAFTDECK_ORG` | `organization` | Optional. The organization (id or name) the token must belong to; `connect` refuses a token of another one. A token works in exactly one organization, so this is a check, not a switch. |
| | `iosBackend` | The engine an iOS lease opens on: `x86sim` (default) or `xnulinux`. |

Without a URL or token the plugin stays installed but **dormant** (`missing_provider_credentials`),
so it can be added before it is configured. A credential passed as an option is not read from the
environment and is left out of the daemon's credential fingerprint.

## Register it in agent-device

The package is not on npm. Build the tarball (this downloads agent-device and its dependencies, see
`scripts/build.sh`), then add it:

```sh
integrations/agent-device/scripts/build.sh          # -> graftdeck-agent-device-provider-0.1.0.tgz
agent-device plugins add ./integrations/agent-device/graftdeck-agent-device-provider-0.1.0.tgz
export GRAFTDECK_URL=https://graftdeck.example.com
export GRAFTDECK_TOKEN=...                           # an agent token (developer role)
export AGENT_DEVICE_SESSION=checkout-ios
agent-device connect graftdeck --platform ios --device "iPhone 17 Pro"
agent-device install com.example.app ./build/MyApp.app   # a simulator .app (folder or zip), an .ipa or an .apk
agent-device open com.example.app
agent-device snapshot -i
agent-device press @e3
agent-device close
agent-device disconnect
```

For Android: `agent-device connect graftdeck --platform android --device Phone` (models: `Phone`,
`Tablet`, `Phone (Full HD)`, `Foldable (open)`; `devices_models` on Graftdeck lists them).
`--provider-os-version` picks the runtime (an x86sim runtime build such as `24B8117`, or a version).
After adding or updating the plugin, close your sessions and run `agent-device daemon stop`.

An embedding host passes the options to the factory instead:

```js
import graftdeck from '@graftdeck/agent-device-provider/agent-device';
const plugin = graftdeck({ url: 'https://graftdeck.example.com', token: process.env.GRAFTDECK_TOKEN });
```

## How it maps

| agent-device | Graftdeck |
|---|---|
| lease `allocate` | `POST /api/sessions {backend, device, runtime}`, then `GET /api/sessions/{id}` until `ready`; the session id is journaled through `rental.rented`. A caller that gives up or passes its deadline gets its session closed. |
| lease `heartbeat` | `GET /api/sessions/{id}`; `closed`, `failed` or gone answers `provider-instance-ended`, the reason on which the daemon ends the lease; `lost` is reported (Graftdeck may recover it). |
| lease `release` | `POST /api/sessions/{id}/down`, confirmed only when the session reads `closed`/`failed` or is gone. |
| `recoverRental` | the same close for the journaled session id. |
| inventory | only the leased device of the lease asked about. |
| `connect` verify | `GET /api/me`: the token, its role (`use` permission) and the organization. |
| `install` | `POST /api/uploads` (chunked, `Upload-Offset`; a `.app` folder is sent as a `.tar.gz` made with `tar`), then MCP `session_run {session, upload}` with a 30-minute budget and a progress token, so Graftdeck streams progress while it installs. |
| `open` / `close` an app | MCP `session_app {action: launch\|terminate}`; iOS launch arguments use `device_app_launch`. Deep links: `device_open_url`. |
| `snapshot` | MCP `device_snapshot` (iOS: x86sim's structured JSON with frames in points; Android: Graftdeck's element lines with pixel bounds), read through agent-device's own iOS AX-tree and Android uiautomator readers. |
| `screenshot` | MCP `session_screenshot` (PNG). |
| `press`, `longpress`, `focus` | `device_tap`, iOS `device_long_press`, Android a held `device_swipe` on one point. |
| `type`, `fill` | `device_type` (iOS `fill` taps the field, then types with `clear`). |
| `scroll` | iOS `device_scroll`; Android a `device_swipe` across the middle of the screen. |
| `back`, `home` | iOS `device_swipe direction=back`, `device_press home`; Android `device_key Back`/`Home`. |

Device input goes over Graftdeck's MCP server (Streamable HTTP at `/mcp`, bearer token), the only
place Graftdeck offers its device tools; the session lifecycle uses the panel's JSON API.

## Known gaps

- **Not built against agent-device here.** The Graftdeck side (client, lease lifecycle, interactor,
  snapshot reading, plugin factory, connect) is tested with `node --test` against a local stand-in for
  the panel. The two modules that call agent-device at run time, `src/platform-runtime.ts` (the
  platform runtime owner and its operation facts) and `src/agent-device-snapshot.ts` (the snapshot
  readers), mirror the Revyl provider but have not been compiled or run: `scripts/build.sh` does both,
  plus agent-device's packed-install smoke.
- **No DeviceRouter booking.** The plugin declares no `hostedAttachment`: Graftdeck is self-hosted, so
  there is no cloud booking to attach to.
- **No lease renewal on Graftdeck.** Housekeeping (`internal/panel/panel.go` `Housekeeping` ->
  `session.Manager.Reap`) closes sessions stuck preparing or closing (`store.Stale`), lost ones after
  `session.lost_close` (default `10m`), and—via `closeIdle`—ready sessions unused past
  `session.idle_timeout` (default `2h`: no tool call, run, test, app action or live screen opened or
  renewed) or open longer than `session.max_lifetime` (default `12h`). A daemon killed before
  `release` leaves its session open until the next daemon's `recoverRental`, a person closes it on the
  panel, or housekeeping closes it after `session.idle_timeout` / `session.max_lifetime`.
- **No idempotent open.** `POST /api/sessions` takes no client key, so a session whose open request
  was sent but never answered cannot be found again (`release` reports it `unknown`).
- **Android:** `fill` is refused (Graftdeck's Android tools cannot empty a field); typing is printable
  ASCII only (`adb shell input text`), sent in pieces of 256; the snapshot is flat and Graftdeck keeps
  only a class's last name (`Button`), which the plugin maps back to `android.widget.*`/`android.view.*`;
  element refs change on every snapshot.
- **Refused for now:** rotation, settings, keyboard status/dismiss, clipboard, alerts as their own
  commands (read them from the snapshot), app log streaming, app list, recording, network capture,
  gesture plans (pinch, drag), scroll `--pixels`/amount, screenshot `--pixel-density`, `reinstall` as a
  clean install, launch arguments on Android, and `--provider-app` (install after connect instead).
- **`install` also launches the app:** Graftdeck has no install-only call (`session_run` installs and
  launches). `reinstall` is refused: an install over an app keeps its data.
- **iOS roles:** x86sim's roles are mapped to XCUIElement type names (`button` -> `Button`, `text` ->
  `StaticText`, ...); roles outside the table become `Other`.
- **tvOS and visionOS** devices are not leased: agent-device's lease backends here are
  `ios-instance` and `android-instance`.

## Tests

```sh
cd integrations/agent-device
npm test        # node --test test/*.test.ts; Node 22.18 or newer (TypeScript runs without a build); no install
```
