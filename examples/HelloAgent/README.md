# HelloAgent

This pair of small iOS and Android apps exercises UI automation, unit tests, Maestro flows, the panel's **Inspect** tab, and biometric unlock on Graftdeck. Both apps share the app ID `dev.graftdeck.helloagent`.

## What the two apps show

- **iOS (`ios/`)**: SwiftUI app configured with XcodeGen (`ios/project.yml`, scheme `HelloAgent`, deployment target iOS 27.0).
- **Android (`android/`)**: Kotlin and Views Gradle project (`compileSdk` 35, `minSdk` 28, JDK 17, launch activity `.MainActivity`).
- **Tap counter**: opens with the status `"Built without a Mac"`. Each tap on **Tap me** increments the counter, updates the status (`"Tapped 1 time"`, `"Tapped 2 times"`, `"Tapped 3 times"`), switches the icon to a checkmark, and writes a log line (`HelloAgent`).
- **Biometric unlock**: starts with the lock status `"Locked"`. Tapping **Unlock** triggers `LAContext` on iOS or `BiometricPrompt` on Android. A matching biometric changes the lock status to `"Unlocked"`. A non-matching attempt shows `"Face Not Recognized"` / `"Try Face ID Again"` on iOS or `"Not recognized"` on Android.
- **XCTest unit tests (`ios/HelloAgentTests/TapCounterTests.swift`)**: three unit tests covering `TapCounter` (`testStartsWithNoTaps`, `testOneTapIsSingular`, `testThreeTapsArePlural`) under the `HelloAgent` scheme.
- **Maestro flow (`android/flows/tap.yaml`)**: launches `dev.graftdeck.helloagent` with `clearState: true`, checks `"Built without a Mac"`, taps **Tap me** once (`"Tapped 1 time"`), then twice more (`"Tapped 3 times"`).

### Element identifiers

| Element | iOS accessibility ID | Android resource ID |
| --- | --- | --- |
| Status text | `status` | `dev.graftdeck.helloagent:id/status` |
| Tap me button | `tap` | `dev.graftdeck.helloagent:id/tap` |
| Unlock button | `unlock` | `dev.graftdeck.helloagent:id/unlock` |
| Lock status text | `lock` | `dev.graftdeck.helloagent:id/lock` |

## Run in Graftdeck

### From the panel (upload)

Install an iOS runtime and SDK on the engine for iOS, or JDK 17, Android SDK Platform 35, and `backend.android.source_builds` for Android.

From `examples/HelloAgent`, zip the platform directory you want to run:

```bash
cd examples/HelloAgent
zip -r HelloAgent-ios.zip ios
zip -r HelloAgent-android.zip android -x '*/build/*' '*/.gradle/*' '*/.kotlin/*' '*/local.properties'
```

1. In Graftdeck, open **Devices > New device**, choose **iOS** or **Android**, select **Upload**, pick `HelloAgent-ios.zip` or `HelloAgent-android.zip`, and click **Open**.
2. Graftdeck builds, installs, and launches the app.
3. Open **Tests** on the device page to run `TapCounterTests` on iOS (scheme `HelloAgent`), or run the Maestro flow on Android via MCP:

```text
session_test {session: "SESSION_ID", flow: "flows/tap.yaml"}
```

   Running Maestro flows requires `backend.android.maestro` and `backend.android.source_builds` on the engine.
4. Try **Biometrics** on the device page (enroll, tap **Unlock**, then send **Match** or **No match**; on Android this requires Google's Android Emulator) and **Inspect** to copy element locators or export a test.

### From the command line (`graftdeck up -project`)

On the Graftdeck machine, run from the repository root:

**iOS**

```bash
graftdeck up -project "$PWD/examples/HelloAgent/ios"
graftdeck run SESSION_ID
```

**Android**

```bash
graftdeck up -backend android -project "$PWD/examples/HelloAgent/android"
graftdeck run SESSION_ID
```

Replace `SESSION_ID` with the ID printed by `graftdeck up`. Open that session under **Devices** to watch or interact with it, and run `graftdeck down SESSION_ID` when finished.

## Run the Appium tests


`appium/` contains two test clients that run against Graftdeck's WebDriver gateway: a Python script (`appium/test_hello.py`) covering both the tap counter and biometric unlock, and a minimal WebdriverIO 9 project (`appium/wdio/`) covering the tap counter.

Set the panel URL and a `developer` or `admin` token from **Agents > Connect an agent**:

```bash
export GRAFTDECK_URL="https://<panel>"
export GRAFTDECK_TOKEN="<token>"
```

By default both suites request `graftdeck:project` set to `HelloAgent/ios` or `HelloAgent/android` (copy or link `examples/HelloAgent` under Graftdeck's projects folder on the server). To supply the app another way, set one of:

- `GRAFTDECK_APP`: a Graftdeck upload ID for `HelloAgent-ios.zip` or `HelloAgent-android.zip`
- `GRAFTDECK_PROJECT`: a project folder name (or absolute path for an installation admin)
- `GRAFTDECK_SESSION`: an existing open Graftdeck session ID to attach to

Optionally set `GRAFTDECK_DEVICE` (for example `"iPhone 17 Pro"` or `"Phone"`) and `GRAFTDECK_PLATFORM_VERSION`.

### Python (`Appium-Python-Client` 5)

```bash
cd examples/HelloAgent/appium
python3 -m venv .venv
source .venv/bin/activate
pip install -r requirements.txt

python test_hello.py ios
python test_hello.py android
```

Fingerprints exist on Google's Android Emulator only. On Cuttlefish or a physical phone, set
`GRAFTDECK_SKIP_BIOMETRICS=1` to check the tap counter alone. Without a server project (Cuttlefish does not build
Android apps from source), upload the APK and pass its upload ID with `--app` or `GRAFTDECK_APP`.

### WebdriverIO 9

Requires Node.js 20 or newer:

```bash
cd examples/HelloAgent/appium/wdio
npm install

npm run test:ios
npm run test:android
```
