package dev.graftdeck.nfc

import android.nfc.FormatException
import android.nfc.NdefMessage
import android.nfc.Tag
import android.nfc.TagLostException
import android.nfc.tech.IsoDep
import android.nfc.tech.Ndef
import java.io.Closeable
import java.io.IOException

interface NfcTagHandle : Closeable {
    val uid: ByteArray
    val techList: List<String>
    val cachedNdef: NdefMessage?

    @Throws(IOException::class)
    fun readNdef(): NdefMessage?

    @Throws(IOException::class)
    fun writeNdef(message: NdefMessage)

    @Throws(IOException::class)
    fun transceive(bytes: ByteArray): ByteArray

    override fun close()
}

internal class RealNfcTagHandle(private val tag: Tag) : NfcTagHandle {
    private val lock = Any()
    private var closed = false
    private var ndef: Ndef? = null
    private var isoDep: IsoDep? = null

    override val uid: ByteArray
        get() = tag.id?.copyOf() ?: ByteArray(0)

    override val techList: List<String> = tag.techList?.toList() ?: emptyList()

    override val cachedNdef: NdefMessage? = Ndef.get(tag)?.cachedNdefMessage

    @Throws(IOException::class)
    override fun readNdef(): NdefMessage? = synchronized(lock) {
        ensureOpenLocked()
        val tech = connectNdefLocked()
        try {
            tech.ndefMessage
        } catch (e: FormatException) {
            throw IOException("Invalid NDEF message", e)
        }
    }

    @Throws(IOException::class)
    override fun writeNdef(message: NdefMessage) = synchronized(lock) {
        ensureOpenLocked()
        val tech = connectNdefLocked()
        if (!tech.isWritable) {
            throw IOException("Tag is read-only")
        }
        try {
            tech.writeNdefMessage(message)
        } catch (e: FormatException) {
            throw IOException("Invalid NDEF message", e)
        }
    }

    @Throws(IOException::class)
    override fun transceive(bytes: ByteArray): ByteArray = synchronized(lock) {
        ensureOpenLocked()
        val tech = connectIsoDepLocked()
        tech.transceive(bytes)
    }

    override fun close() = synchronized(lock) {
        closed = true
        closeNdefLocked()
        closeIsoDepLocked()
    }

    private fun ensureOpenLocked() {
        if (closed) throw IOException("Tag handle is closed")
    }

    private fun connectNdefLocked(): Ndef {
        closeIsoDepLocked()
        val tech = ndef ?: Ndef.get(tag) ?: throw IOException("Tag does not support NDEF")
        ndef = tech
        if (!tech.isConnected) {
            tech.connect()
        }
        return tech
    }

    private fun connectIsoDepLocked(): IsoDep {
        closeNdefLocked()
        val tech = isoDep ?: IsoDep.get(tag) ?: throw IOException("Tag does not support IsoDep")
        isoDep = tech
        if (!tech.isConnected) {
            tech.connect()
        }
        return tech
    }

    private fun closeNdefLocked() {
        ndef?.let {
            runCatching { if (it.isConnected) it.close() }
        }
        ndef = null
    }

    private fun closeIsoDepLocked() {
        isoDep?.let {
            runCatching { if (it.isConnected) it.close() }
        }
        isoDep = null
    }
}

internal class FakeNfcTagHandle(
    private val spec: TagSpec,
    private val engine: Type4TagEngine,
    private val clockMillis: () -> Long = System::currentTimeMillis,
    private val logEvent: (String) -> Unit,
) : NfcTagHandle {
    private val lock = Any()
    private var closed = false
    private var removed = false

    val id: String
        get() = spec.id

    override val uid: ByteArray
        get() = spec.uid.copyOf()

    override val techList: List<String> = spec.techNames

    override val cachedNdef: NdefMessage? = if (spec.ndef.isEmpty()) {
        null
    } else {
        NdefMessage(NdefCodec.encode(spec.ndef))
    }

    @Throws(IOException::class)
    override fun readNdef(): NdefMessage? = synchronized(lock) {
        ensureActiveLocked()
        if (TECH_NDEF !in techList) {
            throw IOException("Tag does not support NDEF")
        }
        val bytes = engine.readNdefBytes()
        if (bytes.isEmpty()) return@synchronized null
        try {
            NdefMessage(bytes)
        } catch (e: FormatException) {
            throw IOException("Invalid NDEF message", e)
        }
    }

    @Throws(IOException::class)
    override fun writeNdef(message: NdefMessage) = synchronized(lock) {
        ensureActiveLocked()
        if (TECH_NDEF !in techList) {
            throw IOException("Tag does not support NDEF")
        }
        val raw = message.toByteArray()
        engine.writeNdefBytes(raw)
        TagSpec.writeEvents(spec.id, raw).forEach(logEvent)
    }

    @Throws(IOException::class)
    override fun transceive(bytes: ByteArray): ByteArray = synchronized(lock) {
        ensureActiveLocked()
        if (TECH_ISO_DEP !in techList) {
            throw IOException("Tag does not support IsoDep")
        }
        val result = engine.transceive(bytes)
        logEvent(TagSpec.eventTransceive(spec.id, bytes, result.response))
        result.committedNdefBytes?.let { committed ->
            TagSpec.writeEvents(spec.id, committed).forEach(logEvent)
        }
        result.response
    }

    fun markRemoved() = synchronized(lock) {
        removed = true
    }

    override fun close() = synchronized(lock) {
        closed = true
    }

    private fun ensureActiveLocked() {
        if (removed) throw TagLostException("Tag removed")
        if (spec.expiresAtMs?.let { clockMillis() >= it } == true) throw IOException("Tag expired")
        if (closed) throw IOException("Tag handle is closed")
    }

    companion object {
        private const val TECH_NDEF = "android.nfc.tech.Ndef"
        private const val TECH_ISO_DEP = "android.nfc.tech.IsoDep"
    }
}
