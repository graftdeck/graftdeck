# HelloAndroid

This Kotlin and Views fixture lets you exercise typing and password fields in Graftdeck recorded tests. Enter a username and a nonempty password, then tap **Sign in** to see the welcome text. The app ID is `dev.graftdeck.hello`.

Set up JDK 17 and Android SDK Platform 35 on the Graftdeck engine. From the repository root, zip the example directory.

```bash
cd examples
zip -r HelloAndroid.zip HelloAndroid -x '*/build/*' '*/.gradle/*' '*/.kotlin/*' '*/local.properties'
```

In Graftdeck, open **Devices › New device**, choose **Android**, select **Upload**, choose `HelloAndroid.zip`, and click **Open**. Graftdeck builds, installs and launches the app.

Run the instrumented tests from the device's **Tests** panel. Both tests pass by default. To demonstrate a retry, arm `FlakyOnceTest.passesOnSecondRun` on the same device before running the tests.

```bash
adb -s DEVICE_SERIAL shell touch /data/local/tmp/graftdeck-flaky-once
```

Replace `DEVICE_SERIAL` with the serial shown by `adb devices`. Call the Graftdeck MCP tool `session_test` with the device's session ID and `retry_failed` set to `1`. The first invocation deletes the marker and fails deliberately. The retry passes and Graftdeck reports the test as flaky. Later runs pass until you arm it again.
