package dev.graftdeck.nfc

import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import java.nio.charset.StandardCharsets
import java.util.Base64

class TagSpecTest {
    @Test
    fun parsesContractExampleWithAllRecordKinds() {
        val json = """
            {
              "id": "n1734251234-7",
              "uid": "04A1B2C3D4E5F6",
              "tech": ["NfcA", "IsoDep", "Ndef"],
              "ndef": [
                {"kind": "text", "text": "hello", "lang": "en"},
                {"kind": "uri", "uri": "https://graftdeck.dev/nfc"},
                {"kind": "mime", "mime": "application/json", "data_base64": "e30="},
                {"kind": "external", "type": "example.com:item", "data_base64": "AQI="}
              ],
              "writable": true,
              "max_size": 2048
            }
        """.trimIndent()

        val spec = TagSpec.parseJson(json)
        assertEquals("n1734251234-7", spec.id)
        assertArrayEquals(
            byteArrayOf(0x04, 0xA1.toByte(), 0xB2.toByte(), 0xC3.toByte(), 0xD4.toByte(), 0xE5.toByte(), 0xF6.toByte()),
            spec.uid,
        )
        assertEquals(
            listOf("android.nfc.tech.NfcA", "android.nfc.tech.IsoDep", "android.nfc.tech.Ndef"),
            spec.techNames,
        )
        assertTrue(spec.writable)
        assertEquals(2048, spec.maxSize)
        assertEquals(4, spec.ndef.size)
        assertEquals(NdefRecordSpec.Text("hello", "en"), spec.ndef[0])
        assertEquals(NdefRecordSpec.Uri("https://graftdeck.dev/nfc"), spec.ndef[1])
        assertEquals(
            NdefRecordSpec.Mime("application/json", "{}".toByteArray(StandardCharsets.UTF_8)),
            spec.ndef[2],
        )
        assertEquals(
            NdefRecordSpec.External("example.com:item", byteArrayOf(0x01, 0x02)),
            spec.ndef[3],
        )
    }

    @Test
    fun appliesDefaultsForMinimalObject() {
        val spec = TagSpec.parseJson("{}")
        assertEquals("", spec.id)
        assertEquals(7, spec.uid.size)
        assertEquals(0x04.toByte(), spec.uid[0])
        assertEquals(
            listOf("android.nfc.tech.NfcA", "android.nfc.tech.IsoDep", "android.nfc.tech.Ndef"),
            spec.techNames,
        )
        assertTrue(spec.ndef.isEmpty())
        assertTrue(spec.writable)
        assertEquals(2048, spec.maxSize)
    }

    @Test
    fun parsesUnpaddedAndPaddedBase64Url() {
        val json = """{"id":"req-1","uid":"01020304","writable":false,"max_size":64}"""
        val raw = json.toByteArray(StandardCharsets.UTF_8)
        val unpadded = Base64.getUrlEncoder().withoutPadding().encodeToString(raw)
        val padded = Base64.getUrlEncoder().encodeToString(raw)

        val a = TagSpec.parseBase64Url(unpadded)
        val b = TagSpec.parseBase64Url(padded)
        assertEquals(a, b)
        assertEquals("req-1", a.id)
        assertEquals(4, a.uid.size)
        assertFalse(a.writable)
        assertEquals(64, a.maxSize)
        assertEquals("req-1", TagSpec.extractIdBestEffort(unpadded))
    }

    @Test
    fun acceptsFourSevenAndTenByteUidsAndRejectsOthers() {
        assertEquals(4, TagSpec.parseJson("""{"uid":"01020304"}""").uid.size)
        assertEquals(7, TagSpec.parseJson("""{"uid":"04a1b2c3d4e5f6"}""").uid.size)
        assertEquals(10, TagSpec.parseJson("""{"uid":"0102030405060708090A"}""").uid.size)

        assertFails { TagSpec.parseJson("""{"uid":"010203"}""") }
        assertFails { TagSpec.parseJson("""{"uid":"0102030405"}""") }
        assertFails { TagSpec.parseJson("""{"uid":"0102030405060708"}""") }
        assertFails { TagSpec.parseJson("""{"uid":"ZZZZZZZZ"}""") }
    }

    @Test
    fun enforcesContractLimits() {
        // More than 16 records
        val tooMany = (1..17).joinToString(",") { """{"kind":"text","text":"a"}""" }
        assertFails { TagSpec.parseJson("""{"ndef":[$tooMany]}""") }

        // 16 records is allowed
        val sixteen = (1..16).joinToString(",") { """{"kind":"text","text":"a"}""" }
        assertEquals(16, TagSpec.parseJson("""{"ndef":[$sixteen]}""").ndef.size)

        // Payload > 8 KiB
        val bigText = "x".repeat(8193)
        assertFails {
            TagSpec.parseJson("""{"max_size":32767,"ndef":[{"kind":"text","text":"$bigText"}]}""")
        }

        // URI > 2 KiB
        val bigUri = "https://example.com/" + "a".repeat(2040)
        assertFails {
            TagSpec.parseJson("""{"max_size":4096,"ndef":[{"kind":"uri","uri":"$bigUri"}]}""")
        }

        // Lang > 8 chars or invalid syntax
        assertFails { TagSpec.parseJson("""{"ndef":[{"kind":"text","text":"hi","lang":"en-US-long"}]}""") }
        assertFails { TagSpec.parseJson("""{"ndef":[{"kind":"text","text":"hi","lang":"123"}]}""") }
        assertFails { TagSpec.parseJson("""{"ndef":[{"kind":"text","text":"hi","lang":"en-"}]}""") }
        assertEquals(
            NdefRecordSpec.Text("hi", "en-US"),
            TagSpec.parseJson("""{"ndef":[{"kind":"text","text":"hi","lang":"en-US"}]}""").ndef[0],
        )

        // max_size range 64..32767
        assertFails { TagSpec.parseJson("""{"max_size":63}""") }
        assertFails { TagSpec.parseJson("""{"max_size":32768}""") }
        assertEquals(64, TagSpec.parseJson("""{"max_size":64}""").maxSize)
        assertEquals(32767, TagSpec.parseJson("""{"max_size":32767}""").maxSize)

        // Encoded NDEF larger than max_size - 2
        val mediumText = "a".repeat(70)
        assertFails { TagSpec.parseJson("""{"max_size":64,"ndef":[{"kind":"text","text":"$mediumText"}]}""") }
    }

    @Test
    fun rejectsMalformedJsonAndWrongTypes() {
        assertFails { TagSpec.parseJson("""[]""") }
        assertFails { TagSpec.parseJson("""{"id":"a"} trailing""") }
        assertFails { TagSpec.parseJson("""{"writable":"true"}""") }
        assertFails { TagSpec.parseJson("""{"max_size":2048.5}""") }
        assertFails { TagSpec.parseJson("""{"tech":[]}""") }
        assertFails { TagSpec.parseJson("""{"tech":["NfcA","NfcA"]}""") }
        assertFails { TagSpec.parseJson("""{"tech":["UnknownTech"]}""") }
        assertFails { TagSpec.parseJson("""{"ndef":[{"kind":"bogus"}]}""") }
        assertFails { TagSpec.parseJson("""{"ndef":[{"kind":"mime","mime":"noslash","data_base64":""}]}""") }
        assertFails { TagSpec.parseJson("""{"ndef":[{"kind":"mime","mime":"text/plain","data_base64":"!!!"}]}""") }
        assertFails { TagSpec.parseJson("""{"ndef":[{"kind":"external","type":"nocolon","data_base64":""}]}""") }
    }

    @Test
    fun formatsEventsAsCompactSingleLineJson() {
        assertEquals(
            """{"id":"r1","event":"library","package":"dev.graftdeck.hellonfc"}""",
            TagSpec.eventLibrary("r1", "dev.graftdeck.hellonfc"),
        )
        assertEquals(
            """{"id":"r1","event":"transceive","command":"00A40400","response":"9000"}""",
            TagSpec.eventTransceive("r1", byteArrayOf(0x00, 0xA4.toByte(), 0x04, 0x00), byteArrayOf(0x90.toByte(), 0x00)),
        )
        assertEquals(
            """{"id":"r1","event":"error","error":"line1 line2"}""",
            TagSpec.eventError("r1", "line1\nline2\r\n"),
        )
        val encoded = NdefCodec.encode(listOf(NdefRecordSpec.Text("ok", "en")))
        val writeJson = TagSpec.eventWrite("r1", encoded)
        val parsed = MiniJson.parseObject(writeJson)
        assertEquals("r1", parsed["id"])
        assertEquals("write", parsed["event"])
        assertEquals(encoded.size.toLong(), parsed["bytes"])
        assertFalse(writeJson.contains('\n'))
    }

    @Test
    fun fakeHandleRefusesIoAtTheAdvertisedExpiry() {
        val spec = TagSpec.parseJson("""{"id":"expiring","expires_at_ms":1797334800123}""")
        var now = 1797334800122L
        val events = mutableListOf<String>()
        val handle = FakeNfcTagHandle(spec, Type4TagEngine(spec), { now }) { events.add(it) }
        assertEquals(null, handle.readNdef())
        now++
        for (operation in listOf<() -> Unit>(
            { handle.readNdef() },
            { handle.transceive(byteArrayOf(0, 0, 0, 0)) },
        )) {
            try {
                operation()
                fail("Expected the expired handle to refuse I/O")
            } catch (e: java.io.IOException) {
                assertEquals("Tag expired", e.message)
            }
        }
        assertTrue(events.isEmpty())
    }

    @Test
    fun splitsFullPayloadWritesIntoNumberedLogcatEntries() {
        val data = ByteArray(TagSpec.MAX_TOTAL_PAYLOAD) { it.toByte() }
        val raw = NdefCodec.encode(listOf(NdefRecordSpec.Mime("application/octet-stream", data)))
        val events = TagSpec.writeEvents("t1", raw)
        assertTrue(events.size > 1)
        val decoder = Base64.getDecoder()
        val chunks = java.io.ByteArrayOutputStream()
        var writeId: Any? = null
        for ((index, line) in events.withIndex()) {
            assertTrue(line.toByteArray(StandardCharsets.UTF_8).size < 3000)
            val event = MiniJson.parseObject(line)
            assertEquals("t1", event["id"])
            assertEquals("write_chunk", event["event"])
            assertEquals(index.toLong(), event["index"])
            assertEquals(events.size.toLong(), event["total"])
            if (index == 0) writeId = event["write_id"]
            assertEquals(writeId, event["write_id"])
            chunks.write(decoder.decode(event["data"] as String))
        }
        assertTrue((writeId as String).isNotBlank())
        assertArrayEquals(raw, chunks.toByteArray())

        val oversized = NdefCodec.encode(listOf(NdefRecordSpec.Mime("application/octet-stream", data + 0.toByte())))
        val error = MiniJson.parseObject(TagSpec.writeEvents("t1", oversized).single())
        assertEquals("error", error["event"])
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
