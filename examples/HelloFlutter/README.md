# HelloFlutter on Android

A counter app with a Flutter `integration_test` and the same check written for Patrol, run on a Graftdeck Android
session over `graftdeck adb`. Checked on the Windows test PC (15 Dec 2026) with Flutter 3.50.3, JDK 17, patrol 4.0.1
with patrol_cli 4.0.1, on Google's Android Emulator (API 35): both passed through the tunnel.

1. Open an Android session, then, with `GRAFTDECK_TOKEN` set, start the tunnel and connect adb to it:
   `graftdeck adb SESSION_ID -url https://<panel> -listen 127.0.0.1:5612` and `adb connect 127.0.0.1:5612`.
   From WSL on Windows, run the Flutter SDK, the Android tools and the tunnel in the same environment.
2. `flutter pub get`, then `bash run.sh 127.0.0.1:5612`: Flutter builds and installs the app, taps the keyed button
   three times, checks `Tapped 3 times` and ends with `All tests passed!`.
3. For Patrol: `dart pub global activate patrol_cli 4.0.1` (the CLI must match the `patrol` version in pubspec.yaml;
   see Patrol's compatibility table), put `~/.pub-cache/bin` on PATH, then `bash run.sh 127.0.0.1:5612 patrol`: one
   successful test in Patrol's summary.

The app turns Impeller off (`io.flutter.embedding.android.EnableImpeller` in AndroidManifest.xml): with it, Flutter
draws through OpenGL ES, and on the test PC the Android Emulator's software renderer (lavapipe) then crashed the
emulator (qemu stopped with SIGILL) a few seconds into the test. Skia runs. Remove the line on a phone or a GPU
emulator.
