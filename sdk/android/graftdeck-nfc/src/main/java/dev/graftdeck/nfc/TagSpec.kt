package dev.graftdeck.nfc

import java.nio.charset.StandardCharsets
import java.security.SecureRandom
import java.util.Base64
import java.util.Locale
import java.util.UUID

internal data class TagSpec(
    val id: String,
    val uid: ByteArray,
    val techNames: List<String>,
    val ndef: List<NdefRecordSpec>,
    val writable: Boolean,
    val maxSize: Int,
    val expiresAtMs: Long? = null,
) {
    override fun equals(other: Any?): Boolean =
        this === other || (
            other is TagSpec &&
                id == other.id &&
                uid.contentEquals(other.uid) &&
                techNames == other.techNames &&
                ndef == other.ndef &&
                writable == other.writable &&
                maxSize == other.maxSize &&
                expiresAtMs == other.expiresAtMs
            )

    override fun hashCode(): Int {
        var result = id.hashCode()
        result = 31 * result + uid.contentHashCode()
        result = 31 * result + techNames.hashCode()
        result = 31 * result + ndef.hashCode()
        result = 31 * result + writable.hashCode()
        result = 31 * result + maxSize
        result = 31 * result + (expiresAtMs?.hashCode() ?: 0)
        return result
    }

    companion object {
        const val MAX_RECORDS = 16
        const val MAX_TOTAL_PAYLOAD = 8192
        const val MAX_URI_BYTES = 2048
        const val MAX_LANG_CHARS = 8
        const val MIN_MAX_SIZE = 64
        const val MAX_MAX_SIZE = 32767
        const val DEFAULT_MAX_SIZE = 2048

        private const val WRITE_CHUNK_BYTES = 1536
        private const val WRITE_LOG_BYTES = 3000
        private const val MAX_WIRE_SIZE = MAX_TOTAL_PAYLOAD + MAX_RECORDS * (7 + 2 * 255)

        private val RANDOM = SecureRandom()
        private val HEX = "0123456789ABCDEF".toCharArray()
        private val SUPPORTED_TECHS = setOf(
            "NfcA",
            "NfcB",
            "IsoDep",
            "NfcF",
            "NfcV",
            "Ndef",
            "NdefFormatable",
            "MifareClassic",
            "MifareUltralight",
            "NfcBarcode",
        )
        private val DEFAULT_TECHS = listOf(
            "android.nfc.tech.NfcA",
            "android.nfc.tech.IsoDep",
            "android.nfc.tech.Ndef",
        )

        fun extractIdBestEffort(base64Url: String?): String {
            if (base64Url.isNullOrBlank()) return ""
            return try {
                val raw = Base64.getUrlDecoder().decode(base64Url.trim())
                val obj = MiniJson.parseObject(String(raw, StandardCharsets.UTF_8))
                obj["id"] as? String ?: ""
            } catch (_: Exception) {
                ""
            }
        }

        fun parseBase64Url(base64Url: String): TagSpec {
            val trimmed = base64Url.trim()
            if (trimmed.isEmpty()) throw IllegalArgumentException("Empty tag payload")
            val jsonBytes = try {
                Base64.getUrlDecoder().decode(trimmed)
            } catch (e: IllegalArgumentException) {
                throw IllegalArgumentException("Invalid base64url tag: ${e.message}", e)
            }
            return parseJson(String(jsonBytes, StandardCharsets.UTF_8))
        }

        fun parseJson(json: String): TagSpec {
            val obj = MiniJson.parseObject(json)

            val id = optionalString(obj, "id", "")
            val uid = if (obj["uid"] == null) {
                randomNxpUid()
            } else {
                parseUid(requireString(obj, "uid"))
            }
            val techNames = parseTechs(obj)
            val writable = optionalBoolean(obj, "writable", true)
            val maxSize = optionalInt(obj, "max_size", DEFAULT_MAX_SIZE)
            if (maxSize !in MIN_MAX_SIZE..MAX_MAX_SIZE) {
                throw IllegalArgumentException("max_size must be in $MIN_MAX_SIZE..$MAX_MAX_SIZE")
            }
            val ndef = parseNdef(obj, maxSize)

            val expiresAtMs = obj["expires_at_ms"]?.let {
                require(it is Long && it > 0) { "expires_at_ms must be a positive epoch millisecond integer" }
                it
            }

            return TagSpec(id, uid, techNames, ndef, writable, maxSize, expiresAtMs)
        }

        fun eventLibrary(id: String, packageName: String): String = MiniJson.stringify(
            linkedMapOf(
                "id" to id,
                "event" to "library",
                "package" to packageName,
            ),
        )

        fun eventWrite(id: String, rawNdefBytes: ByteArray): String = MiniJson.stringify(
            linkedMapOf(
                "id" to id,
                "event" to "write",
                "ndef" to NdefCodec.decodeToEventMaps(rawNdefBytes),
                "bytes" to rawNdefBytes.size,
            ),
        )

        fun writeEvents(id: String, raw: ByteArray): List<String> {
            if (raw.size > MAX_WIRE_SIZE) {
                return listOf(eventError(id, "Written NDEF exceeds the supported size"))
            }
            val records = try {
                NdefCodec.decodeRaw(raw)
            } catch (e: IllegalArgumentException) {
                return listOf(eventError(id, e.message))
            }
            if (records.size > MAX_RECORDS || records.sumOf { it.payload.size } > MAX_TOTAL_PAYLOAD) {
                return listOf(eventError(id, "Written NDEF exceeds the record or 8192-byte payload limit"))
            }
            val single = eventWrite(id, raw)
            if (single.toByteArray(StandardCharsets.UTF_8).size <= WRITE_LOG_BYTES) return listOf(single)

            val writeId = UUID.randomUUID().toString()
            val total = (raw.size + WRITE_CHUNK_BYTES - 1) / WRITE_CHUNK_BYTES
            return List(total) { index ->
                val start = index * WRITE_CHUNK_BYTES
                val end = minOf(start + WRITE_CHUNK_BYTES, raw.size)
                MiniJson.stringify(
                    linkedMapOf(
                        "id" to id,
                        "event" to "write_chunk",
                        "write_id" to writeId,
                        "index" to index,
                        "total" to total,
                        "data" to Base64.getEncoder().encodeToString(raw.copyOfRange(start, end)),
                    ),
                )
            }
        }

        fun eventTransceive(id: String, command: ByteArray, response: ByteArray): String = MiniJson.stringify(
            linkedMapOf(
                "id" to id,
                "event" to "transceive",
                "command" to toHex(command),
                "response" to toHex(response),
            ),
        )

        fun eventError(id: String, error: String?): String {
            val oneLine = (error ?: "unknown error").replace('\r', ' ').replace('\n', ' ').trim()
                .ifEmpty { "unknown error" }
            return MiniJson.stringify(
                linkedMapOf(
                    "id" to id,
                    "event" to "error",
                    "error" to oneLine,
                ),
            )
        }

        fun toHex(bytes: ByteArray): String {
            val chars = CharArray(bytes.size * 2)
            for (i in bytes.indices) {
                val v = bytes[i].toInt() and 0xFF
                chars[i * 2] = HEX[v ushr 4]
                chars[i * 2 + 1] = HEX[v and 0x0F]
            }
            return String(chars)
        }

        private fun parseTechs(obj: Map<String, Any?>): List<String> {
            val raw = obj["tech"] ?: return DEFAULT_TECHS
            val list = raw as? List<*> ?: throw IllegalArgumentException("tech must be an array")
            if (list.isEmpty()) throw IllegalArgumentException("tech must not be empty")
            val seen = LinkedHashSet<String>()
            for (i in list.indices) {
                val entry = list[i] as? String
                    ?: throw IllegalArgumentException("tech[$i] must be a string")
                val shortName = entry.removePrefix("android.nfc.tech.")
                if (shortName !in SUPPORTED_TECHS) {
                    throw IllegalArgumentException("Unsupported tech: $entry")
                }
                val fullName = "android.nfc.tech.$shortName"
                if (!seen.add(fullName)) {
                    throw IllegalArgumentException("Duplicate tech: $entry")
                }
            }
            return seen.toList()
        }

        private fun parseNdef(obj: Map<String, Any?>, maxSize: Int): List<NdefRecordSpec> {
            val raw = obj["ndef"] ?: return emptyList()
            val list = raw as? List<*> ?: throw IllegalArgumentException("ndef must be an array")
            if (list.size > MAX_RECORDS) {
                throw IllegalArgumentException("ndef has more than $MAX_RECORDS records")
            }
            val out = ArrayList<NdefRecordSpec>(list.size)
            var totalPayload = 0
            for (i in list.indices) {
                @Suppress("UNCHECKED_CAST")
                val rec = list[i] as? Map<String, Any?>
                    ?: throw IllegalArgumentException("ndef[$i] must be an object")
                val parsed = parseRecord(rec, i)
                totalPayload += NdefCodec.toRawRecord(parsed).payload.size
                if (totalPayload > MAX_TOTAL_PAYLOAD) {
                    throw IllegalArgumentException("Total ndef payload exceeds $MAX_TOTAL_PAYLOAD bytes")
                }
                out.add(parsed)
            }
            val encodedSize = NdefCodec.encode(out).size
            if (encodedSize > maxSize - 2) {
                throw IllegalArgumentException(
                    "Encoded ndef ($encodedSize bytes) exceeds max_size - 2 (${maxSize - 2})",
                )
            }
            return out
        }

        private fun parseRecord(rec: Map<String, Any?>, index: Int): NdefRecordSpec =
            when (val kind = requireString(rec, "kind")) {
                "text" -> {
                    val text = requireString(rec, "text")
                    val lang = optionalString(rec, "lang", "en")
                    validateLang(lang)
                    NdefRecordSpec.Text(text, lang)
                }
                "uri" -> {
                    val uri = requireString(rec, "uri")
                    if (uri.isEmpty()) throw IllegalArgumentException("ndef[$index].uri must not be empty")
                    if (uri.toByteArray(StandardCharsets.UTF_8).size > MAX_URI_BYTES) {
                        throw IllegalArgumentException("ndef[$index].uri exceeds $MAX_URI_BYTES bytes")
                    }
                    NdefRecordSpec.Uri(uri)
                }
                "mime" -> {
                    val mime = requireString(rec, "mime").trim().lowercase(Locale.US)
                    validateMime(mime, index)
                    val data = decodeBase64(requireString(rec, "data_base64"), index)
                    NdefRecordSpec.Mime(mime, data)
                }
                "external" -> {
                    val type = requireString(rec, "type").trim().lowercase(Locale.US)
                    validateExternalType(type, index)
                    val data = decodeBase64(requireString(rec, "data_base64"), index)
                    NdefRecordSpec.External(type, data)
                }
                else -> throw IllegalArgumentException("ndef[$index] unsupported kind: $kind")
            }

        private fun validateLang(lang: String) {
            if (lang.isEmpty() || lang.length > MAX_LANG_CHARS) {
                throw IllegalArgumentException("lang must be 1..$MAX_LANG_CHARS chars")
            }
            var subtagStart = 0
            for (i in 0..lang.length) {
                val c = if (i == lang.length) '-' else lang[i]
                if (c == '-') {
                    if (i == subtagStart) throw IllegalArgumentException("Invalid IANA lang tag: $lang")
                    subtagStart = i + 1
                } else if (subtagStart == 0) {
                    if (c !in 'A'..'Z' && c !in 'a'..'z') {
                        throw IllegalArgumentException("Invalid IANA lang tag: $lang")
                    }
                } else {
                    if (c !in 'A'..'Z' && c !in 'a'..'z' && c !in '0'..'9') {
                        throw IllegalArgumentException("Invalid IANA lang tag: $lang")
                    }
                }
            }
        }

        private fun validateMime(mime: String, index: Int) {
            val slash = mime.indexOf('/')
            if (mime.isEmpty() || mime.length > 255 || slash <= 0 || slash == mime.lastIndex) {
                throw IllegalArgumentException("ndef[$index].mime is invalid")
            }
            if (mime.any { it.code <= 0x20 || it.code >= 0x7F }) {
                throw IllegalArgumentException("ndef[$index].mime must be ASCII")
            }
        }

        private fun validateExternalType(type: String, index: Int) {
            val colon = type.indexOf(':')
            if (type.isEmpty() || type.length > 255 || colon <= 0 || colon == type.lastIndex) {
                throw IllegalArgumentException("ndef[$index].type must be domain:type")
            }
            if (type.any { it.code <= 0x20 || it.code >= 0x7F }) {
                throw IllegalArgumentException("ndef[$index].type must be ASCII")
            }
        }

        private fun decodeBase64(value: String, index: Int): ByteArray = try {
            Base64.getDecoder().decode(value.trim())
        } catch (e: IllegalArgumentException) {
            throw IllegalArgumentException("ndef[$index].data_base64 is invalid", e)
        }

        private fun randomNxpUid(): ByteArray = ByteArray(7).also {
            RANDOM.nextBytes(it)
            it[0] = 0x04
        }

        private fun parseUid(hex: String): ByteArray {
            if (hex.length != 8 && hex.length != 14 && hex.length != 20) {
                throw IllegalArgumentException("uid must be 4, 7 or 10 hex bytes")
            }
            val out = ByteArray(hex.length / 2)
            for (i in out.indices) {
                val hi = Character.digit(hex[i * 2], 16)
                val lo = Character.digit(hex[i * 2 + 1], 16)
                if (hi < 0 || lo < 0) {
                    throw IllegalArgumentException("uid contains non-hex characters")
                }
                out[i] = ((hi shl 4) or lo).toByte()
            }
            return out
        }

        private fun requireString(obj: Map<String, Any?>, key: String): String =
            obj[key] as? String ?: throw IllegalArgumentException("$key must be a string")

        private fun optionalString(obj: Map<String, Any?>, key: String, fallback: String): String {
            val value = obj[key] ?: return fallback
            return value as? String ?: throw IllegalArgumentException("$key must be a string")
        }

        private fun optionalBoolean(obj: Map<String, Any?>, key: String, fallback: Boolean): Boolean {
            val value = obj[key] ?: return fallback
            return value as? Boolean ?: throw IllegalArgumentException("$key must be a boolean")
        }

        private fun optionalInt(obj: Map<String, Any?>, key: String, fallback: Int): Int {
            val value = obj[key] ?: return fallback
            val num = value as? Long ?: throw IllegalArgumentException("$key must be an integer")
            if (num < Int.MIN_VALUE || num > Int.MAX_VALUE) {
                throw IllegalArgumentException("$key out of range")
            }
            return num.toInt()
        }
    }
}
