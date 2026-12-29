# Test automation: Appium, the Inspect tab, biometrics and NFC

Graftdeck runs UI tests on iOS simulators (`x86sim`) and Android devices (Google's Android Emulator, Cuttlefish, and experimental physical phones). You can run Appium and W3C WebDriver suites against Graftdeck, inspect screens and copy locators in the panel, drive Face ID, Touch ID, and fingerprint prompts, and test an Android app's NFC code (tags and card emulation) without hardware, from the panel, an AI agent, or a test.

## Start in the panel: the Automation page

**Automation** in the panel's sidebar gathers what a test needs: the gateway's address, a ready snippet for Python,
Java, WebdriverIO, Robot Framework, Appium Inspector or curl with the platform and app you choose (an upload, a server
project or a running session), a button that makes a test token (shown once), the WebDriver sessions running now (open
one live, or end it), the recent test runs of your team's sessions, and what the gateway serves on each platform.
Inspect, Biometrics and NFC are on each device's page.

## What works with what


| Tool | Status | How to use it with Graftdeck |
| --- | --- | --- |
| Appium / W3C WebDriver clients | Works through Graftdeck's WebDriver gateway on iOS and Android: checked live (15 Dec 2026) with the Python client 5.3.1 and the Java client 9.5.0 (Selenium 4.34.0, `examples/HelloAgent/appium/java`: tap counter, Face ID / fingerprint unlock, page source, screenshot on both platforms) | Point the client at `https://<panel>/wd/hub` or `https://<panel>` with a Graftdeck token. On Android you can also run your own Appium server over `graftdeck adb`. |
| WebdriverIO | Works through Graftdeck's WebDriver gateway (tested with WebdriverIO 9); on Android also through your own Appium server | Set `hostname`, `port`, `path` (`/wd/hub` or `/`) and `headers: { Authorization: 'Bearer <token>' }` in `wdio.conf.js`. |
| Robot Framework (`AppiumLibrary`) | Works: checked live (15 Dec 2026) with Robot Framework 7.4 and AppiumLibrary 3.2.1 on iOS and Android (`examples/HelloAgent/appium/robot`: counter, biometric unlock, source, screenshot) | Pass `https://graftdeck:<token>@<panel>/wd/hub` as `remote_url` to `Open Application` (the token as the Basic password). |
| Appium Inspector | The desktop app was not run here (it means typing a token into a third-party app). The browser version (for example inspector.appiumpro.com) needs CORS: list its origin in `panel.webdriver_cors_origins` (checked 15 Dec 2026 in a browser: a listed origin reaches `/wd/hub` and `/`, an unlisted one and the panel's own API stay blocked) | Set Remote Host to `<panel>`, Remote Path to `/wd/hub` or `/`, and add header `Authorization: Bearer <token>`. For quick inspection without installing Appium Inspector, use Graftdeck's built-in **Inspect** tab. |
| Selenium Grid relay | Works: checked live (15 Dec 2026) with Grid 4.34.0 on iOS and Android (`examples/HelloAgent/appium/grid`) | Grid makes its own `POST /session` upstream and forwards no client header, so put the token in the relay URL as the Basic password: `[relay] url = "https://graftdeck:<token>@<panel>/wd/hub"`, and start the node with `-Dwebdriver.http.factory=jdk-http-client`. |
| Maestro | Works on Android; not supported on iOS | Run flows on the engine with `session_test {session, flow: "..."}` (needs `backend.android.maestro` and `backend.android.source_builds`), or from your machine over `graftdeck adb`. You can still export a Maestro flow from an iOS or Android session. |
| XCTest / XCUITest | Works on iOS | Run from the session's **Tests** tab, MCP `session_test`, or the included GitHub Action. Runs on one simulator (xcodebuild parallel testing is kept off on `x86sim`). |
| Android instrumentation (Espresso, UiAutomator) | Works on Android | Run from the session's **Tests** tab, MCP `session_test`, or the GitHub Action, from a Gradle source project or a zip with the app and test APKs. |
| Graftdeck's own MCP agent tools | Works on iOS and Android | Connect an MCP client to `/mcp` ([Connecting AI agents](agents.md)). Use `session_export_test` and `session_replay` to replay recorded sessions without a model, and `session_replay_together` to run one on an iPhone and an Android device at once. |
| Detox | Works on Android: checked live (15 Dec 2026) with Detox 20.50.1 and React Native 0.81.6 on Google's Emulator through `graftdeck adb` (`examples/HelloDetox`). On iOS, Detox expects macOS `xcrun simctl` and is not supported on `x86sim`. | Open a session, run `graftdeck adb SESSION -listen 127.0.0.1:PORT`, `adb connect 127.0.0.1:PORT`, then Detox's `android.attached` configuration with that serial. |
| Flutter integration tests / Patrol | Works on Android: checked live (15 Dec 2026) with Flutter 3.50.3 (`flutter test integration_test`) and Patrol 4.0.1 on Google's Emulator through `graftdeck adb` (`examples/HelloFlutter`). Turn Impeller off for the Emulator's software renderer: with it the emulator crashed (qemu SIGILL). On iOS, their CLIs expect macOS `xcodebuild`/`simctl`; prebuilt XCTest/XCUITest bundles can still run via `session_test`. | Same tunnel as Detox, then `flutter test integration_test -d 127.0.0.1:PORT` or `patrol test --device 127.0.0.1:PORT` (the Patrol CLI must match the `patrol` package version). |

## Graftdeck as an Appium server


Graftdeck exposes a W3C WebDriver and Appium-compatible gateway on the panel. When a client creates a session, Graftdeck opens a pool device (or attaches to an open session), builds or installs the app, starts Appium's own on-device automation server, and proxies the client's commands to it:

- **iOS**: WebDriverAgent (`appium-webdriveragent` `17.1.11`), built once per WDA and `x86sim` version and cached.
- **Android**: UiAutomator2 server (`appium-uiautomator2-server` `11.6.1`), installed on the device and forwarded over `adb`.

Both servers are downloaded at runtime and checked against pinned SHA-512 digests before use. Because Graftdeck proxies to Appium's own on-device servers, Appium locators and commands behave as they do with Appium itself. Every command appears in the session's activity timeline.

### Server URL and authentication

Point any Appium or WebDriver client at either URL:

- **Appium 1 style**: `https://<panel>/wd/hub`
- **Appium 2+ style (base path `/`)**: `https://<panel>`

On your own PC, use `http://127.0.0.1:7390/wd/hub` or `http://127.0.0.1:7390`.

Authenticate with a personal or agent token (`developer` or `admin` role) created under **Agents > Connect an agent** in either of two ways:

- **Bearer header**: `Authorization: Bearer <token>`
- **HTTP Basic**: any username (for example `graftdeck`) and the token as the password (for example `https://graftdeck:<token>@<panel>/wd/hub`, or the Python client's `AppiumClientConfig(username=..., password=...)`).

### Capabilities

Pass standard W3C / Appium capabilities and optional `graftdeck:*` capabilities when creating a session:

| Capability | Required | Meaning |
| --- | --- | --- |
| `platformName` | Yes | `"iOS"` or `"Android"`. |
| `appium:automationName` | No | `"XCUITest"` (iOS) or `"UiAutomator2"` (Android). Accepted by the gateway. |
| `appium:deviceName` | No | Device model, such as `"iPhone 17 Pro"` or `"Phone"`. |
| `appium:platformVersion` | No | OS version, such as `"27.2"` or `"16"`. |
| `appium:app` | No | A Graftdeck upload ID (from `POST /api/uploads` or MCP `upload_start`). |
| `graftdeck:project` | No | A project folder on the engine machine (for example `HelloAgent/ios`). |
| `graftdeck:git` | No | An `https://` Git repository URL to clone and build. |
| `graftdeck:session` | No | An existing Graftdeck session ID. Drives that open session instead of opening a new one. |
| `appium:bundleId` | No | iOS app bundle ID (for example `dev.graftdeck.helloagent`). |
| `appium:appPackage` | No | Android app package name (for example `dev.graftdeck.helloagent`). |
| `appium:appActivity` | No | Android launch activity (for example `.MainActivity`). |
| `appium:shouldTerminateApp` | No | iOS: `false` keeps the app open when the WebDriver session ends. Default `true`, as in Appium: WebDriverAgent closes the app it drove (the Graftdeck session stays open either way). |
| `appium:forceAppLaunch` | No | iOS: passed to WebDriverAgent (default `true`, as in Appium: the session relaunches the app). `false` keeps the app as the session left it (checked live on x86sim: same process, same state). |
| `appium:newCommandTimeout` | No | Idle seconds before Graftdeck deletes the WebDriver session. Default `300`, at most `3600`; `0` means `3600` (a shared farm never holds a device forever). |

The created session's response capabilities include:

- `graftdeck:session`: the Graftdeck session ID (also the outer WebDriver session ID).
- `graftdeck:sessionUrl`: the panel URL where teammates can watch the test run live.

Deleting the WebDriver session (`driver.quit()` / `DELETE /session/{id}`) closes the Graftdeck session and returns its device to the pool. Sessions attached with `graftdeck:session` stay open after the WebDriver session ends. `graftdeck:session` attaches only an open session of the same platform that you may drive. When the Graftdeck session ends from elsewhere (closed in the panel, its idle timeout, a lost device), its WebDriver session ends with it.

### Appium commands

Element commands, W3C actions, screenshots, page source and settings go to Appium's own on-device server unchanged.
Appium's drivers do some work themselves rather than on that server; the gateway does the same for these:

| Command | iOS | Android |
| --- | --- | --- |
| Activate, launch, terminate an app | WebDriverAgent's app routes | Graftdeck's app launch and terminate |
| Remove an app, is it installed | Graftdeck's device tools | Graftdeck's device tools |
| App state (`query_app_state`) | WebDriverAgent | `4` in the foreground, `0` when not installed; other states answer unsupported |
| Install an app from a path | Unsupported: upload it and pass the upload ID as `appium:app` | Same |
| Hide the keyboard, is it shown | WebDriverAgent | Unsupported |
| Deep links (`mobile: deepLink`, `driver.get(url)`) | WebDriverAgent's `/url` | Graftdeck's `open_url`; naming the app package is unsupported |
| Gestures (`mobile: swipe`, `scroll`, `tap`, `pinch`, `dragFromToForDuration`, `…Gesture`) | WebDriverAgent's gesture routes | The UiAutomator2 server's gesture routes |
| Clipboard | WebDriverAgent | The UiAutomator2 server; on Android 10 and later reading answers empty text (Appium reads it through its own Settings app, which Graftdeck does not install) |
| Location, orientation | Graftdeck's `sim_location`, `sim_orientation`; an altitude is ignored (answered as 0). Reading the location back works: WebDriverAgent gets "Always" location access when it starts | Same (location on Google's Android Emulator) |
| Hardware buttons (`mobile: pressButton`, `pressKey`) | Graftdeck's `press` | The UiAutomator2 server's key codes |
| Biometrics | See [Face ID, Touch ID and fingerprint](#face-id-touch-id-and-fingerprint) | Same |
| NFC (`mobile: nfcPresentTag`, `nfcRemoveTag`, `nfcStatus`, `nfcSendApdu`) | Unsupported (iOS NFC comes later) | See [NFC](#nfc-android) |
| Contexts | `NATIVE_APP` only; web views are not reachable through the gateway yet | Same |
| Files (push, pull), Appium screen recording | Unsupported | Unsupported |

An unsupported command answers W3C `unsupported operation` with the reason. Tried on real devices (15 Dec 2026, an iPhone 17 Pro on `x86sim` 0.13.3 and Android 15 (API 35) on Google's Emulator): app activate, terminate, state and installed; keyboard state; deep links; swipe gestures; clipboard; location; orientation; the Home button and Android key codes; biometrics; contexts; refused file pushes and `file:` URLs. The HelloAgent suite (taps, page source, app states, Face ID and fingerprints) passed again on `x86sim` 0.23.0 on 29 Dec 2026. The other rows follow Appium's drivers but were not tried live.

### Python (`Appium-Python-Client` 5)

```python
import os
from appium import webdriver
from appium.options.ios import XCUITestOptions
from appium.webdriver.client_config import AppiumClientConfig
from appium.webdriver.common.appiumby import AppiumBy

url = os.environ["GRAFTDECK_URL"].rstrip("/") + "/wd/hub"
token = os.environ["GRAFTDECK_TOKEN"]

options = XCUITestOptions()
options.platform_name = "iOS"
options.automation_name = "XCUITest"
options.device_name = "iPhone 17 Pro"
options.bundle_id = "dev.graftdeck.helloagent"
options.new_command_timeout = 300
options.set_capability("graftdeck:project", "HelloAgent/ios")

client_config = AppiumClientConfig(
    remote_server_addr=url,
    username="graftdeck",
    password=token,
    timeout=300,
)

driver = webdriver.Remote(command_executor=url, options=options, client_config=client_config)
try:
    print("Watch live:", driver.capabilities.get("graftdeck:sessionUrl"))
    button = driver.find_element(AppiumBy.ACCESSIBILITY_ID, "tap")
    for _ in range(3):
        button.click()
    assert driver.find_element(AppiumBy.ACCESSIBILITY_ID, "status").text == "Tapped 3 times"
finally:
    driver.quit()
```

A full cross-platform script (iOS and Android, including biometrics) lives in `examples/HelloAgent/appium/test_hello.py`.

### Java (`io.appium:java-client`)

```java
import io.appium.java_client.AppiumBy;
import io.appium.java_client.AppiumClientConfig;
import io.appium.java_client.ios.IOSDriver;
import io.appium.java_client.ios.options.XCUITestOptions;
import java.net.URI;
import java.time.Duration;

String url = System.getenv("GRAFTDECK_URL").replaceAll("/+$", "") + "/wd/hub";
String token = System.getenv("GRAFTDECK_TOKEN");

XCUITestOptions options = new XCUITestOptions()
    .setPlatformName("iOS")
    .setAutomationName("XCUITest")
    .setDeviceName("iPhone 17 Pro")
    .setBundleId("dev.graftdeck.helloagent")
    .setNewCommandTimeout(Duration.ofSeconds(300));
options.setCapability("graftdeck:project", "HelloAgent/ios");

AppiumClientConfig clientConfig = AppiumClientConfig.defaultConfig()
    .baseUri(URI.create(url))
    .readTimeout(Duration.ofMinutes(5))
    .withFilter(next -> request -> {   // the token on every request, session creation and quit included
        request.setHeader("Authorization", "Bearer " + token);
        return next.execute(request);
    });

IOSDriver driver = new IOSDriver(clientConfig, options);
try {
    System.out.println("Watch live: " + driver.getCapabilities().getCapability("graftdeck:sessionUrl"));
    for (int i = 0; i < 3; i++) {
        driver.findElement(AppiumBy.accessibilityId("tap")).click();
    }
    String status = driver.findElement(AppiumBy.accessibilityId("status")).getText();
    if (!"Tapped 3 times".equals(status)) {
        throw new AssertionError("Expected Tapped 3 times, got " + status);
    }
} finally {
    driver.quit();
}
```

### WebdriverIO 9

Send your token as a bearer header with `headers` in `wdio.conf.js`. (WebdriverIO's `user` and `key` reach only the request that opens the session, so later commands would be refused.)

```javascript
const panel = new URL(process.env.GRAFTDECK_URL);

export const config = {
  protocol: panel.protocol.replace(':', ''),
  hostname: panel.hostname,
  port: panel.port ? Number(panel.port) : (panel.protocol === 'https:' ? 443 : 80),
  path: '/wd/hub',
  headers: { Authorization: `Bearer ${process.env.GRAFTDECK_TOKEN}` },
  specs: ['./test/hello.spec.js'],
  maxInstances: 1,
  connectionRetryTimeout: 300000,
  capabilities: [
    {
      platformName: 'iOS',
      'appium:automationName': 'XCUITest',
      'appium:bundleId': 'dev.graftdeck.helloagent',
      'appium:newCommandTimeout': 300,
      'graftdeck:project': 'HelloAgent/ios',
    },
  ],
  framework: 'mocha',
  reporters: ['spec'],
  mochaOpts: { ui: 'bdd', timeout: 300000 },
};
```

A working WebdriverIO 9 project for both iOS and Android is in `examples/HelloAgent/appium/wdio/`.

### Robot Framework (`AppiumLibrary`)

```robotframework
*** Settings ***
Library    AppiumLibrary

*** Variables ***
${PANEL_HOST}    panel.example.com

*** Test Cases ***
Tap Counter Increments Three Times
    Open Application
    ...    https://graftdeck:%{GRAFTDECK_TOKEN}@${PANEL_HOST}/wd/hub
    ...    platformName=iOS
    ...    appium:automationName=XCUITest
    ...    appium:deviceName=iPhone 17 Pro
    ...    appium:bundleId=dev.graftdeck.helloagent
    ...    appium:newCommandTimeout=300
    ...    graftdeck:project=HelloAgent/ios
    Click Element    accessibility_id=tap
    Click Element    accessibility_id=tap
    Click Element    accessibility_id=tap
    Element Text Should Be    accessibility_id=status    Tapped 3 times
    [Teardown]    Close Application
```

## With an AI agent (MCP)

Everything on this page can be set up and looked after by an agent connected to Graftdeck's MCP server
([Connecting AI agents](agents.md)):

| Tool | What it gives the agent |
| --- | --- |
| `webdriver_info` | The gateway's URLs, how to authenticate, the capabilities a session takes, the on-device servers' versions, and the Appium commands the gateway serves, translates or refuses on each platform (read from the gateway's own tables). |
| `session_inspect` | The screen's elements with their attributes and locators that match only that element (Appium, XCUITest, Espresso, UiAutomator, Maestro), and the page source on request: the Inspect tab as data. Select one element by ref, or the elements an Appium locator matches (`using`, `value`); on Android, refs change with every snapshot, so use a locator there. |
| `session_locate` | How many elements an Appium locator (accessibility id, id, xpath, `-ios predicate string`, `-ios class chain`, `-android uiautomator`, ...) matches on the screen now, and which. |
| `device_sim_biometric` | Enroll, unenroll, match or fail Face ID, Touch ID or Optic ID (iOS) and a fingerprint (Google's Android Emulator). |
| `session_export_test` | The session's recorded actions as a Python Appium test (`format: "appium"`), a Maestro flow or a Graftdeck replay script. The Appium test restarts the app at its launch step and sends repeated biometric matches once, retrying until the prompt answers. |
| `webdriver_sessions`, `webdriver_end` | The WebDriver sessions open now (commands, last command, idle deadline), and stopping one that hangs. |

Paste this prompt to have an agent write an Appium test for a running `HelloAgent` session:

```text
For Graftdeck session "<SESSION_ID>", call webdriver_info, then session_inspect. Tap "Tap me" three times with
device_tap and check the status with device_expect. Use session_locate to confirm each locator you would put in a
test matches exactly one element. Then call session_export_test with format "appium" and show me the test and how to
run it against the gateway. Never print tokens, passwords, or secrets.
```

## Running in parallel (a farm)


Graftdeck acts as a device farm when several test workers connect at once:

1. **Ready pools first**: each `POST /session` takes a booted device from the ready pool when one is free (sub-second startup on a warmed host).
2. **Queued when full**: when the engine or organization reaches its live-session limit, incoming `POST /session` requests wait for room in arrival order (`session.room_wait`, 10 minutes by default) instead of failing right away.
3. **Set a generous client timeout**: give your WebDriver client at least a 5-minute HTTP read / session-creation timeout (`timeout=300` in Python, `readTimeout(Duration.ofMinutes(5))` in Java, `connectionRetryTimeout: 300000` in WebdriverIO). Queuing, a cold simulator boot, or the first WebDriverAgent build can exceed a client's default 60–120 second timeout.
4. **Always close sessions**: call `driver.quit()` in a `finally` or teardown block. An abandoned session holds its device slot until `appium:newCommandTimeout` expires (300 seconds by default).
5. **Size the host for concurrency**: allow roughly 3.5 GB of RAM per running iPhone or Android device plus about 6 GB for the host, and set ready pool sizes under **Engines**.
6. **Watch live runs**: log `graftdeck:sessionUrl` from each session's capabilities in CI so anyone investigating a failure can open the live screen or its saved activity timeline.

## Android with your own Appium server

You can run your own local Appium server against any open Graftdeck Android session today over `graftdeck adb`. This path was verified on Windows 11 / WSL2 with Appium `4.0.2` and `uiautomator2` driver `10.4.1` running a Python test (find by `id`, `UiSelector`, and `xpath`, click, page source, and screenshot).

1. Open an Android session in Graftdeck (from the panel, `graftdeck up -backend android`, or MCP `session_open`) and note its `SESSION_ID`.
2. On the machine running Appium, start the ADB tunnel with a token that can drive the session:

```bash
export GRAFTDECK_TOKEN="<token>"
graftdeck adb SESSION_ID -url https://<panel>
```

   Pass `-listen 127.0.0.1:PORT` to choose a fixed port, `-token-file <file>` to read the token from a file, or `-insecure` only if connecting over plain HTTP on a trusted private network.
3. In another terminal, connect local `adb` to the address `graftdeck adb` printed:

```bash
adb connect 127.0.0.1:PORT
adb devices
```

4. Install the `uiautomator2` driver if needed and start your Appium server:

```bash
appium driver install uiautomator2
appium
```

5. Point your Appium test at your local server (`http://127.0.0.1:4723`) with `appium:udid` set to `127.0.0.1:PORT` and your app's `appium:appPackage` and `appium:appActivity` (or `appium:app`):

```python
from appium import webdriver
from appium.options.android import UiAutomator2Options
from appium.webdriver.common.appiumby import AppiumBy

options = UiAutomator2Options()
options.platform_name = "Android"
options.automation_name = "UiAutomator2"
options.udid = "127.0.0.1:PORT"
options.app_package = "dev.graftdeck.helloagent"
options.app_activity = ".MainActivity"

driver = webdriver.Remote("http://127.0.0.1:4723", options=options)
try:
    driver.find_element(AppiumBy.ID, "dev.graftdeck.helloagent:id/tap").click()
    print(driver.find_element(AppiumBy.ID, "dev.graftdeck.helloagent:id/status").text)
finally:
    driver.quit()
```

6. Stop the tunnel with `Ctrl-C`. The tunnel also closes on its own when the session ends or the token expires or is revoked.

`graftdeck adb` requires the Android engine to run on the panel machine (not reached over `ssh`).

## The Inspect tab

Open any live device in the panel and select the **Inspect** tab to examine the current UI without installing Appium Inspector. Inspect reads the device's UI tree, so it needs control of the session (its owner, or an organization admin); viewers see a note instead. It also works on Android while an Appium session runs on the device (Graftdeck then reads the tree from that session's UiAutomator2 server).

- **Screen overlay and tree**: click any element on the screenshot or in the hierarchy tree to highlight it on both sides.
- **Attributes**: inspect the element's type or Android class, `name`, `label`, `text`, `value`, accessibility ID or `resource-id`, bounds, and state flags (`enabled`, `visible`, `clickable`, `selected`, `focused`, `checked`). Password and secure fields never expose their text or value.
- **Locators**: copy ready-to-paste locators verified to match only that element on the current screen:
  - **Appium**: `accessibility id`, `id`, `-ios predicate string`, `-ios class chain`, `-android uiautomator`, and `xpath`
  - **XCUITest** (Swift, such as `app.buttons["tap"]`)
  - **Espresso** (such as `onView(withId(R.id.tap))`)
  - **UiAutomator** (such as `By.res("dev.graftdeck.helloagent", "tap")`)
  - **Maestro** (such as `tapOn:` by `id:` or text)
- **Page source**: inspect or copy the full XML page source (WebDriverAgent format on iOS, UiAutomator2 format on Android).
- **Tap and Type**: trigger **Tap** or **Type** on the selected element right from the inspector. Actions go through Graftdeck's device tools, so they appear in the session's activity timeline and are captured for test export.
- **Export as test**: click **Export as test** and choose **Maestro** (YAML flow), **Graftdeck replay** (JSON script for `session_replay`) or **Appium** (a Python test for the WebDriver gateway: set `GRAFTDECK_URL`, `GRAFTDECK_TOKEN` and `GRAFTDECK_SESSION` or `GRAFTDECK_PROJECT`). Stored secrets and text typed into password fields are replaced with `${VAR}` placeholders.

## The same test on an iPhone and an Android device

**Devices › Side by side** shows two running devices next to each other, both usable. **Run on both** takes the actions
recorded on one of them (an agent's taps, or your own through its **Inspect** tab), or a Graftdeck replay file, and runs
them on both at the same time:

- The table fills step by step with each device's time, and marks the steps the two did not agree on.
- A launch starts the app from the beginning on both.
- A device that fails stops there with the error and what its screen showed; the other one finishes.
- After a fix, **Run again on Android** repeats only the device that failed and keeps the other one's results.

Elements are found by the name of their id (`accessibilityIdentifier` on iOS, `resource-id` or a Compose test tag on
Android), else by their label, so give both apps the same ids. A step that touches a bare point of one platform's screen
cannot run on the other: Graftdeck names it and runs nothing. Agents do the same with `session_replay_together`
([Connecting AI agents](agents.md)).

## Face ID, Touch ID and fingerprint

Graftdeck simulates biometric enrollment and authentication on supported engines:

| Engine | Supported biometrics | Details |
| --- | --- | --- |
| iOS (`x86sim`) | Face ID (`face`), Touch ID (`touch`), Optic ID (`optic`) | Tested with `LAContext`: enroll, tap **Unlock**, match → `"Unlocked"`; nomatch → `"Face Not Recognized"` / `"Try Face ID Again"`. |
| Android (Google's Android Emulator) | Fingerprint (`touch` or empty `kind`) | `enroll` sets a Graftdeck-owned PIN (`1111`, recorded for that emulator, session and Android user), walks the Pixel Imprint wizard (it stops if a window other than Settings comes to the front), and touches the emulator's sensor. `match` touches finger `1`, `nomatch` touches finger `2`, and `unenroll` clears the PIN. Tested with `BiometricPrompt` → `"Unlocked"` on match. |
| Android face unlock | Not supported | Not simulated by the emulator. |
| Android Cuttlefish and physical phones | Not supported | Biometric calls return unsupported (`501`). |

### In the panel

1. Open the device's page in the panel.
2. Open the **Biometrics** menu.
3. Choose **Enroll** (on iOS, pick Face ID, Touch ID, or Optic ID).
4. Trigger the app's biometric prompt (for example, tap **Unlock** in `HelloAgent`).
5. Choose **Match** to succeed or **No match** to test the failure path.
6. Choose **Unenroll** to remove the enrollment (and clear PIN `1111` on Android).

### Through an AI agent (MCP)

Use the `device_sim_biometric` tool with `session`, `action` (`enroll`, `unenroll`, `match`, or `nomatch`), and `kind` (`face`, `touch`, or `optic` on iOS; `touch` or omitted on Android):

```text
device_sim_biometric {session, action: "enroll", kind: "face"}
device_tap           {session, target: "id:unlock"}
device_sim_biometric {session, action: "match", kind: "face"}
device_snapshot      {session}
```

To test a failed attempt on iOS, pass `action: "nomatch"` instead of `"match"`. A match answers the prompt the app shows. On `x86sim`, Graftdeck holds a `match` or `nomatch` until a device snapshot shows the Face ID or Touch ID prompt, for up to 6 s, and then sends it anyway; the server log records the wait (`x86sim.biometric_prompt`). x86sim drops an answer that comes before its prompt is up: on the Windows test PC a match sent 2 s after the tap was dropped 4 of 4 times, and one sent 3.6 s or later unlocked 22 of 22. If the app is still locked, send the match again. If it shows a LocalAuthentication failure (an x86sim run once ended with the undocumented code -1000 after a dropped match), tap its unlock control again for a new prompt.

### In Appium and WebDriver tests

The WebDriver gateway maps Appium's biometric `execute_script` commands to `device_sim_biometric`:

**iOS** (`mobile: enrollBiometric` and `mobile: sendBiometricMatch`):

```python
driver.execute_script("mobile: enrollBiometric", {"isEnabled": True})
driver.find_element(AppiumBy.ACCESSIBILITY_ID, "unlock").click()
driver.execute_script("mobile: sendBiometricMatch", {"type": "faceId", "match": True})
```

Pass `"type": "touchId"` for Touch ID, `"match": False` for a non-matching attempt, and `{"isEnabled": False}` to unenroll.

**Android** (`mobile: enrollBiometric` and `mobile: fingerprint`):

```python
driver.execute_script("mobile: enrollBiometric", {"isEnabled": True})
driver.find_element(AppiumBy.ID, "dev.graftdeck.helloagent:id/unlock").click()
driver.execute_script("mobile: fingerprint", {"fingerprintId": 1})
```

`fingerprintId: 1` matches the enrolled finger; any other ID (such as `2`) triggers a non-matching touch. After `mobile: enrollBiometric`, the app that was in front comes back. On iOS, send `sendBiometricMatch` again if the app is still locked a few seconds after the first (see above).

## NFC (Android)

Graftdeck tests an Android app's NFC code without a phone or a reader: it presents NDEF tags to the app and sends APDUs
to the app's card emulation (`HostApduService`). What works depends on the engine:

| Engine | Present a tag | Tag I/O (read, write, `transceive`) | Send APDUs (card emulation) |
| --- | --- | --- | --- |
| Cuttlefish (Android 15+) | Yes, over its virtual NFC radio (Casimir): the phone's own NFC stack reads it and dispatches `NDEF_DISCOVERED` / reader mode as with a real tag | Yes (a Type 4 tag: NDEF read and, for a writable tag, write) | Yes, as a reader in the field |
| Google's Android Emulator | Yes, as NFC intents (`NDEF_DISCOVERED`, then `TECH_DISCOVERED`, `TAG_DISCOVERED`) through a small helper app Graftdeck installs | Only with the [graftdeck-nfc](../../sdk/android/graftdeck-nfc) library in a debuggable build of the app | No (no NFC service) |
| Physical phones | No: real NFC needs a real tag or reader | No | No |
| iPhones (`x86sim`) | Not yet | Not yet | Not yet |

Checked live on the Windows test PC (15 Dec 2026, Cuttlefish Android 17 and Emulator API 35) with
[HelloNFC](../../examples/HelloNFC): on Cuttlefish its `HostApduService` answered SELECT `00A4040007F04744444E4643` with
`9000` and PING `80010000` with `504F4E479000`, the phone read a presented tag (UID and both records on screen) and the
app's write came back decoded; on the Emulator the tag arrived as `NDEF_DISCOVERED` and, with the library, the write
came back too.

A tag is JSON: `uid` (hex, optional: a random 7-byte UID), `ndef` records (`{"kind": "text", "text", "lang"}`,
`{"kind": "uri", "uri"}`, `{"kind": "mime", "mime", "data_base64"}`, `{"kind": "external", "type", "data_base64"}`; at
most 16, 8 KiB of payload), `writable` (default `true`) and `max_size` (the NDEF file, default 2048 bytes). It stays
presented for `seconds` (1–300, default 30) or until removed; on Cuttlefish the phone reads it again about once a second,
as it does a real tag left on it, and repeated reads show as one event with a count. Status keeps the last 64 events
(128 KiB) of a tag. On the Emulator each event says where it came from: `helper` (Graftdeck's helper app) or
`app-reported` (the app under test, through graftdeck-nfc); an app cannot mark a tag delivered or change a read-only
tag. The library refuses tag I/O after the tag's expiry, and an app's write of up to 8 KiB arrives whole.

### In the panel

**NFC** on an Android device's toolbar (for whoever controls the session): what the engine supports, a form to present
a tag (text, URL and MIME records, UID, writable, seconds, target package on the Emulator) with its reads and decoded
writes, and on Cuttlefish a box for APDUs (one hex APDU per line; **HelloNFC ping** fills in an example).

### Through an AI agent (MCP)

- `device_nfc_tag {session, action: "present", tag, seconds?, package?}` presents a tag and waits briefly for the first
  read; `action: "status"` lists the events (`delivered`, `read`, `library`, `write`, `error`) and the decoded writes;
  `action: "remove"` takes it away. Every answer also says what the engine can do (`supported`: `tag`, `apdu`,
  `tag_io`) with a `note`, as the panel's status does. On the Emulator `package` is the app to deliver to (default: the session's app).
- `device_nfc_apdu {session, apdus: ["00A40400…", …]}` sends APDUs to the app's `HostApduService` (Cuttlefish, screen
  on) and answers each response.

### In Appium and WebDriver tests

```python
driver.execute_script("mobile: nfcSendApdu", {"apdus": ["00A4040007F04744444E4643", "80010000"]})
# {"responses": ["9000", "504F4E479000"]}
driver.execute_script("mobile: nfcPresentTag", {"uid": "04A1B2C3D4E5F6",
    "ndef": [{"kind": "text", "text": "hello", "lang": "en"}, {"kind": "uri", "uri": "https://example.com"}]})
driver.execute_script("mobile: nfcStatus", {})      # events and decoded writes
driver.execute_script("mobile: nfcRemoveTag", {})
```

The panel API is `GET /api/sessions/{id}/nfc`, `POST /api/sessions/{id}/nfc/tag` (`{"tag": {…}, "seconds", "package"}`),
`DELETE /api/sessions/{id}/nfc/tag` and `POST /api/sessions/{id}/nfc/apdu` (`{"apdus": […]}`, answered with
`responses` and `status_words`).

### Tag I/O on the Emulator: the graftdeck-nfc library

The Emulator has no NFC service, so `Ndef.getNdefMessage()` on a delivered tag throws "Call connect() first!". An app
that opens tags through [graftdeck-nfc](../../sdk/android/graftdeck-nfc) (`GraftdeckNfc.enableReaderMode`, then
`readNdef`, `writeNdef`, `transceive` on the handle it gets) receives Graftdeck's tags in debuggable builds as a Type 4
tag it can read and write; in release builds the library only passes through to Android's own NFC classes.

## Limits

- **WebDriver gateway**: downloads pinned `appium-webdriveragent` (`17.1.11`) on iOS and `appium-uiautomator2-server` (`11.6.1`) on Android on first use and checks their SHA-512 digests before running. The first WebDriverAgent build on `x86sim` takes roughly 1–2 minutes before being cached.
- **NFC**: Android only. Cuttlefish (Android 15+) has tags, tag I/O and card emulation over Casimir; NFC-A Type 4 tags only (Casimir does not exchange data for Type 2/NTAG/MIFARE or NFC-B/F/V); the engine must run on the panel host. The Emulator delivers tags as intents; tag I/O needs the graftdeck-nfc library. A tag presented from one Graftdeck process is seen by that process only (status and remove from the same one).
- **Biometrics**: Android fingerprint works on Google's Android Emulator only (not Cuttlefish, not physical phones). Android face unlock is not simulated. Enrolling a fingerprint on Android sets PIN `1111` until unenrolled. If Graftdeck stopped while setting that PIN, the next enroll or unenroll says so and names the manual step (clear the PIN in Settings) instead of guessing whose PIN it is.
- **Maestro**: server-side `session_test` flows run on Android only and need `backend.android.maestro` and `backend.android.source_builds`. Running Maestro on iOS is not supported yet.
- **XCTest / XCUITest**: runs on one simulator; xcodebuild parallel testing is kept off on `x86sim`.
- **Android Espresso on Cuttlefish Android 17**: suites built with an older Espresso fail with `NoSuchMethodException: android.hardware.input.InputManager.getInstance`. Run them on Google's Android Emulator (API 35) instead.
- **Own Appium server (`graftdeck adb`)**: Android only, and the Android engine must run on the panel host (not over `ssh`).
- **Timeouts**: idle WebDriver sessions close after `appium:newCommandTimeout` (default `300` s, max `3600` s). Graftdeck sessions are also bounded by `session.idle_timeout` and `session.max_lifetime`.
- **Taken over by a person**: while someone holds the device (**Take over** on its page), commands that act answer `unknown error` with who has it; `GET` commands and finding elements still work, and the WebDriver session goes on after the hand-back. If the test ends meanwhile, the device stays with the person.
- **Screen recording**: `session_record` and `session_test {record: true}` work on `x86sim` only; Android does not support screen recording yet.
- **Large screens in Inspect**: a screen with more than 5,000 elements, or an Android tree deeper than 256 levels, is refused with an error; page source is cut at 2 MiB.
- **Passwords in Inspect and exports**: secure and password fields never include their text or value in Inspect or page source dumps, and exported tests replace typed secrets with `${VAR}` variables.

## Ask your agent

Paste this prompt to test biometric unlock on a running `HelloAgent` session and export the flow as a Maestro test:

```text
For Graftdeck session "<SESSION_ID>", enroll biometrics with `device_sim_biometric` (`action: "enroll"`, `kind: "face"` on iOS or `"touch"` on Android), take a `device_snapshot`, tap the Unlock button (`id:unlock`), send a matching biometric (`action: "match"`), and take another `device_snapshot` to verify the lock status reads "Unlocked". Then call `session_export_test` with `format: "maestro"` and show me the exported flow. Never print tokens, passwords, or secrets, and ask me before accepting any licence on my behalf.
```

Paste this prompt to run native tests on a session and inspect any failures:

```text
For Graftdeck session "<SESSION_ID>", run the project's tests with `session_test` (pass `scheme` on iOS or `flow` for an Android Maestro flow if needed). Report passed, failed, and skipped counts; if any test fails, read the test log with `session_log` using `grep: "error:"` and include the exact failing lines and log URL. Never print tokens, passwords, or secrets, and ask me before accepting any licence on my behalf.
```
