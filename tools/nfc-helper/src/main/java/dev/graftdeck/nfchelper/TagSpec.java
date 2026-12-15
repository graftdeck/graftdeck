package dev.graftdeck.nfchelper;

import android.nfc.NdefMessage;
import android.nfc.NdefRecord;
import android.nfc.tech.IsoDep;
import android.nfc.tech.MifareClassic;
import android.nfc.tech.MifareUltralight;
import android.nfc.tech.Ndef;
import android.nfc.tech.NdefFormatable;
import android.nfc.tech.NfcA;
import android.nfc.tech.NfcB;
import android.nfc.tech.NfcBarcode;
import android.nfc.tech.NfcF;
import android.nfc.tech.NfcV;
import java.nio.charset.StandardCharsets;
import java.security.SecureRandom;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Base64;
import java.util.Collections;
import java.util.HashSet;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Locale;
import java.util.Set;
import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;
import org.json.JSONTokener;

final class TagSpec {
    static final int TECH_NFC_A = 1;
    static final int TECH_NFC_B = 2;
    static final int TECH_ISO_DEP = 3;
    static final int TECH_NFC_F = 4;
    static final int TECH_NFC_V = 5;
    static final int TECH_NDEF = 6;
    static final int TECH_NDEF_FORMATABLE = 7;
    static final int TECH_MIFARE_CLASSIC = 8;
    static final int TECH_MIFARE_ULTRALIGHT = 9;
    static final int TECH_NFC_BARCODE = 10;

    private static final int MAX_RECORDS = 16;
    private static final int MAX_TOTAL_PAYLOAD = 8192;
    private static final int MAX_URI_BYTES = 2048;
    private static final int MAX_LANG_CHARS = 8;
    private static final int MIN_MAX_SIZE = 64;
    private static final int MAX_MAX_SIZE = 32767;
    private static final int DEFAULT_MAX_SIZE = 2048;
    private static final byte[] EMPTY_BYTES = new byte[0];
    private static final SecureRandom RANDOM = new SecureRandom();
    private static final char[] HEX = "0123456789ABCDEF".toCharArray();

    final String id;
    final byte[] uid;
    final int[] techCodes;
    final String[] techNames;
    final Set<String> techNameSet;
    final NdefMessage ndefMessage;
    final boolean writable;
    final int maxSize;
    final String broadcastTagBase64;

    private TagSpec(
            String id,
            byte[] uid,
            int[] techCodes,
            String[] techNames,
            NdefMessage ndefMessage,
            boolean writable,
            int maxSize,
            String broadcastTagBase64) {
        this.id = id;
        this.uid = uid;
        this.techCodes = techCodes;
        this.techNames = techNames;
        this.techNameSet = Collections.unmodifiableSet(new HashSet<>(Arrays.asList(techNames)));
        this.ndefMessage = ndefMessage;
        this.writable = writable;
        this.maxSize = maxSize;
        this.broadcastTagBase64 = broadcastTagBase64;
    }

    boolean hasTech(int code) {
        for (int techCode : techCodes) {
            if (techCode == code) {
                return true;
            }
        }
        return false;
    }

    static String extractIdBestEffort(String base64Url) {
        if (base64Url == null || base64Url.trim().isEmpty()) {
            return "";
        }
        try {
            byte[] raw = Base64.getUrlDecoder().decode(base64Url.trim());
            JSONObject obj = parseRootObject(new String(raw, StandardCharsets.UTF_8));
            Object idValue = obj.opt("id");
            return idValue instanceof String ? (String) idValue : "";
        } catch (Exception ignored) {
            return "";
        }
    }

    static TagSpec parse(String base64Url) {
        if (base64Url == null || base64Url.trim().isEmpty()) {
            throw new IllegalArgumentException("missing --es tag");
        }
        String trimmed = base64Url.trim();
        byte[] jsonBytes;
        try {
            jsonBytes = Base64.getUrlDecoder().decode(trimmed);
        } catch (IllegalArgumentException e) {
            throw new IllegalArgumentException("invalid base64url tag: " + e.getMessage(), e);
        }

        JSONObject obj = parseRootObject(new String(jsonBytes, StandardCharsets.UTF_8));

        String id = optionalString(obj, "id", "");
        boolean uidGenerated = false;
        byte[] uid;
        if (!obj.has("uid") || obj.isNull("uid")) {
            uid = randomNxpUid();
            uidGenerated = true;
        } else {
            uid = parseUid(requireString(obj, "uid"));
        }

        List<TechInfo> techs = parseTechs(obj);
        int[] techCodes = new int[techs.size()];
        String[] techNames = new String[techs.size()];
        for (int i = 0; i < techs.size(); i++) {
            techCodes[i] = techs.get(i).code;
            techNames[i] = techs.get(i).className;
        }

        boolean writable = optionalBoolean(obj, "writable", true);
        int maxSize = optionalInt(obj, "max_size", DEFAULT_MAX_SIZE);
        if (maxSize < MIN_MAX_SIZE || maxSize > MAX_MAX_SIZE) {
            throw new IllegalArgumentException("max_size must be in 64..32767");
        }

        NdefMessage ndefMessage = parseNdef(obj, maxSize);

        String broadcastTag = trimmed;
        if (uidGenerated) {
            // Propagate the generated UID so the library broadcast matches the intent Tag.
            try {
                obj.put("uid", toHex(uid));
            } catch (JSONException e) {
                throw new IllegalStateException("failed to serialize generated uid", e);
            }
            broadcastTag = Base64.getUrlEncoder()
                    .withoutPadding()
                    .encodeToString(obj.toString().getBytes(StandardCharsets.UTF_8));
        }

        return new TagSpec(id, uid, techCodes, techNames, ndefMessage, writable, maxSize, broadcastTag);
    }

    private static JSONObject parseRootObject(String json) {
        try {
            JSONTokener tokener = new JSONTokener(json);
            Object root = tokener.nextValue();
            if (!(root instanceof JSONObject)) {
                throw new IllegalArgumentException("tag JSON must be an object");
            }
            if (tokener.nextClean() != 0) {
                throw new IllegalArgumentException("unexpected trailing characters in tag JSON");
            }
            return (JSONObject) root;
        } catch (JSONException e) {
            throw new IllegalArgumentException("invalid tag JSON: " + e.getMessage(), e);
        }
    }

    private static List<TechInfo> parseTechs(JSONObject obj) {
        List<TechInfo> out = new ArrayList<>();
        if (!obj.has("tech") || obj.isNull("tech")) {
            out.add(TechInfo.fromName("NfcA"));
            out.add(TechInfo.fromName("IsoDep"));
            out.add(TechInfo.fromName("Ndef"));
            return out;
        }
        Object raw = obj.opt("tech");
        if (!(raw instanceof JSONArray)) {
            throw new IllegalArgumentException("tech must be an array");
        }
        JSONArray arr = (JSONArray) raw;
        if (arr.length() == 0) {
            throw new IllegalArgumentException("tech must not be empty");
        }
        Set<Integer> seen = new LinkedHashSet<>();
        for (int i = 0; i < arr.length(); i++) {
            Object elem = arr.opt(i);
            if (!(elem instanceof String)) {
                throw new IllegalArgumentException("tech[" + i + "] must be a string");
            }
            TechInfo info = TechInfo.fromName((String) elem);
            if (!seen.add(info.code)) {
                throw new IllegalArgumentException("duplicate tech: " + elem);
            }
            out.add(info);
        }
        return out;
    }

    private static NdefMessage parseNdef(JSONObject obj, int maxSize) {
        if (!obj.has("ndef") || obj.isNull("ndef")) {
            return null;
        }
        Object raw = obj.opt("ndef");
        if (!(raw instanceof JSONArray)) {
            throw new IllegalArgumentException("ndef must be an array");
        }
        JSONArray arr = (JSONArray) raw;
        if (arr.length() > MAX_RECORDS) {
            throw new IllegalArgumentException("ndef has more than " + MAX_RECORDS + " records");
        }
        if (arr.length() == 0) {
            return null;
        }

        NdefRecord[] records = new NdefRecord[arr.length()];
        int totalPayload = 0;
        for (int i = 0; i < arr.length(); i++) {
            Object item = arr.opt(i);
            if (!(item instanceof JSONObject)) {
                throw new IllegalArgumentException("ndef[" + i + "] must be an object");
            }
            NdefRecord record = parseRecord((JSONObject) item, i);
            totalPayload += record.getPayload().length;
            if (totalPayload > MAX_TOTAL_PAYLOAD) {
                throw new IllegalArgumentException("total ndef payload exceeds 8192 bytes");
            }
            records[i] = record;
        }

        NdefMessage message = new NdefMessage(records);
        int encodedLen = message.toByteArray().length;
        if (encodedLen > maxSize - 2) {
            throw new IllegalArgumentException(
                    "encoded ndef (" + encodedLen + " bytes) exceeds max_size - 2 (" + (maxSize - 2) + ")");
        }
        return message;
    }

    private static NdefRecord parseRecord(JSONObject rec, int index) {
        String kind = requireString(rec, "kind");
        switch (kind) {
            case "text": {
                String text = requireString(rec, "text");
                String lang = optionalString(rec, "lang", "en");
                validateLang(lang);
                byte[] langBytes = lang.getBytes(StandardCharsets.US_ASCII);
                byte[] textBytes = text.getBytes(StandardCharsets.UTF_8);
                byte[] payload = new byte[1 + langBytes.length + textBytes.length];
                payload[0] = (byte) (langBytes.length & 0x3F);
                System.arraycopy(langBytes, 0, payload, 1, langBytes.length);
                System.arraycopy(textBytes, 0, payload, 1 + langBytes.length, textBytes.length);
                return new NdefRecord(NdefRecord.TNF_WELL_KNOWN, NdefRecord.RTD_TEXT, EMPTY_BYTES, payload);
            }
            case "uri": {
                String uri = requireString(rec, "uri");
                if (uri.isEmpty()) {
                    throw new IllegalArgumentException("ndef[" + index + "].uri must not be empty");
                }
                if (uri.getBytes(StandardCharsets.UTF_8).length > MAX_URI_BYTES) {
                    throw new IllegalArgumentException("ndef[" + index + "].uri exceeds 2048 bytes");
                }
                return NdefRecord.createUri(uri);
            }
            case "mime": {
                String mime = requireString(rec, "mime").trim().toLowerCase(Locale.US);
                validateMime(mime, index);
                byte[] data = decodeStandardBase64(requireString(rec, "data_base64"), index);
                return new NdefRecord(
                        NdefRecord.TNF_MIME_MEDIA,
                        mime.getBytes(StandardCharsets.US_ASCII),
                        EMPTY_BYTES,
                        data);
            }
            case "external": {
                String type = requireString(rec, "type").trim().toLowerCase(Locale.US);
                validateExternalType(type, index);
                byte[] data = decodeStandardBase64(requireString(rec, "data_base64"), index);
                return new NdefRecord(
                        NdefRecord.TNF_EXTERNAL_TYPE,
                        type.getBytes(StandardCharsets.US_ASCII),
                        EMPTY_BYTES,
                        data);
            }
            default:
                throw new IllegalArgumentException("ndef[" + index + "] unsupported kind: " + kind);
        }
    }

    private static void validateLang(String lang) {
        if (lang.isEmpty() || lang.length() > MAX_LANG_CHARS) {
            throw new IllegalArgumentException("lang must be 1..8 chars");
        }
        int subtagStart = 0;
        for (int i = 0; i <= lang.length(); i++) {
            boolean end = (i == lang.length());
            char c = end ? '-' : lang.charAt(i);
            if (c == '-') {
                if (i == subtagStart) {
                    throw new IllegalArgumentException("invalid IANA lang tag: " + lang);
                }
                subtagStart = i + 1;
            } else if (subtagStart == 0) {
                if (!((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z'))) {
                    throw new IllegalArgumentException("invalid IANA lang tag: " + lang);
                }
            } else {
                if (!((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9'))) {
                    throw new IllegalArgumentException("invalid IANA lang tag: " + lang);
                }
            }
        }
    }

    private static void validateMime(String mime, int index) {
        int slash = mime.indexOf('/');
        if (mime.isEmpty() || mime.length() > 255 || slash <= 0 || slash == mime.length() - 1) {
            throw new IllegalArgumentException("ndef[" + index + "].mime is invalid");
        }
        for (int i = 0; i < mime.length(); i++) {
            char c = mime.charAt(i);
            if (c <= 0x20 || c >= 0x7F) {
                throw new IllegalArgumentException("ndef[" + index + "].mime must be ASCII");
            }
        }
    }

    private static void validateExternalType(String type, int index) {
        int colon = type.indexOf(':');
        if (type.isEmpty() || type.length() > 255 || colon <= 0 || colon == type.length() - 1) {
            throw new IllegalArgumentException("ndef[" + index + "].type must be domain:type");
        }
        for (int i = 0; i < type.length(); i++) {
            char c = type.charAt(i);
            if (c <= 0x20 || c >= 0x7F) {
                throw new IllegalArgumentException("ndef[" + index + "].type must be ASCII");
            }
        }
    }

    private static byte[] decodeStandardBase64(String value, int index) {
        try {
            return Base64.getDecoder().decode(value.trim());
        } catch (IllegalArgumentException e) {
            throw new IllegalArgumentException("ndef[" + index + "].data_base64 is invalid", e);
        }
    }

    private static byte[] randomNxpUid() {
        byte[] uid = new byte[7];
        RANDOM.nextBytes(uid);
        uid[0] = 0x04;
        return uid;
    }

    private static byte[] parseUid(String hex) {
        int len = hex.length();
        if (len != 8 && len != 14 && len != 20) {
            throw new IllegalArgumentException("uid must be 4, 7 or 10 hex bytes");
        }
        byte[] out = new byte[len / 2];
        for (int i = 0; i < out.length; i++) {
            int hi = Character.digit(hex.charAt(i * 2), 16);
            int lo = Character.digit(hex.charAt(i * 2 + 1), 16);
            if (hi < 0 || lo < 0) {
                throw new IllegalArgumentException("uid contains non-hex characters");
            }
            out[i] = (byte) ((hi << 4) | lo);
        }
        return out;
    }

    private static String requireString(JSONObject obj, String key) {
        Object val = obj.opt(key);
        if (!(val instanceof String)) {
            throw new IllegalArgumentException(key + " must be a string");
        }
        return (String) val;
    }

    private static String optionalString(JSONObject obj, String key, String fallback) {
        if (!obj.has(key) || obj.isNull(key)) {
            return fallback;
        }
        Object val = obj.opt(key);
        if (!(val instanceof String)) {
            throw new IllegalArgumentException(key + " must be a string");
        }
        return (String) val;
    }

    private static boolean optionalBoolean(JSONObject obj, String key, boolean fallback) {
        if (!obj.has(key) || obj.isNull(key)) {
            return fallback;
        }
        Object val = obj.opt(key);
        if (!(val instanceof Boolean)) {
            throw new IllegalArgumentException(key + " must be a boolean");
        }
        return (Boolean) val;
    }

    private static int optionalInt(JSONObject obj, String key, int fallback) {
        if (!obj.has(key) || obj.isNull(key)) {
            return fallback;
        }
        Object val = obj.opt(key);
        if (val instanceof Integer) {
            return (Integer) val;
        }
        if (val instanceof Long) {
            long l = (Long) val;
            if (l < Integer.MIN_VALUE || l > Integer.MAX_VALUE) {
                throw new IllegalArgumentException(key + " out of range");
            }
            return (int) l;
        }
        throw new IllegalArgumentException(key + " must be an integer");
    }

    static String toHex(byte[] bytes) {
        char[] chars = new char[bytes.length * 2];
        for (int i = 0; i < bytes.length; i++) {
            int v = bytes[i] & 0xFF;
            chars[i * 2] = HEX[v >>> 4];
            chars[i * 2 + 1] = HEX[v & 0x0F];
        }
        return new String(chars);
    }

    static String eventDelivered(String id, String pkg, String activity, String action) {
        StringBuilder sb = new StringBuilder(160);
        sb.append("{\"id\":");
        appendJsonString(sb, id);
        sb.append(",\"event\":\"delivered\",\"package\":");
        appendJsonString(sb, pkg);
        sb.append(",\"activity\":");
        appendJsonString(sb, activity);
        sb.append(",\"action\":");
        appendJsonString(sb, action);
        sb.append('}');
        return sb.toString();
    }

    static String eventError(String id, String message) {
        String oneLine = message == null ? "unknown error" : message.replace('\r', ' ').replace('\n', ' ').trim();
        if (oneLine.isEmpty()) {
            oneLine = "unknown error";
        }
        StringBuilder sb = new StringBuilder(128);
        sb.append("{\"id\":");
        appendJsonString(sb, id == null ? "" : id);
        sb.append(",\"event\":\"error\",\"error\":");
        appendJsonString(sb, oneLine);
        sb.append('}');
        return sb.toString();
    }

    private static void appendJsonString(StringBuilder sb, String s) {
        sb.append('"');
        if (s != null) {
            for (int i = 0; i < s.length(); i++) {
                char c = s.charAt(i);
                switch (c) {
                    case '"':
                        sb.append("\\\"");
                        break;
                    case '\\':
                        sb.append("\\\\");
                        break;
                    case '\b':
                        sb.append("\\b");
                        break;
                    case '\f':
                        sb.append("\\f");
                        break;
                    case '\n':
                        sb.append("\\n");
                        break;
                    case '\r':
                        sb.append("\\r");
                        break;
                    case '\t':
                        sb.append("\\t");
                        break;
                    default:
                        if (c < 0x20) {
                            sb.append(String.format(Locale.US, "\\u%04x", (int) c));
                        } else {
                            sb.append(c);
                        }
                }
            }
        }
        sb.append('"');
    }

    private static final class TechInfo {
        final int code;
        final String className;

        TechInfo(int code, String className) {
            this.code = code;
            this.className = className;
        }

        static TechInfo fromName(String raw) {
            String name = raw.startsWith("android.nfc.tech.")
                    ? raw.substring("android.nfc.tech.".length())
                    : raw;
            switch (name) {
                case "NfcA":
                    return new TechInfo(TECH_NFC_A, NfcA.class.getName());
                case "NfcB":
                    return new TechInfo(TECH_NFC_B, NfcB.class.getName());
                case "IsoDep":
                    return new TechInfo(TECH_ISO_DEP, IsoDep.class.getName());
                case "NfcF":
                    return new TechInfo(TECH_NFC_F, NfcF.class.getName());
                case "NfcV":
                    return new TechInfo(TECH_NFC_V, NfcV.class.getName());
                case "Ndef":
                    return new TechInfo(TECH_NDEF, Ndef.class.getName());
                case "NdefFormatable":
                    return new TechInfo(TECH_NDEF_FORMATABLE, NdefFormatable.class.getName());
                case "MifareClassic":
                    return new TechInfo(TECH_MIFARE_CLASSIC, MifareClassic.class.getName());
                case "MifareUltralight":
                    return new TechInfo(TECH_MIFARE_ULTRALIGHT, MifareUltralight.class.getName());
                case "NfcBarcode":
                    return new TechInfo(TECH_NFC_BARCODE, NfcBarcode.class.getName());
                default:
                    throw new IllegalArgumentException("unsupported tech: " + raw);
            }
        }
    }
}
