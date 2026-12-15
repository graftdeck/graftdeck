package dev.graftdeck.hellonfc

import android.nfc.cardemulation.HostApduService
import android.os.Bundle

internal object HceState {
    @Volatile
    var lastApdu: String = "None"
        private set

    @Volatile
    var listener: ((String) -> Unit)? = null

    fun record(command: ByteArray, response: ByteArray) {
        val summary = "${toHex(command)} -> ${toHex(response)}"
        lastApdu = summary
        listener?.invoke(summary)
    }

    private fun toHex(bytes: ByteArray): String =
        bytes.joinToString("") { "%02X".format(it) }
}

class HelloHceService : HostApduService() {
    override fun processCommandApdu(commandApdu: ByteArray?, extras: Bundle?): ByteArray {
        val cmd = commandApdu ?: return SW_UNKNOWN_ERROR
        val response = when {
            isSelectAid(cmd, AID) -> SW_OK
            isSelectAnyAid(cmd) -> SW_FILE_NOT_FOUND
            isPing(cmd) -> PONG_OK
            else -> SW_INS_NOT_SUPPORTED
        }
        HceState.record(cmd, response)
        return response
    }

    override fun onDeactivated(reason: Int) {
        // Keep lastApdu visible on screen for inspection after deactivation.
    }

    private fun isSelectAnyAid(apdu: ByteArray): Boolean =
        apdu.size >= 5 &&
            apdu[0] == 0x00.toByte() &&
            apdu[1] == 0xA4.toByte() &&
            apdu[2] == 0x04.toByte() &&
            apdu[3] == 0x00.toByte()

    private fun isSelectAid(apdu: ByteArray, aid: ByteArray): Boolean {
        if (!isSelectAnyAid(apdu)) return false
        val lc = apdu[4].toInt() and 0xFF
        if (lc != aid.size) return false
        if (apdu.size != 5 + lc && apdu.size != 5 + lc + 1) return false
        for (i in aid.indices) {
            if (apdu[5 + i] != aid[i]) return false
        }
        return true
    }

    private fun isPing(apdu: ByteArray): Boolean =
        (apdu.size == 4 || (apdu.size == 5 && apdu[4] == 0x00.toByte())) &&
            apdu[0] == 0x80.toByte() &&
            apdu[1] == 0x01.toByte() &&
            apdu[2] == 0x00.toByte() &&
            apdu[3] == 0x00.toByte()

    companion object {
        private val AID = byteArrayOf(
            0xF0.toByte(), 0x47, 0x44, 0x44, 0x4E, 0x46, 0x43,
        )
        private val SW_OK = byteArrayOf(0x90.toByte(), 0x00)
        private val SW_FILE_NOT_FOUND = byteArrayOf(0x6A, 0x82.toByte())
        private val SW_INS_NOT_SUPPORTED = byteArrayOf(0x6D, 0x00)
        private val SW_UNKNOWN_ERROR = byteArrayOf(0x6F, 0x00)
        private val PONG_OK = "PONG".toByteArray(Charsets.US_ASCII) + SW_OK
    }
}
