package dev.graftdeck.nfc

import java.io.IOException

internal data class TransceiveResult(
    val response: ByteArray,
    val committedNdefBytes: ByteArray? = null,
)

internal class Type4TagEngine(private val spec: TagSpec) {
    private enum class SelectedFile {
        NONE,
        CC,
        NDEF,
    }

    private val lock = Any()
    private val ccFile: ByteArray = buildCapabilityContainer(spec.maxSize, spec.writable)
    private val ndefFile: ByteArray = ByteArray(spec.maxSize)

    private var appSelected = false
    private var selectedFile = SelectedFile.NONE

    init {
        val initialNdef = NdefCodec.encode(spec.ndef)
        require(initialNdef.size <= spec.maxSize - 2) {
            "Initial NDEF (${initialNdef.size} bytes) exceeds max_size - 2 (${spec.maxSize - 2})"
        }
        storeNdefLocked(initialNdef)
    }

    @Throws(IOException::class)
    fun readNdefBytes(): ByteArray = synchronized(lock) {
        val nlen = readNlenLocked()
        if (nlen == 0) return@synchronized ByteArray(0)
        if (2 + nlen > ndefFile.size) {
            throw IOException("Corrupt NLEN ($nlen) exceeds file capacity (${ndefFile.size})")
        }
        ndefFile.copyOfRange(2, 2 + nlen)
    }

    @Throws(IOException::class)
    fun writeNdefBytes(raw: ByteArray) = synchronized(lock) {
        if (!spec.writable) {
            throw IOException("Tag is read-only")
        }
        val maxPayload = spec.maxSize - 2
        if (raw.size > maxPayload) {
            throw IOException("NDEF message (${raw.size} bytes) exceeds tag capacity ($maxPayload bytes)")
        }
        storeNdefLocked(raw)
    }

    fun transceive(apdu: ByteArray): TransceiveResult = synchronized(lock) {
        if (apdu.size < 4) return@synchronized TransceiveResult(SW_WRONG_LENGTH)
        val cla = apdu[0].toInt() and 0xFF
        val ins = apdu[1].toInt() and 0xFF
        val p1 = apdu[2].toInt() and 0xFF
        val p2 = apdu[3].toInt() and 0xFF

        if (cla != 0x00) return@synchronized TransceiveResult(SW_INS_NOT_SUPPORTED)

        return@synchronized when (ins) {
            INS_SELECT -> handleSelectLocked(p1, p2, apdu)
            INS_READ_BINARY -> handleReadBinaryLocked(p1, p2, apdu)
            INS_UPDATE_BINARY -> handleUpdateBinaryLocked(p1, p2, apdu)
            else -> TransceiveResult(SW_INS_NOT_SUPPORTED)
        }
    }

    private fun handleSelectLocked(p1: Int, p2: Int, apdu: ByteArray): TransceiveResult {
        if (p1 == 0x04 && p2 == 0x00) {
            val data = extractCommandData(apdu) ?: return TransceiveResult(SW_WRONG_LENGTH)
            return if (data.contentEquals(NDEF_APP_AID)) {
                appSelected = true
                selectedFile = SelectedFile.NONE
                TransceiveResult(SW_OK)
            } else {
                appSelected = false
                selectedFile = SelectedFile.NONE
                TransceiveResult(SW_FILE_NOT_FOUND)
            }
        }
        if (p1 == 0x00 && (p2 == 0x0C || p2 == 0x00)) {
            if (!appSelected) return TransceiveResult(SW_FILE_NOT_FOUND)
            val data = extractCommandData(apdu) ?: return TransceiveResult(SW_WRONG_LENGTH)
            if (data.size != 2) return TransceiveResult(SW_WRONG_LENGTH)
            val fid = ((data[0].toInt() and 0xFF) shl 8) or (data[1].toInt() and 0xFF)
            return when (fid) {
                FID_CC -> {
                    selectedFile = SelectedFile.CC
                    TransceiveResult(SW_OK)
                }
                FID_NDEF -> {
                    selectedFile = SelectedFile.NDEF
                    TransceiveResult(SW_OK)
                }
                else -> {
                    selectedFile = SelectedFile.NONE
                    TransceiveResult(SW_FILE_NOT_FOUND)
                }
            }
        }
        return TransceiveResult(SW_WRONG_P1_P2)
    }

    private fun handleReadBinaryLocked(p1: Int, p2: Int, apdu: ByteArray): TransceiveResult {
        if (!appSelected || selectedFile == SelectedFile.NONE) {
            return TransceiveResult(SW_COMMAND_NOT_ALLOWED)
        }
        if ((p1 and 0x80) != 0) return TransceiveResult(SW_WRONG_P1_P2)
        val offset = (p1 shl 8) or p2

        val le: Int = when {
            apdu.size == 5 -> {
                val b = apdu[4].toInt() and 0xFF
                if (b == 0) 256 else b
            }
            apdu.size == 7 && apdu[4].toInt() == 0 -> {
                val ext = ((apdu[5].toInt() and 0xFF) shl 8) or (apdu[6].toInt() and 0xFF)
                if (ext == 0) 65536 else ext
            }
            else -> return TransceiveResult(SW_WRONG_LENGTH)
        }

        val file = when (selectedFile) {
            SelectedFile.CC -> ccFile
            SelectedFile.NDEF -> ndefFile
            SelectedFile.NONE -> return TransceiveResult(SW_COMMAND_NOT_ALLOWED)
        }

        if (offset >= file.size) return TransceiveResult(SW_OFFSET_OUT_OF_RANGE)
        if (offset + le > file.size) return TransceiveResult(SW_WRONG_LENGTH)

        val response = ByteArray(le + 2)
        file.copyInto(response, destinationOffset = 0, startIndex = offset, endIndex = offset + le)
        response[le] = 0x90.toByte()
        response[le + 1] = 0x00
        return TransceiveResult(response)
    }

    private fun handleUpdateBinaryLocked(p1: Int, p2: Int, apdu: ByteArray): TransceiveResult {
        if (!appSelected || selectedFile == SelectedFile.NONE) {
            return TransceiveResult(SW_COMMAND_NOT_ALLOWED)
        }
        if (selectedFile == SelectedFile.CC || !spec.writable) {
            return TransceiveResult(SW_SECURITY_NOT_SATISFIED)
        }
        if ((p1 and 0x80) != 0) return TransceiveResult(SW_WRONG_P1_P2)
        val offset = (p1 shl 8) or p2

        val data = extractUpdateData(apdu) ?: return TransceiveResult(SW_WRONG_LENGTH)
        if (offset >= ndefFile.size) return TransceiveResult(SW_OFFSET_OUT_OF_RANGE)
        if (offset + data.size > ndefFile.size) return TransceiveResult(SW_WRONG_LENGTH)

        // Validate prospective NLEN before mutating the NDEF file.
        val touchesNlen = offset < 2 && data.isNotEmpty()
        if (touchesNlen) {
            val b0 = if (offset == 0) data[0].toInt() and 0xFF else ndefFile[0].toInt() and 0xFF
            val b1 = when {
                offset == 0 && data.size >= 2 -> data[1].toInt() and 0xFF
                offset == 1 -> data[0].toInt() and 0xFF
                else -> ndefFile[1].toInt() and 0xFF
            }
            val prospectiveNlen = (b0 shl 8) or b1
            if (prospectiveNlen > spec.maxSize - 2) {
                return TransceiveResult(SW_WRONG_LENGTH)
            }
        }

        data.copyInto(ndefFile, destinationOffset = offset)

        // Standard Type 4 writes finalize by updating NLEN at offset 0..1 to a non-zero length.
        val committed = if (touchesNlen && (offset + data.size) >= 2) {
            val nlen = readNlenLocked()
            if (nlen > 0) ndefFile.copyOfRange(2, 2 + nlen) else null
        } else {
            null
        }
        return TransceiveResult(SW_OK, committed)
    }

    private fun storeNdefLocked(raw: ByteArray) {
        ndefFile.fill(0)
        ndefFile[0] = ((raw.size ushr 8) and 0xFF).toByte()
        ndefFile[1] = (raw.size and 0xFF).toByte()
        raw.copyInto(ndefFile, destinationOffset = 2)
    }

    private fun readNlenLocked(): Int =
        ((ndefFile[0].toInt() and 0xFF) shl 8) or (ndefFile[1].toInt() and 0xFF)

    private fun extractCommandData(apdu: ByteArray): ByteArray? {
        if (apdu.size < 5) return null
        val lc = apdu[4].toInt() and 0xFF
        val hasOptionalLe = apdu.size == 5 + lc + 1
        if (apdu.size != 5 + lc && !hasOptionalLe) return null
        return apdu.copyOfRange(5, 5 + lc)
    }

    private fun extractUpdateData(apdu: ByteArray): ByteArray? {
        if (apdu.size < 5) return null
        val b4 = apdu[4].toInt() and 0xFF
        if (b4 != 0) {
            if (apdu.size != 5 + b4) return null
            return apdu.copyOfRange(5, 5 + b4)
        }
        if (apdu.size == 5) return ByteArray(0)
        if (apdu.size < 7) return null
        val extLc = ((apdu[5].toInt() and 0xFF) shl 8) or (apdu[6].toInt() and 0xFF)
        if (apdu.size != 7 + extLc) return null
        return apdu.copyOfRange(7, 7 + extLc)
    }

    companion object {
        private const val INS_SELECT = 0xA4
        private const val INS_READ_BINARY = 0xB0
        private const val INS_UPDATE_BINARY = 0xD6

        private const val FID_CC = 0xE103
        private const val FID_NDEF = 0xE104

        private val NDEF_APP_AID = byteArrayOf(
            0xD2.toByte(), 0x76, 0x00, 0x00, 0x85.toByte(), 0x01, 0x01,
        )

        val SW_OK = byteArrayOf(0x90.toByte(), 0x00)
        val SW_WRONG_LENGTH = byteArrayOf(0x67, 0x00)
        val SW_SECURITY_NOT_SATISFIED = byteArrayOf(0x69, 0x82.toByte())
        val SW_COMMAND_NOT_ALLOWED = byteArrayOf(0x69, 0x86.toByte())
        val SW_FILE_NOT_FOUND = byteArrayOf(0x6A, 0x82.toByte())
        val SW_WRONG_P1_P2 = byteArrayOf(0x6A, 0x86.toByte())
        val SW_OFFSET_OUT_OF_RANGE = byteArrayOf(0x6B, 0x00)
        val SW_INS_NOT_SUPPORTED = byteArrayOf(0x6D, 0x00)

        private fun buildCapabilityContainer(maxSize: Int, writable: Boolean): ByteArray = byteArrayOf(
            0x00, 0x0F, // CCLEN = 15
            0x20, // Mapping version 2.0
            0x00, 0xFF.toByte(), // MLe = 255
            0x00, 0xFF.toByte(), // MLc = 255
            0x04, 0x06, // NDEF File Control TLV (Tag=0x04, Len=0x06)
            0xE1.toByte(), 0x04, // NDEF File ID = E104
            ((maxSize ushr 8) and 0xFF).toByte(),
            (maxSize and 0xFF).toByte(),
            0x00, // Read access: free
            if (writable) 0x00 else 0xFF.toByte(), // Write access
        )
    }
}
