package dev.graftdeck.hellonfc

import android.app.Activity
import android.app.PendingIntent
import android.content.Intent
import android.nfc.NdefMessage
import android.nfc.NdefRecord
import android.nfc.NfcAdapter
import android.nfc.Tag
import android.nfc.tech.Ndef
import android.os.Build
import android.os.Bundle
import android.widget.Button
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import dev.graftdeck.nfc.GraftdeckNfc
import dev.graftdeck.nfc.NfcTagHandle
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicBoolean

class MainActivity : Activity() {
    private var adapter: NfcAdapter? = null
    private var readerModeEnabled = false
    private val writeOnNextTag = AtomicBoolean(false)
    private var writeCount = 0
    private val writeHistory = ArrayList<String>()

    @Volatile
    private var activeTag: NfcTagHandle? = null

    private val ioExecutor = Executors.newSingleThreadExecutor { runnable ->
        Thread(runnable, "hellonfc-io").apply { isDaemon = true }
    }

    private lateinit var toggleReaderButton: Button
    private lateinit var writeTagButton: Button
    private lateinit var statusView: TextView
    private lateinit var actionView: TextView
    private lateinit var uidView: TextView
    private lateinit var techView: TextView
    private lateinit var ndefView: TextView
    private lateinit var readResultView: TextView
    private lateinit var lastApduView: TextView
    private lateinit var writesView: TextView

    private val readerCallback = GraftdeckNfc.TagCallback { tag ->
        handleReaderTag(tag)
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        adapter = NfcAdapter.getDefaultAdapter(this)
        readerModeEnabled = intent.getBooleanExtra(EXTRA_READER_MODE, false)

        val root = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            val pad = dp(16)
            setPadding(pad, pad, pad, pad)
        }

        val controls = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, 0, 0, dp(12))
        }
        toggleReaderButton = Button(this).apply {
            id = R.id.toggle_reader_mode
            setOnClickListener { toggleReaderMode() }
        }
        writeTagButton = Button(this).apply {
            id = R.id.write_tag
            text = "Write NDEF"
            setOnClickListener { onWriteClicked() }
        }
        controls.addView(toggleReaderButton)
        controls.addView(writeTagButton)
        root.addView(controls)

        statusView = addField(root, R.id.status, "Status", "Ready")
        actionView = addField(root, R.id.action, "Action", "None")
        uidView = addField(root, R.id.uid, "UID", "None")
        techView = addField(root, R.id.tech, "Tech", "None")
        ndefView = addField(root, R.id.ndef, "NDEF", "None")
        readResultView = addField(root, R.id.read_result, "Read result", "None")
        lastApduView = addField(root, R.id.last_apdu, "Last APDU", HceState.lastApdu)
        writesView = addField(root, R.id.writes, "Writes", "None")

        setContentView(ScrollView(this).apply {
            fitsSystemWindows = true
            addView(root)
        })

        updateControls()
        if (isNfcIntent(intent)) {
            showIntent(intent, "onCreate")
        } else {
            setField(actionView, "Action", intent.action ?: "None")
        }
    }

    override fun onResume() {
        super.onResume()
        HceState.listener = { summary ->
            runOnUiThread { setField(lastApduView, "Last APDU", summary) }
        }
        setField(lastApduView, "Last APDU", HceState.lastApdu)
        applyNfcMode()
    }

    override fun onPause() {
        HceState.listener = null
        GraftdeckNfc.disableReaderMode(this)
        adapter?.disableForegroundDispatch(this)
        super.onPause()
    }

    override fun onDestroy() {
        closeActiveTag()
        ioExecutor.shutdownNow()
        super.onDestroy()
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        if (intent.hasExtra(EXTRA_READER_MODE)) {
            readerModeEnabled = intent.getBooleanExtra(EXTRA_READER_MODE, readerModeEnabled)
            updateControls()
            applyNfcMode()
        }
        if (isNfcIntent(intent)) {
            showIntent(intent, "onNewIntent")
        }
    }

    private fun toggleReaderMode() {
        readerModeEnabled = !readerModeEnabled
        if (!readerModeEnabled) {
            writeOnNextTag.set(false)
            closeActiveTag()
        }
        updateControls()
        applyNfcMode()
        if (!readerModeEnabled) {
            setField(statusView, "Status", "Intent mode")
        }
    }

    private fun applyNfcMode() {
        if (readerModeEnabled) {
            adapter?.disableForegroundDispatch(this)
            GraftdeckNfc.enableReaderMode(this, GraftdeckNfc.DEFAULT_READER_FLAGS, readerCallback)
            val available = GraftdeckNfc.isAvailable(this)
            setField(statusView, "Status", "Reader mode active (available=$available)")
        } else {
            GraftdeckNfc.disableReaderMode(this)
            adapter?.let {
                val delivery = Intent(this, MainActivity::class.java)
                    .addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP)
                val pendingFlags = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                    PendingIntent.FLAG_MUTABLE
                } else {
                    0
                }
                val pending = PendingIntent.getActivity(this, 0, delivery, pendingFlags)
                it.enableForegroundDispatch(this, pending, null, null)
            }
            if (!isNfcIntent(intent)) {
                setField(statusView, "Status", "Intent mode")
            }
        }
    }

    private fun updateControls() {
        toggleReaderButton.text = if (readerModeEnabled) "Reader mode: ON" else "Reader mode: OFF"
        writeTagButton.text = if (writeOnNextTag.get()) "Write NDEF (armed)" else "Write NDEF"
    }

    private fun onWriteClicked() {
        val current = activeTag
        if (!readerModeEnabled) {
            readerModeEnabled = true
            writeOnNextTag.set(true)
            updateControls()
            applyNfcMode()
            setField(statusView, "Status", "Reader mode active; write armed for next tag")
            return
        }
        if (current == null) {
            writeOnNextTag.set(true)
            updateControls()
            setField(statusView, "Status", "Write armed for next tag")
            return
        }
        ioExecutor.execute { writeSampleToTag(current) }
    }

    private fun handleReaderTag(tag: NfcTagHandle) {
        val previous = activeTag
        activeTag = tag
        if (previous != null && previous !== tag) {
            runCatching { previous.close() }
        }

        val uidHex = formatHex(tag.uid)
        val techText = tag.techList.joinToString("\n").ifEmpty { "None" }
        val cachedText = tag.cachedNdef?.let(::describeMessage) ?: "None"
        var statusText = "Tag discovered via reader mode"

        val readText = try {
            tag.readNdef()?.let(::describeMessage) ?: "Empty"
        } catch (e: Exception) {
            "${e.javaClass.name}: ${e.message}"
        }

        var postWriteRead = readText
        if (writeOnNextTag.getAndSet(false)) {
            val outcome = performWrite(tag)
            statusText = outcome.status
            if (outcome.readAfterWrite != null) {
                postWriteRead = outcome.readAfterWrite
            }
        }
        val writesSnapshot = snapshotWrites()

        runOnUiThread {
            updateControls()
            setField(statusView, "Status", statusText)
            setField(actionView, "Action", "reader_mode")
            setField(uidView, "UID", uidHex)
            setField(techView, "Tech", techText)
            setField(ndefView, "NDEF", cachedText)
            setField(readResultView, "Read result", postWriteRead)
            setField(writesView, "Writes", writesSnapshot)
        }
    }

    private fun writeSampleToTag(tag: NfcTagHandle) {
        val outcome = performWrite(tag)
        val writesSnapshot = snapshotWrites()
        runOnUiThread {
            updateControls()
            setField(statusView, "Status", outcome.status)
            if (outcome.readAfterWrite != null) {
                setField(readResultView, "Read result", outcome.readAfterWrite)
            }
            setField(writesView, "Writes", writesSnapshot)
        }
    }

    private data class WriteOutcome(val status: String, val readAfterWrite: String?)

    private fun performWrite(tag: NfcTagHandle): WriteOutcome {
        val nextNumber = synchronized(writeHistory) { writeCount + 1 }
        val payloadText = "HelloNFC write #$nextNumber"
        val message = NdefMessage(arrayOf(NdefRecord.createTextRecord("en", payloadText)))
        return try {
            tag.writeNdef(message)
            synchronized(writeHistory) {
                writeCount = nextNumber
                writeHistory.add("#$nextNumber: $payloadText")
            }
            val readBack = try {
                tag.readNdef()?.let(::describeMessage) ?: "Empty"
            } catch (e: Exception) {
                "${e.javaClass.name}: ${e.message}"
            }
            WriteOutcome("Wrote NDEF #$nextNumber", readBack)
        } catch (e: Exception) {
            WriteOutcome("Write failed: ${e.javaClass.simpleName}: ${e.message}", null)
        }
    }

    private fun snapshotWrites(): String = synchronized(writeHistory) {
        writeHistory.joinToString("\n").ifEmpty { "None" }
    }

    // Legacy getParcelableExtra / getParcelableArrayExtra work identically across API 28..35.
    @Suppress("DEPRECATION")
    private fun showIntent(intent: Intent, delivery: String) {
        val tag = intent.getParcelableExtra<Tag>(NfcAdapter.EXTRA_TAG)
        val intentMessages = intent.getParcelableArrayExtra(NfcAdapter.EXTRA_NDEF_MESSAGES)
            ?.filterIsInstance<NdefMessage>().orEmpty()
        val uidBytes = tag?.id ?: intent.getByteArrayExtra(NfcAdapter.EXTRA_ID)
        val cachedNdef = tag?.let { Ndef.get(it)?.cachedNdefMessage }
        val ndefText = when {
            cachedNdef != null -> describeMessage(cachedNdef)
            intentMessages.isNotEmpty() -> intentMessages.joinToString("\n", transform = ::describeMessage)
            else -> "None"
        }

        setField(statusView, "Status", "Intent received ($delivery)")
        setField(actionView, "Action", intent.action ?: "None")
        setField(uidView, "UID", formatHex(uidBytes))
        setField(techView, "Tech", tag?.techList?.joinToString("\n") ?: "None")
        setField(ndefView, "NDEF", ndefText)
        setField(readResultView, "Read result", readLiveIntentNdef(tag))
    }

    private fun readLiveIntentNdef(tag: Tag?): String {
        if (tag == null) return "No tag"
        return try {
            val ndef = Ndef.get(tag) ?: return "Ndef.get(tag) returned null"
            ndef.ndefMessage?.let(::describeMessage) ?: "No message"
        } catch (e: Exception) {
            "${e.javaClass.name}: ${e.message}"
        }
    }

    private fun isNfcIntent(intent: Intent?): Boolean = when (intent?.action) {
        NfcAdapter.ACTION_NDEF_DISCOVERED,
        NfcAdapter.ACTION_TECH_DISCOVERED,
        NfcAdapter.ACTION_TAG_DISCOVERED,
        -> true
        else -> false
    }

    private fun closeActiveTag() {
        val current = activeTag
        activeTag = null
        if (current != null) {
            runCatching { current.close() }
        }
    }

    private fun addField(parent: LinearLayout, id: Int, label: String, value: String): TextView =
        TextView(this).apply {
            this.id = id
            text = "$label\n$value"
            setPadding(0, 0, 0, dp(8))
            parent.addView(this)
        }

    private fun setField(view: TextView, label: String, value: String) {
        view.text = "$label\n$value"
    }

    private fun dp(value: Int): Int = (value * resources.displayMetrics.density).toInt()

    private fun formatHex(bytes: ByteArray?): String =
        bytes?.takeIf { it.isNotEmpty() }?.joinToString("") { "%02X".format(it) } ?: "None"

    private fun describeMessage(message: NdefMessage): String =
        message.records.joinToString("\n") { record ->
            val type = record.type.toString(Charsets.US_ASCII).ifEmpty { "(empty type)" }
            "$type: ${describePayload(record)}"
        }

    private fun describePayload(record: NdefRecord): String {
        val payload = record.payload
        if (record.tnf == NdefRecord.TNF_WELL_KNOWN && record.type.contentEquals(NdefRecord.RTD_TEXT)) {
            if (payload.isEmpty()) return "(missing text status byte)"
            val status = payload[0].toInt() and 0xFF
            val langLen = status and 0x3F
            val textOffset = 1 + langLen
            if (textOffset > payload.size) return "(invalid text language length)"
            val lang = String(payload, 1, langLen, Charsets.US_ASCII)
            val charset = if ((status and 0x80) == 0) Charsets.UTF_8 else Charsets.UTF_16
            val text = String(payload, textOffset, payload.size - textOffset, charset)
            return if (lang.isEmpty()) text else "($lang) $text"
        }
        if (record.tnf == NdefRecord.TNF_WELL_KNOWN && record.type.contentEquals(NdefRecord.RTD_URI)) {
            return record.toUri()?.toString() ?: formatHex(payload)
        }
        return if (isPrintableUtf8(payload)) {
            payload.toString(Charsets.UTF_8)
        } else {
            formatHex(payload)
        }
    }

    private fun isPrintableUtf8(bytes: ByteArray): Boolean {
        if (bytes.isEmpty()) return true
        for (b in bytes) {
            val u = b.toInt() and 0xFF
            if (u < 0x20 && u != 0x09 && u != 0x0A && u != 0x0D) return false
        }
        return true
    }

    companion object {
        const val EXTRA_READER_MODE = "reader_mode"
    }
}
