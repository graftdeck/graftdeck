# graftdeck-nfc (Android)

Minimal Kotlin Android library (`dev.graftdeck.nfc`, minSdk 28, compileSdk 35, zero runtime dependencies) that provides one reader-mode interface over Android's `NfcAdapter`, `Ndef`, and `IsoDep` APIs so NFC tag I/O can be tested on Android Emulators without NFC hardware.

## What each NFC test path covers

| Path | Where it runs | What it covers |
| --- | --- | --- |
| Emulator intents (`tools/nfc-helper`) | Google Android Emulator | Manifest intent filters (`NDEF_DISCOVERED`, `TECH_DISCOVERED`, `TAG_DISCOVERED`), cold/warm launch, `EXTRA_TAG` / `EXTRA_ID` / `EXTRA_NDEF_MESSAGES`, `getCachedNdefMessage()`. No live tag I/O. |
| `graftdeck-nfc` library (this module) | Android Emulator (debuggable builds) + Cuttlefish / physical devices | Reader-mode callback (`NfcTagHandle`), live `readNdef()`, `writeNdef(message)`, and Type 4 ISO-DEP `transceive(bytes)` (`SELECT D2760000850101`, `SELECT E103`/`E104`, `READ BINARY`, `UPDATE BINARY`; unsupported commands return `6D00`), plus tag removal (`TagLostException`). |
| Cuttlefish HCE (`HostApduService`) | Cuttlefish (Android 15+, Casimir) | Full APDU exchange against an app's `HostApduService` with no library needed. |
| Cuttlefish RF peer (radio) | Cuttlefish (Android 15+, Casimir) | Real `NfcAdapter` intents and Type 4 tag I/O over Casimir's virtual RF radio with no library needed. |

## Adopt in five lines

1. Include the module in `settings.gradle.kts` and add the dependency in `app/build.gradle.kts`:

```kotlin
// settings.gradle.kts
includeBuild("path/to/sdk/android/graftdeck-nfc")

// app/build.gradle.kts
dependencies { implementation("dev.graftdeck:graftdeck-nfc:0.1.0") }
```

2. Use `GraftdeckNfc` in your Activity's reader mode:

```kotlin
GraftdeckNfc.enableReaderMode(this, GraftdeckNfc.DEFAULT_READER_FLAGS) { tag ->
    val current = tag.readNdef()
    tag.writeNdef(NdefMessage(arrayOf(NdefRecord.createTextRecord("en", "hello"))))
    tag.close()
}
// In onPause(): GraftdeckNfc.disableReaderMode(this)
```

`GraftdeckNfc.isAvailable(context)` returns `true` when hardware NFC is enabled or (in debuggable builds) while a reader-mode receiver is registered. Do not gate `enableReaderMode(...)` behind `isAvailable(...)` on an Emulator, because `enableReaderMode(...)` is what registers the debug receiver.

## Inert in release builds

Debug simulation is gated on the host app's `ApplicationInfo.FLAG_DEBUGGABLE` flag at runtime:

- **Release builds (`FLAG_DEBUGGABLE` unset):** `enableReaderMode`, `disableReaderMode`, and `isAvailable` pass straight through to `NfcAdapter` / `Ndef` / `IsoDep`. No `BroadcastReceiver` is registered, no simulated Type 4 tag engine runs, and nothing is logged to `GraftdeckNFC`.
- **Debuggable builds (`FLAG_DEBUGGABLE` set):** In addition to forwarding to `NfcAdapter` (so real phones and Cuttlefish RF still work), `enableReaderMode` registers an exported receiver for `dev.graftdeck.nfc.TAG` (extra `tag` = base64url Tag JSON) and `dev.graftdeck.nfc.REMOVE` (extra `id`), unregistered on `disableReaderMode`. Events (`library`, `write`, `transceive`, `error`) are logged as single-line JSON to `Log.i("GraftdeckNFC", ...)`.

## Unit tests

Pure JVM JUnit 4 tests (no Robolectric, no device) cover the Tag JSON parser and limits, NFC Forum NDEF encoding/decoding, and the Type 4 APDU state machine:

```bash
cd sdk/android/graftdeck-nfc
./gradlew --max-workers=2 testDebugUnitTest
```
