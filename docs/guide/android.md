# Android

Graftdeck supports two virtual Android engines—**Google's Android Emulator** and **Android Cuttlefish**—plus an experimental mode for physical Android phones. An installation runs one Android engine at a time.

## Where Android is installed

The Android engine, Android SDK, system images, virtual devices, and `adb` always go on the **engine machine**:

- **Your own PC (Windows)**: inside the `Graftdeck` WSL2 distro. Run only one Graftdeck installation with Android per Windows PC, because all WSL2 distros share one network and would compete for the same ADB ports.
- **Your own PC (Linux)**: on that Linux machine.
- **A Linux server**: on the server, not on the computer whose browser shows the panel.

Both virtual Android engines require read/write access to `/dev/kvm` on the engine machine (enable virtualization in BIOS/UEFI; on Windows 11, enable WSL2 nested virtualization).

## Google's Android Emulator vs Cuttlefish

| | Google's Android Emulator | Android Cuttlefish |
| --- | --- | --- |
| System | Pixel profiles with a choice of SDK system images, including Android 16 with Google Play by default | One pure AOSP image without Google apps or Play Store |
| Licence | Requires accepting Google's Android SDK License Agreement | Uses AOSP images from `ci.android.com` (Google Terms of Service apply) |
| Memory per device | About 3.1–3.5 GB RAM | 4 GB RAM and 2 vCPUs by default (configurable) |
| Device reset | Starts from clean user data on every launch | Snapshot reset by default (restores in about 13–16 s on the test PC) |
| Ready-pool open time | Under 1 s (`0.19 s` measured on the test PC; `31–37 s` cold) | Under 1 s (`0.27 s` measured on the test PC; `39–46 s` cold) |

For physical USB or Wi-Fi phones attached to the engine host (experimental), see [INSTALL.md](../INSTALL.md#physical-android-phones-experimental).

## The licence question

Graftdeck **never** accepts the Android SDK License Agreement for you.

### Interactive installation

From v0.9.0-rc.9, when you run `install.ps1` (Windows) or `install.sh` (Linux) interactively, the installer asks whether to install Android, then shows a short summary of Google's Android SDK License Agreement with a link to the full text (<https://developer.android.com/studio/terms>) and asks whether you accept it:

1. **Accept**: the installer installs Google's Android Emulator (Pixel devices with Google Play Store and the Android 16 system image) and sets it as the Android engine. It accepts only the licence these packages ask for, Google's Android SDK licence (`android-sdk-license`). If a configured image asks for another licence, such as a Google TV or XR image, the installer stops and names it so you can review and accept it yourself. (v0.9.0-rc.9's installer ran `sdkmanager --licenses`, which on a new SDK also accepted the other pending licences. Delete the files other than `android-sdk-license` in `~/Android/Sdk/licenses` if you did not mean to accept them.)
2. **Decline**: the installer installs Cuttlefish (pure AOSP, lighter, no Google apps) instead.

### Non-interactive installation

Pass the engine choice explicitly when running unattended:

- **Windows (`install.ps1`)**:
  - Google's Android Emulator: `-Android emulator -AcceptAndroidSdkLicense`
  - Cuttlefish: `-Android cuttlefish`
  - Skip Android: `-Android no`
- **Linux (`install.sh`)**:
  - Google's Android Emulator: `--android emulator --accept-android-sdk-license`
  - Cuttlefish: `--android cuttlefish`
  - Skip Android: `--android no`

An Emulator choice without the licence flag in a run that cannot ask stops and names the flag. The older `-Android yes` (`--android yes`) still works: it asks the licence question when it can, and selects Cuttlefish when it cannot.


On Linux, Cuttlefish also requires installing its system packages once as root (`sudo bash scripts/install-android.sh "$USER"`) and logging in again so your user gets the `kvm`, `cvdnetwork`, and `render` groups. On Windows, `install.ps1` runs that step inside the WSL2 distro itself.

### Android source builds (Gradle)

Prebuilt `.apk` uploads work with either engine. Building an Android Gradle project from source requires an Android SDK on the engine machine whose licences you accepted yourself (`sdkmanager --licenses`), with `backend.android.sdk_dir` pointing to it. See [INSTALL.md](../INSTALL.md#6b-android-cuttlefish).

## Switch Android engines later

You can switch between Google's Android Emulator and Cuttlefish at any time from the panel (installation admin required).

1. Close all open Android sessions.
2. Set the Android ready pool size (`backend.android.pool.size`) to `0` under **Engines** or **Settings**, then restart Graftdeck so existing pool spares are drained and no Android devices are still running.
3. Open **Engines > Android** (or **Engines > Add engine**) in the panel.
4. Select the Android engine you want (`emulator` or `cuttlefish`), review the host check results, and save the switch.
5. Restart Graftdeck from the panel to apply the change. (When switching to `emulator` or `cuttlefish`, **Engines** sets `pool.size` back to `1` if the memory estimate has room.)
6. Finish engine-specific setup if needed:
   - **Switched to Cuttlefish**: open **Platforms > Android · Cuttlefish** and select **Fetch or update** (or run `graftdeck android-image fetch` on the engine machine) to download the AOSP image (about 3 GB) and verify the `scrcpy` server.
   - **Switched to Google's Android Emulator**: open **Platforms > Android · Emulator** to verify the Android SDK, system image, and `scrcpy` server.

Nothing on the engine machine is deleted when you switch engines. If a session or a ready spare of the previous
engine is still up when Graftdeck starts with the new one (for example after rerunning the installer with another
`-Android` choice), Graftdeck stops those devices itself, and sessions still open on them close.

## Device models

Both engines provide four screen-size models by default. **New device** shows the device profile and display size beside
each model. It also shows the configured Android release on Cuttlefish.

| Model | Google's Android Emulator profile | Cuttlefish screen size |
| --- | --- | --- |
| `Phone` | `pixel_7` (`1080 × 2400`, 420 dpi) | Image default (`720 × 1348` on the tested AOSP image) |
| `Phone (Full HD)` | `pixel_7` (`1080 × 2400`, 420 dpi) | `1080 × 2400`, 420 dpi |
| `Foldable (open)` | `pixel_fold` (`2208 × 1840`, 420 dpi) | `2208 × 1840`, 420 dpi |
| `Tablet` | `pixel_tablet` (`1600 × 1000`, 240 dpi) | `1600 × 1000`, 240 dpi |

For manual SDK setup commands and advanced settings, see [Android Cuttlefish](../INSTALL.md#6b-android-cuttlefish) and [Android Emulator](../INSTALL.md#android-emulator-optional-engine) in `INSTALL.md`.

## Other Android versions

1. As an installation admin, go to **Platforms › Android · Emulator**. **Available Android images** lists SDK
   packages for Android 11 (API 30) and newer, with Google Play and Google APIs images first.
2. Choose **Install** and follow the job on the same page. Graftdeck installs only with command-line tools that show
   each licence and ask (22.0 and earlier). From 24.0, `sdkmanager` hands everything to Google's Android CLI, which
   accepts licences without asking; if the SDK only has those, rerun the installer to add 22.0 beside them. If a
   licence is required, review the
   [Android SDK License Agreement](https://developer.android.com/studio/terms). Accept it yourself by rerunning the
   installer or running `sdkmanager --licenses` against the same SDK on the engine host, then retry the job.
3. Open **New device**, choose **Android**, and pick a release from **Android version**. Images already installed in
   that SDK appear automatically. The configured `system_image` appears first when installed and is used by the ready
   pool. Devices on other images boot from scratch.
4. To free disk space, close any sessions using the image and choose **Remove** under **Installed Android images**.
   The configured default image is protected.

Use the first [Ask your agent](#ask-your-agent) prompt to do the same through MCP.

## Sound

The live screen of an Android device has a **Sound** button. It plays the device's sound in your browser, through the
same connection as the screen (scrcpy captures it on Android 11 and later). Watch-only links hear it too. Browsers start
sound only after a click, so it is off until you press it, and they decode it only on a page served over HTTPS or from
the machine itself. A device that cannot share its sound says so. To leave sound out entirely, set
`backend.android.scrcpy.audio` to `off`.

## Ask your agent

To install another Android version with an installation admin token:

```text
Use android_image_list to find an Android <version> Google Play image for Graftdeck's Emulator. If it is not installed, run android_image_install with its package and follow the job with job_get. If the job needs licence acceptance, send me its instructions so I can accept the licence on the engine host. Once the image is installed, tell me its Android version and package. Use the package as runtime if I ask you to open a device with session_open.
```

With an installation admin token connected to Graftdeck, paste this prompt to inspect your Android engine and check whether it is ready:

```text
Use the Graftdeck admin tools to check the Android engine configuration, run a fresh backend health check, and list the available Android models with `devices_models` (`{"backend": "android"}`). Report which Android engine is active (Emulator or Cuttlefish), whether KVM and the system image are ready, and any remaining setup steps. Never print tokens or passwords, and stop and ask me before accepting the Android SDK License Agreement or any other licence on my behalf.
```

To switch Android engines with an installation admin token:

```text
Help me switch the Graftdeck Android engine to "<emulator|cuttlefish>" using the Graftdeck admin tools. First check for any open Android sessions and whether the Android pool size is above 0; tell me before closing anything or setting the pool size to 0 and restarting. Then run the host check for the target engine, show me any missing prerequisites or licence steps, and wait for my confirmation before applying the switch and restarting Graftdeck. Never print tokens or passwords, and never accept the Android SDK License Agreement or any other licence without asking me first.
```
