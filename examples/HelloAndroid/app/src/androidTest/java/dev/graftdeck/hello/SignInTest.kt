package dev.graftdeck.hello

import android.view.View
import android.widget.Button
import android.widget.EditText
import android.widget.TextView
import androidx.test.core.app.ActivityScenario
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith

@RunWith(AndroidJUnit4::class)
class SignInTest {
    @Test
    fun showsWelcomeAfterEnteringAPassword() {
        ActivityScenario.launch(MainActivity::class.java).use { scenario ->
            // Direct view calls on the main thread keep this test independent of input injection.
            scenario.onActivity { activity ->
                val username = activity.findViewById<EditText>(R.id.username)
                val password = activity.findViewById<EditText>(R.id.password)
                val signIn = activity.findViewById<Button>(R.id.signin)
                val welcome = activity.findViewById<TextView>(R.id.welcome)

                username.setText("Ada")
                signIn.performClick()
                assertEquals(View.GONE, welcome.visibility)

                password.setText("fixture-password")
                signIn.performClick()
                assertEquals(View.VISIBLE, welcome.visibility)
                assertEquals("Welcome, Ada", welcome.text.toString())
            }
        }
    }
}
