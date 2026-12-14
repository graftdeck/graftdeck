package dev.graftdeck.helloagent

import android.app.Activity
import android.graphics.Color
import android.hardware.biometrics.BiometricPrompt
import android.os.CancellationSignal
import android.os.Bundle
import android.util.Log
import android.widget.Button
import android.widget.TextView

class MainActivity : Activity() {
    private var taps = 0

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_main)

        val icon = findViewById<TextView>(R.id.icon)
        val status = findViewById<TextView>(R.id.status)
        findViewById<Button>(R.id.tap).setOnClickListener {
            taps += 1
            icon.text = "✅"
            status.text = resources.getQuantityString(R.plurals.tapped, taps, taps)
            status.setTextColor(Color.rgb(0x1E, 0x8E, 0x3E))
            Log.i("HelloAgent", "tapped $taps time(s)")
        }
        val lock = findViewById<TextView>(R.id.lock)
        findViewById<Button>(R.id.unlock).setOnClickListener {
            val prompt = BiometricPrompt.Builder(this)
                .setTitle("Unlock the demo")
                .setNegativeButton("Cancel", mainExecutor) { _, _ -> lock.text = "Cancelled" }
                .build()
            prompt.authenticate(CancellationSignal(), mainExecutor, object : BiometricPrompt.AuthenticationCallback() {
                override fun onAuthenticationSucceeded(result: BiometricPrompt.AuthenticationResult) { lock.text = "Unlocked" }
                override fun onAuthenticationFailed() { lock.text = "Not recognized" }
                override fun onAuthenticationError(code: Int, msg: CharSequence) { lock.text = "Error $code: $msg" }
            })
        }
    }
}
