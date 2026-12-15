package dev.graftdeck.nfc

import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.fail
import org.junit.Test
import java.io.IOException

class Type4TagEngineTest {
    private val selectNdefApp = hex("00A4040007D276000085010100")
    private val selectCc = hex("00A4000C02E103")
    private val selectNdef = hex("00A4000C02E104")

    @Test
    fun readsCapabilityContainerAndNdefFileOverType4Apdus() {
        val spec = TagSpec.parseJson(
            """
            {
              "id": "t1",
              "uid": "04A1B2C3D4E5F6",
              "ndef": [
                {"kind": "text", "text": "hello", "lang": "en"},
                {"kind": "uri", "uri": "https://graftdeck.dev/nfc"}
              ],
              "writable": true,
              "max_size": 2048
            }
            """.trimIndent(),
        )
        val engine = Type4TagEngine(spec)

        assertArrayEquals(Type4TagEngine.SW_OK, engine.transceive(selectNdefApp).response)
        assertArrayEquals(Type4TagEngine.SW_OK, engine.transceive(selectCc).response)

        val ccResp = engine.transceive(hex("00B000000F")).response
        assertEquals(17, ccResp.size)
        assertArrayEquals(
            hex("000F2000FF00FF0406E104080000009000"),
            ccResp,
        )

        assertArrayEquals(Type4TagEngine.SW_OK, engine.transceive(selectNdef).response)

        val nlenResp = engine.transceive(hex("00B0000002")).response
        assertArrayEquals(Type4TagEngine.SW_OK, nlenResp.copyOfRange(2, 4))
        val nlen = ((nlenResp[0].toInt() and 0xFF) shl 8) or (nlenResp[1].toInt() and 0xFF)

        val bodyResp = engine.transceive(byteArrayOf(0x00, 0xB0.toByte(), 0x00, 0x02, nlen.toByte())).response
        assertArrayEquals(Type4TagEngine.SW_OK, bodyResp.copyOfRange(nlen, nlen + 2))
        val ndefBytes = bodyResp.copyOfRange(0, nlen)
        assertEquals(spec.ndef, NdefCodec.decode(ndefBytes))
    }

    @Test
    fun updatesNdefViaStandardThreeStepUpdateBinaryAndCommitsWrite() {
        val spec = TagSpec.parseJson("""{"id":"t2","ndef":[],"writable":true,"max_size":512}""")
        val engine = Type4TagEngine(spec)
        assertEquals(0, engine.readNdefBytes().size)

        assertArrayEquals(Type4TagEngine.SW_OK, engine.transceive(selectNdefApp).response)
        assertArrayEquals(Type4TagEngine.SW_OK, engine.transceive(selectNdef).response)

        val newRecords = listOf(NdefRecordSpec.Text("written via apdu", "en"))
        val newBytes = NdefCodec.encode(newRecords)

        // Step 1: zero NLEN (must not commit)
        val zeroRes = engine.transceive(hex("00D60000020000"))
        assertArrayEquals(Type4TagEngine.SW_OK, zeroRes.response)
        assertNull(zeroRes.committedNdefBytes)

        // Step 2: write NDEF payload starting at offset 2
        val writeBodyApdu = byteArrayOf(0x00, 0xD6.toByte(), 0x00, 0x02, newBytes.size.toByte()) + newBytes
        val bodyRes = engine.transceive(writeBodyApdu)
        assertArrayEquals(Type4TagEngine.SW_OK, bodyRes.response)
        assertNull(bodyRes.committedNdefBytes)

        // Step 3: commit final NLEN at offset 0
        val commitApdu = byteArrayOf(
            0x00, 0xD6.toByte(), 0x00, 0x00, 0x02,
            ((newBytes.size ushr 8) and 0xFF).toByte(),
            (newBytes.size and 0xFF).toByte(),
        )
        val commitRes = engine.transceive(commitApdu)
        assertArrayEquals(Type4TagEngine.SW_OK, commitRes.response)
        assertNotNull(commitRes.committedNdefBytes)
        assertArrayEquals(newBytes, commitRes.committedNdefBytes)

        assertArrayEquals(newBytes, engine.readNdefBytes())
        assertEquals(newRecords, NdefCodec.decode(engine.readNdefBytes()))
    }

    @Test
    fun writeNdefBytesIsVisibleToSubsequentReadBinary() {
        val spec = TagSpec.parseJson("""{"id":"t3","writable":true,"max_size":256}""")
        val engine = Type4TagEngine(spec)
        val encoded = NdefCodec.encode(listOf(NdefRecordSpec.Uri("https://graftdeck.dev")))

        engine.writeNdefBytes(encoded)

        assertArrayEquals(Type4TagEngine.SW_OK, engine.transceive(selectNdefApp).response)
        assertArrayEquals(Type4TagEngine.SW_OK, engine.transceive(selectNdef).response)
        val read = engine.transceive(byteArrayOf(0x00, 0xB0.toByte(), 0x00, 0x00, (2 + encoded.size).toByte())).response
        assertEquals(encoded.size, ((read[0].toInt() and 0xFF) shl 8) or (read[1].toInt() and 0xFF))
        assertArrayEquals(encoded, read.copyOfRange(2, 2 + encoded.size))
    }

    @Test
    fun enforcesReadOnlyAndErrorStatusWords() {
        val roSpec = TagSpec.parseJson("""{"id":"ro","writable":false,"max_size":128}""")
        val engine = Type4TagEngine(roSpec)

        // Unknown command / CLA -> 6D00
        assertArrayEquals(Type4TagEngine.SW_INS_NOT_SUPPORTED, engine.transceive(hex("00CA000000")).response)
        assertArrayEquals(Type4TagEngine.SW_INS_NOT_SUPPORTED, engine.transceive(hex("80010000")).response)

        // SELECT file before app -> 6A82
        assertArrayEquals(Type4TagEngine.SW_FILE_NOT_FOUND, engine.transceive(selectCc).response)

        // READ BINARY with no file selected -> 6986
        assertArrayEquals(Type4TagEngine.SW_COMMAND_NOT_ALLOWED, engine.transceive(hex("00B0000002")).response)

        // Wrong AID -> 6A82
        assertArrayEquals(Type4TagEngine.SW_FILE_NOT_FOUND, engine.transceive(hex("00A4040007F04744444E4643")).response)

        // Select app + unknown file -> 6A82
        assertArrayEquals(Type4TagEngine.SW_OK, engine.transceive(selectNdefApp).response)
        assertArrayEquals(Type4TagEngine.SW_FILE_NOT_FOUND, engine.transceive(hex("00A4000C02E105")).response)

        // CC marks write access as 0xFF when read-only
        assertArrayEquals(Type4TagEngine.SW_OK, engine.transceive(selectCc).response)
        val cc = engine.transceive(hex("00B000000F")).response
        assertEquals(0xFF.toByte(), cc[14])

        // UPDATE BINARY on CC -> 6982
        assertArrayEquals(Type4TagEngine.SW_SECURITY_NOT_SATISFIED, engine.transceive(hex("00D600000100")).response)

        // UPDATE BINARY on read-only NDEF -> 6982
        assertArrayEquals(Type4TagEngine.SW_OK, engine.transceive(selectNdef).response)
        assertArrayEquals(Type4TagEngine.SW_SECURITY_NOT_SATISFIED, engine.transceive(hex("00D60000020000")).response)

        // Offset / length bounds on READ BINARY
        assertArrayEquals(Type4TagEngine.SW_OFFSET_OUT_OF_RANGE, engine.transceive(hex("00B0008001")).response)
        assertArrayEquals(Type4TagEngine.SW_WRONG_LENGTH, engine.transceive(hex("00B0007F02")).response)

        // High-level writeNdefBytes rejects read-only tag
        try {
            engine.writeNdefBytes(NdefCodec.encode(listOf(NdefRecordSpec.Text("nope", "en"))))
            fail("Expected IOException for read-only tag")
        } catch (_: IOException) {
            // expected
        }
    }

    @Test
    fun rejectsWriteExceedingMaxSize() {
        val spec = TagSpec.parseJson("""{"id":"small","writable":true,"max_size":64}""")
        val engine = Type4TagEngine(spec)
        try {
            engine.writeNdefBytes(ByteArray(63))
            fail("Expected IOException when exceeding max_size - 2")
        } catch (_: IOException) {
            // expected
        }
    }

    private fun hex(s: String): ByteArray {
        val out = ByteArray(s.length / 2)
        for (i in out.indices) {
            out[i] = s.substring(i * 2, i * 2 + 2).toInt(16).toByte()
        }
        return out
    }
}
