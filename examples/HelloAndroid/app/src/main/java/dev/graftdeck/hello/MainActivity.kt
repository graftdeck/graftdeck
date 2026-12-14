package dev.graftdeck.hello

import android.app.Activity
import android.os.Bundle
import android.view.View
import android.widget.Button
import android.widget.EditText
import android.widget.TextView

class MainActivity : Activity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_main)

        val username = findViewById<EditText>(R.id.username)
        val password = findViewById<EditText>(R.id.password)
        val welcome = findViewById<TextView>(R.id.welcome)

        findViewById<Button>(R.id.signin).setOnClickListener {
            // The fixture only needs a nonempty password to exercise submission.
            if (password.text.isEmpty()) {
                welcome.visibility = View.GONE
                return@setOnClickListener
            }

            welcome.text = getString(R.string.welcome_message, username.text.toString())
            welcome.visibility = View.VISIBLE
        }
    }
}
