package dev.graftdeck.nfc

import java.io.ByteArrayOutputStream
import java.nio.charset.StandardCharsets
import java.util.Base64

internal sealed class NdefRecordSpec {
    data class Text(val text: String, val lang: String = "en") : NdefRecordSpec()

    data class Uri(val uri: String) : NdefRecordSpec()

    data class Mime(val mime: String, val data: ByteArray) : NdefRecordSpec() {
        override fun equals(other: Any?): Boolean =
            this === other || (other is Mime && mime == other.mime && data.contentEquals(other.data))

        override fun hashCode(): Int = 31 * mime.hashCode() + data.contentHashCode()
    }

    data class External(val type: String, val data: ByteArray) : NdefRecordSpec() {
        override fun equals(other: Any?): Boolean =
            this === other || (other is External && type == other.type && data.contentEquals(other.data))

        override fun hashCode(): Int = 31 * type.hashCode() + data.contentHashCode()
    }
}

internal data class NdefRawRecord(
    val tnf: Int,
    val type: ByteArray,
    val id: ByteArray,
    val payload: ByteArray,
)

internal object NdefCodec {
    const val TNF_EMPTY = 0x00
    const val TNF_WELL_KNOWN = 0x01
    const val TNF_MIME_MEDIA = 0x02
    const val TNF_ABSOLUTE_URI = 0x03
    const val TNF_EXTERNAL_TYPE = 0x04
    const val TNF_UNKNOWN = 0x05
    const val TNF_UNCHANGED = 0x06

    private const val FLAG_MB = 0x80
    private const val FLAG_ME = 0x40
    private const val FLAG_CF = 0x20
    private const val FLAG_SR = 0x10
    private const val FLAG_IL = 0x08

    private val RTD_TEXT = byteArrayOf('T'.code.toByte())
    private val RTD_URI = byteArrayOf('U'.code.toByte())
    private val EMPTY_BYTES = ByteArray(0)

    private val URI_PREFIXES = arrayOf(
        "",
        "http://www.",
        "https://www.",
        "http://",
        "https://",
        "tel:",
        "mailto:",
        "ftp://anonymous:anonymous@",
        "ftp://ftp.",
        "ftps://",
        "sftp://",
        "smb://",
        "nfs://",
        "ftp://",
        "dav://",
        "news:",
        "telnet://",
        "imap:",
        "rtsp://",
        "urn:",
        "pop:",
        "sip:",
        "sips:",
        "tftp:",
        "btspp://",
        "btl2cap://",
        "btgoep://",
        "tcpobex://",
        "irdaobex://",
        "file://",
        "urn:epc:id:",
        "urn:epc:tag:",
        "urn:epc:pat:",
        "urn:epc:raw:",
        "urn:epc:",
        "urn:nfc:",
    )

    fun toRawRecord(spec: NdefRecordSpec): NdefRawRecord = when (spec) {
        is NdefRecordSpec.Text -> {
            val langBytes = spec.lang.toByteArray(StandardCharsets.US_ASCII)
            val textBytes = spec.text.toByteArray(StandardCharsets.UTF_8)
            val payload = ByteArray(1 + langBytes.size + textBytes.size)
            payload[0] = (langBytes.size and 0x3F).toByte()
            langBytes.copyInto(payload, destinationOffset = 1)
            textBytes.copyInto(payload, destinationOffset = 1 + langBytes.size)
            NdefRawRecord(TNF_WELL_KNOWN, RTD_TEXT, EMPTY_BYTES, payload)
        }
        is NdefRecordSpec.Uri -> {
            var bestCode = 0
            var bestLen = 0
            for (i in 1 until URI_PREFIXES.size) {
                val prefix = URI_PREFIXES[i]
                if (spec.uri.startsWith(prefix) && prefix.length > bestLen) {
                    bestCode = i
                    bestLen = prefix.length
                }
            }
            val rest = spec.uri.substring(bestLen).toByteArray(StandardCharsets.UTF_8)
            val payload = ByteArray(1 + rest.size)
            payload[0] = bestCode.toByte()
            rest.copyInto(payload, destinationOffset = 1)
            NdefRawRecord(TNF_WELL_KNOWN, RTD_URI, EMPTY_BYTES, payload)
        }
        is NdefRecordSpec.Mime -> NdefRawRecord(
            TNF_MIME_MEDIA,
            spec.mime.toByteArray(StandardCharsets.US_ASCII),
            EMPTY_BYTES,
            spec.data.copyOf(),
        )
        is NdefRecordSpec.External -> NdefRawRecord(
            TNF_EXTERNAL_TYPE,
            spec.type.toByteArray(StandardCharsets.US_ASCII),
            EMPTY_BYTES,
            spec.data.copyOf(),
        )
    }

    fun encode(records: List<NdefRecordSpec>): ByteArray {
        if (records.isEmpty()) return EMPTY_BYTES
        return encodeRaw(records.map(::toRawRecord))
    }

    fun encodeRaw(records: List<NdefRawRecord>): ByteArray {
        if (records.isEmpty()) return EMPTY_BYTES
        val out = ByteArrayOutputStream()
        for (i in records.indices) {
            val rec = records[i]
            require(rec.type.size <= 255) { "NDEF type exceeds 255 bytes" }
            require(rec.id.size <= 255) { "NDEF id exceeds 255 bytes" }
            val mb = if (i == 0) FLAG_MB else 0
            val me = if (i == records.lastIndex) FLAG_ME else 0
            val sr = if (rec.payload.size <= 255) FLAG_SR else 0
            val il = if (rec.id.isNotEmpty()) FLAG_IL else 0
            out.write(mb or me or sr or il or (rec.tnf and 0x07))
            out.write(rec.type.size)
            if (sr != 0) {
                out.write(rec.payload.size)
            } else {
                val len = rec.payload.size
                out.write((len ushr 24) and 0xFF)
                out.write((len ushr 16) and 0xFF)
                out.write((len ushr 8) and 0xFF)
                out.write(len and 0xFF)
            }
            if (il != 0) {
                out.write(rec.id.size)
            }
            out.write(rec.type)
            out.write(rec.id)
            out.write(rec.payload)
        }
        return out.toByteArray()
    }

    fun decodeRaw(bytes: ByteArray): List<NdefRawRecord> {
        if (bytes.isEmpty()) return emptyList()
        val result = ArrayList<NdefRawRecord>()
        var pos = 0
        var inChunk = false
        var chunkTnf = 0
        var chunkType = EMPTY_BYTES
        var chunkId = EMPTY_BYTES
        var chunkPayload: ByteArrayOutputStream? = null

        while (pos < bytes.size) {
            val header = bytes[pos++].toInt() and 0xFF
            val mb = (header and FLAG_MB) != 0
            val me = (header and FLAG_ME) != 0
            val cf = (header and FLAG_CF) != 0
            val sr = (header and FLAG_SR) != 0
            val il = (header and FLAG_IL) != 0
            val tnf = header and 0x07

            val isFirstRecord = result.isEmpty() && !inChunk
            if (isFirstRecord && !mb) {
                throw IllegalArgumentException("First NDEF record missing MB flag")
            }
            if (!isFirstRecord && mb) {
                throw IllegalArgumentException("Unexpected MB flag after first NDEF record")
            }
            if (inChunk && tnf != TNF_UNCHANGED) {
                throw IllegalArgumentException("Continuation chunk must use TNF_UNCHANGED")
            }
            if (!inChunk && tnf == TNF_UNCHANGED) {
                throw IllegalArgumentException("Unexpected TNF_UNCHANGED outside chunked record")
            }

            if (pos >= bytes.size) throw IllegalArgumentException("Truncated NDEF type length")
            val typeLen = bytes[pos++].toInt() and 0xFF

            val payloadLen: Int = if (sr) {
                if (pos >= bytes.size) throw IllegalArgumentException("Truncated NDEF short payload length")
                bytes[pos++].toInt() and 0xFF
            } else {
                if (pos + 4 > bytes.size) throw IllegalArgumentException("Truncated NDEF payload length")
                val len = ((bytes[pos].toInt() and 0xFF) shl 24) or
                    ((bytes[pos + 1].toInt() and 0xFF) shl 16) or
                    ((bytes[pos + 2].toInt() and 0xFF) shl 8) or
                    (bytes[pos + 3].toInt() and 0xFF)
                pos += 4
                if (len < 0) throw IllegalArgumentException("NDEF payload length exceeds Int.MAX_VALUE")
                len
            }

            val idLen: Int = if (il) {
                if (pos >= bytes.size) throw IllegalArgumentException("Truncated NDEF ID length")
                bytes[pos++].toInt() and 0xFF
            } else {
                0
            }

            if (inChunk && (typeLen != 0 || idLen != 0)) {
                throw IllegalArgumentException("Continuation chunk must not carry type or id")
            }
            val remaining = bytes.size - pos
            if (typeLen.toLong() + idLen.toLong() + payloadLen.toLong() > remaining.toLong()) {
                throw IllegalArgumentException("Truncated NDEF record body")
            }

            val type = bytes.copyOfRange(pos, pos + typeLen)
            pos += typeLen
            val id = bytes.copyOfRange(pos, pos + idLen)
            pos += idLen
            val payload = bytes.copyOfRange(pos, pos + payloadLen)
            pos += payloadLen

            if (cf) {
                if (me) throw IllegalArgumentException("NDEF record cannot set both CF and ME")
                if (!inChunk) {
                    inChunk = true
                    chunkTnf = tnf
                    chunkType = type
                    chunkId = id
                    chunkPayload = ByteArrayOutputStream().apply { write(payload) }
                } else {
                    chunkPayload!!.write(payload)
                }
            } else if (inChunk) {
                chunkPayload!!.write(payload)
                result.add(NdefRawRecord(chunkTnf, chunkType, chunkId, chunkPayload.toByteArray()))
                inChunk = false
                chunkPayload = null
            } else {
                result.add(NdefRawRecord(tnf, type, id, payload))
            }

            if (me) {
                if (pos != bytes.size) {
                    throw IllegalArgumentException("Trailing bytes after ME NDEF record")
                }
                return result
            }
        }
        throw IllegalArgumentException("NDEF message missing ME flag")
    }

    fun decode(bytes: ByteArray): List<NdefRecordSpec> {
        val raw = decodeRaw(bytes)
        val out = ArrayList<NdefRecordSpec>(raw.size)
        for (rec in raw) {
            val spec = rawToSpecOrNull(rec)
                ?: if (rec.tnf == TNF_EMPTY) continue
                else throw IllegalArgumentException("Unsupported NDEF record TNF=${rec.tnf}")
            out.add(spec)
        }
        return out
    }

    fun decodeToEventMaps(bytes: ByteArray): List<Map<String, Any>> {
        if (bytes.isEmpty()) return emptyList()
        val raw = try {
            decodeRaw(bytes)
        } catch (_: IllegalArgumentException) {
            return emptyList()
        }
        val out = ArrayList<Map<String, Any>>(raw.size)
        for (rec in raw) {
            if (rec.tnf == TNF_EMPTY) continue
            val spec = rawToSpecOrNull(rec)
            if (spec != null) {
                out.add(specToEventMap(spec))
            } else {
                out.add(
                    linkedMapOf(
                        "kind" to "unknown",
                        "tnf" to rec.tnf,
                        "type" to String(rec.type, StandardCharsets.US_ASCII),
                        "data_base64" to Base64.getEncoder().encodeToString(rec.payload),
                    ),
                )
            }
        }
        return out
    }

    fun specToEventMap(spec: NdefRecordSpec): Map<String, Any> = when (spec) {
        is NdefRecordSpec.Text -> linkedMapOf(
            "kind" to "text",
            "text" to spec.text,
            "lang" to spec.lang,
        )
        is NdefRecordSpec.Uri -> linkedMapOf(
            "kind" to "uri",
            "uri" to spec.uri,
        )
        is NdefRecordSpec.Mime -> linkedMapOf(
            "kind" to "mime",
            "mime" to spec.mime,
            "data_base64" to Base64.getEncoder().encodeToString(spec.data),
        )
        is NdefRecordSpec.External -> linkedMapOf(
            "kind" to "external",
            "type" to spec.type,
            "data_base64" to Base64.getEncoder().encodeToString(spec.data),
        )
    }

    private fun rawToSpecOrNull(rec: NdefRawRecord): NdefRecordSpec? = when (rec.tnf) {
        TNF_WELL_KNOWN -> when {
            rec.type.contentEquals(RTD_TEXT) -> decodeTextPayload(rec.payload)
            rec.type.contentEquals(RTD_URI) -> decodeUriPayload(rec.payload)
            else -> null
        }
        TNF_MIME_MEDIA -> NdefRecordSpec.Mime(
            String(rec.type, StandardCharsets.US_ASCII),
            rec.payload.copyOf(),
        )
        TNF_ABSOLUTE_URI -> NdefRecordSpec.Uri(String(rec.type, StandardCharsets.UTF_8))
        TNF_EXTERNAL_TYPE -> NdefRecordSpec.External(
            String(rec.type, StandardCharsets.US_ASCII),
            rec.payload.copyOf(),
        )
        else -> null
    }

    private fun decodeTextPayload(payload: ByteArray): NdefRecordSpec.Text {
        if (payload.isEmpty()) throw IllegalArgumentException("Empty RTD_TEXT payload")
        val status = payload[0].toInt() and 0xFF
        val langLen = status and 0x3F
        if (1 + langLen > payload.size) {
            throw IllegalArgumentException("RTD_TEXT language length exceeds payload")
        }
        val lang = String(payload, 1, langLen, StandardCharsets.US_ASCII)
        val charset = if ((status and 0x80) == 0) StandardCharsets.UTF_8 else StandardCharsets.UTF_16
        val text = String(payload, 1 + langLen, payload.size - 1 - langLen, charset)
        return NdefRecordSpec.Text(text, lang)
    }

    private fun decodeUriPayload(payload: ByteArray): NdefRecordSpec.Uri {
        if (payload.isEmpty()) throw IllegalArgumentException("Empty RTD_URI payload")
        val code = payload[0].toInt() and 0xFF
        if (code >= URI_PREFIXES.size) {
            throw IllegalArgumentException("Unknown RTD_URI prefix code: $code")
        }
        val suffix = String(payload, 1, payload.size - 1, StandardCharsets.UTF_8)
        return NdefRecordSpec.Uri(URI_PREFIXES[code] + suffix)
    }
}
