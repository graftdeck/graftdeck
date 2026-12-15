# HelloNFC (Android)

Sample Android app (`dev.graftdeck.hellonfc`, minSdk 28, targetSdk 35) exercising all three Graftdeck Android NFC paths without physical NFC hardware.

## What each path covers

| Path | Platform | App change | What it covers |
| --- | --- | --- | --- |
| Helper APK (`tools/nfc-helper`) | Google Android Emulator | None | Cold/warm intent delivery (`NDEF_DISCOVERED`, `TECH_DISCOVERED`, `TAG_DISCOVERED`), manifest filter resolution, `EXTRA_TAG`, `EXTRA_ID`, `EXTRA_NDEF_MESSAGES`, `Ndef.getCachedNdefMessage()`. Live `connect()` fails because the Emulator has no NFC service. |
| `graftdeck-nfc` library (`sdk/android/graftdeck-nfc`) | Android Emulator & real/Cuttlefish devices | 5 lines in reader mode | Full reader-mode tag I/O: `readNdef()`, `writeNdef(message)`, and Type 4 ISO-DEP `transceive(bytes)` (`SELECT D2760000850101`, `SELECT E103`/`E104`, `READ BINARY`, `UPDATE BINARY`), plus remove events (`TagLostException`). |
| Cuttlefish HCE (`HelloHceService`) | Cuttlefish (Android 15+, Casimir) | None beyond standard `HostApduService` | Reader-to-app APDU exchange via `device_nfc_apdu`. Registered AID `F04744444E4643`: answers `SELECT` with `9000` and `PING` (`80010000`) with `PONG` + `9000` (`504F4E479000`). |
| Cuttlefish RF peer (radio) | Cuttlefish (Android 15+, Casimir) | None | Real Android `NfcAdapter` intent dispatch, foreground dispatch, and reader-mode Type 4 tag read/write over Casimir's virtual RF radio. |

## With Graftdeck

Open an Android session, install HelloNFC (built below) and start it, then from the panel's **NFC** menu, an agent or
a test:

- `device_nfc_apdu {session, apdus: ["00A4040007F04744444E4643", "80010000"]}` on Cuttlefish answers
  `["9000", "504F4E479000"]`, and the app shows the last APDU.
- `device_nfc_tag {session, action: "present", tag: {"ndef": [{"kind": "text", "text": "hello", "lang": "en"}]}}`
  shows the tag's action, UID and records in the app (Cuttlefish: read over the radio; Emulator: as an NFC intent).
- Tap **Reader mode**, then **Write NDEF**, and present a writable tag: `device_nfc_tag {action: "status"}` lists the
  app's write, decoded.

See [NFC in the automation guide](../../docs/guide/automation.md#nfc-android).

## Adopt `graftdeck-nfc` in five lines

Include `sdk/android/graftdeck-nfc` in `settings.gradle.kts` (`includeBuild(".../sdk/android/graftdeck-nfc")`) and depend on `dev.graftdeck:graftdeck-nfc:0.1.0`, then replace direct `NfcAdapter.enableReaderMode` calls:

```kotlin
GraftdeckNfc.enableReaderMode(this, GraftdeckNfc.DEFAULT_READER_FLAGS) { tag ->
    val msg = tag.readNdef()
    tag.writeNdef(NdefMessage(arrayOf(NdefRecord.createTextRecord("en", "ok"))))
    tag.close()
}
// In onPause(): GraftdeckNfc.disableReaderMode(this)
```

**Inert in release builds:** When the host app is not debuggable (`ApplicationInfo.FLAG_DEBUGGABLE` is unset), `GraftdeckNfc` is a pure pass-through to Android's `NfcAdapter` / `Ndef` / `IsoDep`. No broadcast receiver is registered, no simulated tag state is allocated, and nothing is written to logcat.

## Build and run

Requires JDK 17+, Android SDK Platform 35, and Android SDK Build-Tools (34.0.0+).

```bash
# Build the helper APK with SDK build-tools only (no Gradle):
tools/nfc-helper/build.sh --sdk "$ANDROID_SDK_ROOT"

# Run the library's JVM unit tests:
(cd sdk/android/graftdeck-nfc && ./gradlew --max-workers=2 testDebugUnitTest)

# Build HelloNFC:
(cd examples/HelloNFC/android && ./gradlew --max-workers=2 :app:assembleDebug)
```

Verify intent delivery on an Android Emulator (or a Graftdeck ADB tunnel):

```bash
examples/HelloNFC/spike.sh <adb-serial>
```

Present a tag manually with the contract's base64url Tag JSON (delivers both the resolved NFC intent and the `dev.graftdeck.nfc.TAG` library broadcast):

```bash
TAG_B64=$(printf '{"id":"demo-1","uid":"04A1B2C3D4E5F6","ndef":[{"kind":"text","text":"hello","lang":"en"},{"kind":"uri","uri":"https://graftdeck.dev/nfc"}]}' | base64 | tr '+/' '-_' | tr -d '=\n')
adb -s "$SERIAL" shell "am start -W -n dev.graftdeck.nfchelper/.Present --es target dev.graftdeck.hellonfc --es tag $TAG_B64"
adb -s "$SERIAL" logcat -d -v raw -s GraftdeckNFC:I
```

To drive reader mode directly via the library broadcast without launching the helper activity, tap **Reader mode: OFF** (or launch with `--ez reader_mode true`) and run:

```bash
adb -s "$SERIAL" shell "am broadcast -p dev.graftdeck.hellonfc -a dev.graftdeck.nfc.TAG --es tag $TAG_B64"
```

## UI resource IDs for agents

Every visible field uses the prefix `dev.graftdeck.hellonfc:id/`:

| Resource ID | Contents |
| --- | --- |
| `status` | Current mode (`Intent mode`, `Reader mode active ...`) or last event outcome |
| `action` | NFC intent action (`android.nfc.action.*_DISCOVERED`) or `reader_mode` |
| `uid` | Uppercase hex tag UID |
| `tech` | Newline-separated Android technology class names |
| `ndef` | Cached / intent NDEF records |
| `read_result` | Live `Ndef.getNdefMessage()` result (intent path) or `tag.readNdef()` result (reader mode) |
| `last_apdu` | Last APDU handled by `HelloHceService` (`<CMD_HEX> -> <RESP_HEX>`) |
| `writes` | History of NDEF writes executed through `tag.writeNdef(...)` |

Controls: `toggle_reader_mode` switches between Intent mode and Reader mode; `write_tag` writes a sample text record to the active reader-mode tag (or arms writing on the next discovered tag).
