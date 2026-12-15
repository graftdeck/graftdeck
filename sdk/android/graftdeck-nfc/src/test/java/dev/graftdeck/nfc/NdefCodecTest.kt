package dev.graftdeck.nfc

import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import java.nio.charset.StandardCharsets

class NdefCodecTest {
    @Test
    fun roundTripsAllFourRecordKindsInSingleMessage() {
        val records = listOf(
            NdefRecordSpec.Text("hello dünya", "tr"),
            NdefRecordSpec.Uri("https://graftdeck.dev/nfc"),
            NdefRecordSpec.Mime("application/json", """{"ok":true}""".toByteArray(StandardCharsets.UTF_8)),
            NdefRecordSpec.External("example.com:item", byteArrayOf(0x01, 0x02, 0xFF.toByte())),
        )

        val encoded = NdefCodec.encode(records)
        assertTrue(encoded.isNotEmpty())
        val decoded = NdefCodec.decode(encoded)
        assertEquals(records, decoded)
    }

    @Test
    fun encodesExactWireBytesForSingleTextAndUriRecords() {
        // Single short Text record: MB|ME|SR|TNF_WELL_KNOWN = 0xD1, typeLen=1, payloadLen=8, 'T', 0x02, "en", "hello"
        val textBytes = NdefCodec.encode(listOf(NdefRecordSpec.Text("hello", "en")))
        assertArrayEquals(
            byteArrayOf(
                0xD1.toByte(), 0x01, 0x08,
                'T'.code.toByte(),
                0x02, 'e'.code.toByte(), 'n'.code.toByte(),
                'h'.code.toByte(), 'e'.code.toByte(), 'l'.code.toByte(), 'l'.code.toByte(), 'o'.code.toByte(),
            ),
            textBytes,
        )

        // Single short URI record with https:// (prefix 0x04)
        val uriBytes = NdefCodec.encode(listOf(NdefRecordSpec.Uri("https://a.io")))
        assertArrayEquals(
            byteArrayOf(
                0xD1.toByte(), 0x01, 0x05,
                'U'.code.toByte(),
                0x04, 'a'.code.toByte(), '.'.code.toByte(), 'i'.code.toByte(), 'o'.code.toByte(),
            ),
            uriBytes,
        )
    }

    @Test
    fun compressesLongestMatchingUriPrefix() {
        val cases = listOf(
            "https://www.graftdeck.dev" to 0x02,
            "https://graftdeck.dev" to 0x04,
            "http://www.example.com" to 0x01,
            "http://example.com" to 0x03,
            "tel:+15551234" to 0x05,
            "mailto:dev@graftdeck.dev" to 0x06,
            "urn:nfc:ext:example.com:foo" to 0x23,
            "graftdeck://open/item" to 0x00,
        )
        for ((uri, expectedCode) in cases) {
            val raw = NdefCodec.toRawRecord(NdefRecordSpec.Uri(uri))
            assertEquals("prefix for $uri", expectedCode, raw.payload[0].toInt() and 0xFF)
            val roundTrip = NdefCodec.decode(NdefCodec.encode(listOf(NdefRecordSpec.Uri(uri))))
            assertEquals(listOf(NdefRecordSpec.Uri(uri)), roundTrip)
        }
    }

    @Test
    fun encodesAndDecodesLongRecordWithoutShortRecordFlag() {
        val longPayload = ByteArray(400) { (it and 0xFF).toByte() }
        val record = NdefRecordSpec.Mime("application/octet-stream", longPayload)
        val encoded = NdefCodec.encode(listOf(record))

        // Header: MB|ME|TNF_MIME_MEDIA = 0xC2 (SR=0)
        assertEquals(0xC2.toByte(), encoded[0])
        assertEquals(listOf(record), NdefCodec.decode(encoded))
    }

    @Test
    fun encodesAndDecodesEmptyMessage() {
        assertArrayEquals(ByteArray(0), NdefCodec.encode(emptyList()))
        assertTrue(NdefCodec.decode(ByteArray(0)).isEmpty())
    }

    @Test
    fun decodesUtf16TextAndChunkedRecords() {
        // UTF-16BE text "Hi" with lang "en" (status = 0x80 | 2 = 0x82)
        val utf16Body = "Hi".toByteArray(StandardCharsets.UTF_16BE)
        val payload = byteArrayOf(0x82.toByte(), 'e'.code.toByte(), 'n'.code.toByte()) + utf16Body
        val raw = NdefCodec.encodeRaw(listOf(NdefRawRecord(NdefCodec.TNF_WELL_KNOWN, byteArrayOf('T'.code.toByte()), ByteArray(0), payload)))
        assertEquals(listOf(NdefRecordSpec.Text("Hi", "en")), NdefCodec.decode(raw))

        // Chunked MIME record: first chunk (MB|CF|SR|TNF_MIME=0xB2) + final chunk (ME|SR|TNF_UNCHANGED=0x56)
        val mime = "text/plain".toByteArray(StandardCharsets.US_ASCII)
        val chunked = byteArrayOf(0xB2.toByte(), mime.size.toByte(), 3) +
            mime + "hel".toByteArray(StandardCharsets.UTF_8) +
            byteArrayOf(0x56, 0, 2) +
            "lo".toByteArray(StandardCharsets.UTF_8)
        assertEquals(
            listOf(NdefRecordSpec.Mime("text/plain", "hello".toByteArray(StandardCharsets.UTF_8))),
            NdefCodec.decode(chunked),
        )
    }

    @Test
    fun rejectsMalformedNdefFrames() {
        // Missing MB
        assertFails { NdefCodec.decode(byteArrayOf(0x51, 0x01, 0x01, 'U'.code.toByte(), 0x00)) }
        // Missing ME
        assertFails { NdefCodec.decode(byteArrayOf(0x91.toByte(), 0x01, 0x01, 'U'.code.toByte(), 0x00)) }
        // Truncated payload
        assertFails { NdefCodec.decode(byteArrayOf(0xD1.toByte(), 0x01, 0x10, 'T'.code.toByte(), 0x02, 'e'.code.toByte())) }
        // Trailing bytes after ME
        assertFails {
            NdefCodec.decode(NdefCodec.encode(listOf(NdefRecordSpec.Uri("https://a.io"))) + byteArrayOf(0x00))
        }
    }

    private fun assertFails(block: () -> Unit) {
        try {
            block()
            fail("Expected IllegalArgumentException")
        } catch (_: IllegalArgumentException) {
            // expected
        }
    }
}
