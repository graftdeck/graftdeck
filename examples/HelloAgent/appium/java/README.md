# HelloAgent with Appium Java Client

Use JDK 17, the included Gradle 8.11.1 wrapper, and a Graftdeck developer or admin token. Set `GRAFTDECK_URL` to the panel URL and `GRAFTDECK_TOKEN` to the token. The default engine project is `HelloAgent/<platform>`. You can set `GRAFTDECK_PROJECT`, `GRAFTDECK_APP` (upload ID), or `GRAFTDECK_SESSION` (open session), plus `GRAFTDECK_DEVICE` and `GRAFTDECK_PLATFORM_VERSION` if needed.

Run `./gradlew test -Pplatform=ios` or `.\gradlew.bat test -Pplatform=ios` on Windows. Use `-Pplatform=android` for Android. The test prints the watch URL, `Tapped 3 times`, and `Unlocked`, and saves XML and PNG under `build/artifacts/<platform>/` before quitting. Face ID is the default on iOS. Set `GRAFTDECK_IOS_BIOMETRIC=touchId` for a Touch ID simulator. Use Google's Android Emulator for fingerprint, or set `GRAFTDECK_SKIP_BIOMETRICS=1` on Cuttlefish or a physical phone. The Android emulator enrollment sets PIN `1111`.

Appium Java Client 9.5.0 supports `AppiumClientConfig.withFilter`. This demo uses it to set the Bearer header on every request, including session creation and quit, and pins Selenium 4.34.0. [AppiumClientConfig 9.5.0 API](https://javadoc.io/static/io.appium/java-client/9.5.0/io/appium/java_client/AppiumClientConfig.html) · [Selenium compatibility matrix](https://github.com/appium/java-client#compatibility-matrix)
