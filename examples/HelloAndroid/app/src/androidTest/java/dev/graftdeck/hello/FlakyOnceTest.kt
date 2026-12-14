package dev.graftdeck.hello

import android.os.ParcelFileDescriptor
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import org.junit.Assert.fail
import org.junit.Test
import org.junit.runner.RunWith

@RunWith(AndroidJUnit4::class)
class FlakyOnceTest {
    @Test
    fun passesOnSecondRun() {
        // Arm with adb shell touch /data/local/tmp/graftdeck-flaky-once before running.
        // Use UiAutomation because the app's UID cannot remove an adb shell marker.
        if (isArmed()) {
            shell("rm $MARKER_DIRECTORY/$MARKER_NAME")
            check(!isArmed()) { "Could not remove $MARKER_DIRECTORY/$MARKER_NAME" }
            fail("Retry fixture armed. Removed $MARKER_DIRECTORY/$MARKER_NAME so the next run can pass.")
        }
    }

    private fun isArmed(): Boolean {
        val entries = shell("ls -a1 $MARKER_DIRECTORY")
        check("." in entries) { "Could not list $MARKER_DIRECTORY as the shell user" }
        return MARKER_NAME in entries
    }

    private fun shell(command: String): List<String> {
        val automation = InstrumentationRegistry.getInstrumentation().uiAutomation
        return ParcelFileDescriptor.AutoCloseInputStream(automation.executeShellCommand(command))
            .bufferedReader().use { it.readLines() }
    }

    private companion object {
        const val MARKER_DIRECTORY = "/data/local/tmp"
        const val MARKER_NAME = "graftdeck-flaky-once"
    }
}
