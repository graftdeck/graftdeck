# HelloDetox on Android

Checked on the Windows test PC (15 Dec 2026) with Node 22.24, JDK 17, React Native 0.81.6 and Detox 20.50.1 on
Google's Android Emulator (API 35) through `graftdeck adb`: `shows Tapped 3 times after three taps` passed. The
network security config marks each cleartext domain `includeSubdomains="false"`; without it the release build's lint
stops the build ("Missing includeSubdomains attribute").

Use Node 22 (22.11 or newer), JDK 17, Android SDK Platform and Build Tools 36, NDK 27.1.12297006, and ADB. Run `npm install` here for React Native 0.81.6, React 19.1.4, Detox 20.50.1 and Jest 29.7.0. The bundle uses Hermes and the Android release test build uses debug signing. [React Native 0.81 template](https://github.com/react-native-community/template/tree/0.81-stable/template) · [Detox 20.50.1](https://github.com/wix/Detox/releases/tag/20.50.1)

From WSL on Windows, run the SDK, ADB and tunnel in the same environment. With `GRAFTDECK_TOKEN` set, start `graftdeck adb SESSION_ID -url https://<panel>` and run `adb connect 127.0.0.1:PORT` with the address it prints. Use Google's Android Emulator for the first run.

Run `bash run.sh 127.0.0.1:PORT`. It builds the app and instrumentation APKs for the attached device, then runs one Jest test. Success shows `shows Tapped 3 times after three taps` and one passing test. Detox uses `adb reverse` to connect instrumentation to its local server. [Detox attached Android configuration](https://wix.github.io/Detox/docs/config/devices/)
