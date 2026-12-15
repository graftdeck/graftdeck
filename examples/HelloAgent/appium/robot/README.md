# HelloAgent with Robot Framework

Use Python 3.9–3.13 and install `requirements.txt` with `python -m pip install -r requirements.txt`. Set `GRAFTDECK_URL` and `GRAFTDECK_TOKEN`. The helper passes `https://graftdeck:<token>@<panel>/wd/hub` to AppiumLibrary's `Open Application` without putting the URL in Robot's keyword arguments. Use the same optional app, project, session and device variables as the [Java demo](../java/README.md).

Run `python -m robot --outputdir results --include ios hello.robot`. Use `--include android` for Android, or omit the include flag to run both. Success prints the watch URL, `Tapped 3 times` and `Unlocked`, and saves XML and PNG under `results/<platform>/`; teardown quits the driver. Use `GRAFTDECK_IOS_BIOMETRIC=touchId` for Touch ID and `GRAFTDECK_SKIP_BIOMETRICS=1` on Android engines without fingerprint simulation. The Android emulator enrollment sets PIN `1111`.
