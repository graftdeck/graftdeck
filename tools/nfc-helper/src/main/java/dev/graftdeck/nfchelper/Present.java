package dev.graftdeck.nfchelper;

import android.app.Activity;
import android.content.ComponentName;
import android.content.Intent;
import android.content.pm.ActivityInfo;
import android.content.pm.PackageManager;
import android.content.pm.ResolveInfo;
import android.content.res.XmlResourceParser;
import android.net.Uri;
import android.nfc.NdefMessage;
import android.nfc.NdefRecord;
import android.nfc.NfcAdapter;
import android.nfc.Tag;
import android.nfc.tech.Ndef;
import android.os.Build;
import android.os.Bundle;
import android.os.Parcel;
import android.os.Parcelable;
import android.util.Log;
import java.util.Arrays;
import java.util.HashSet;
import java.util.List;
import java.util.Set;
import org.xmlpull.v1.XmlPullParser;

public final class Present extends Activity {
    private static final String LOG_TAG = "GraftdeckNFC";
    private static final String ACTION_LIBRARY_TAG = "dev.graftdeck.nfc.TAG";
    private static final String EXTRA_TARGET = "target";
    private static final String EXTRA_ACTIVITY = "activity";
    private static final String EXTRA_TAG = "tag";

    private static final int SERVICE_HANDLE = 0;
    private static final long COOKIE = 0x4E46435F54414701L;
    private static final int IS_MOCK = 1;
    private static final int NDEF_MODE_READ_ONLY = 1;
    private static final int NDEF_MODE_READ_WRITE = 2;
    private static final int NDEF_TYPE_2 = 2;
    private static final int NDEF_TYPE_4 = 4;

    private boolean started;
    private boolean broadcastSent;
    private String pendingBroadcastPackage;
    private String pendingBroadcastTag;

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        Log.d(LOG_TAG, "Helper created on API " + Build.VERSION.SDK_INT);
    }

    @Override
    public void onWindowFocusChanged(boolean hasFocus) {
        super.onWindowFocusChanged(hasFocus);
        // The transparent window puts this helper in the foreground for the outgoing activity start.
        if (!hasFocus || started) {
            return;
        }
        started = true;
        String eventId = TagSpec.extractIdBestEffort(getIntent().getStringExtra(EXTRA_TAG));
        try {
            presentTag(eventId);
        } catch (Exception e) {
            String msg = e.getMessage();
            String errorText = (msg == null || msg.trim().isEmpty())
                    ? e.getClass().getSimpleName()
                    : msg;
            Log.i(LOG_TAG, TagSpec.eventError(eventId, errorText));
        } finally {
            finish();
        }
    }

    @Override
    protected void onStop() {
        super.onStop();
        if (isFinishing()) {
            sendPendingLibraryBroadcast();
        }
    }

    @Override
    protected void onDestroy() {
        sendPendingLibraryBroadcast();
        super.onDestroy();
    }

    private void sendPendingLibraryBroadcast() {
        if (broadcastSent || pendingBroadcastPackage == null || pendingBroadcastTag == null) {
            return;
        }
        broadcastSent = true;
        Intent broadcast = new Intent(ACTION_LIBRARY_TAG);
        broadcast.setPackage(pendingBroadcastPackage);
        broadcast.addFlags(Intent.FLAG_RECEIVER_FOREGROUND);
        broadcast.putExtra(EXTRA_TAG, pendingBroadcastTag);
        sendBroadcast(broadcast);
    }

    private void presentTag(String fallbackId) {
        Intent launch = getIntent();
        String rawTarget = launch.getStringExtra(EXTRA_TARGET);
        if (rawTarget == null || rawTarget.trim().isEmpty()) {
            throw new IllegalArgumentException("missing --es target");
        }
        String targetPackage = rawTarget.trim();
        String explicitActivity = launch.getStringExtra(EXTRA_ACTIVITY);
        if (explicitActivity != null) {
            explicitActivity = explicitActivity.trim();
            if (explicitActivity.isEmpty()) {
                explicitActivity = null;
            }
        }
        int slash = targetPackage.indexOf('/');
        if (slash >= 0) {
            if (explicitActivity == null) {
                explicitActivity = targetPackage.substring(slash + 1);
            }
            targetPackage = targetPackage.substring(0, slash);
        }
        if (targetPackage.isEmpty()) {
            throw new IllegalArgumentException("invalid --es target");
        }

        TagSpec spec = TagSpec.parse(launch.getStringExtra(EXTRA_TAG));
        Tag tag = buildTag(spec);

        // Arm the library broadcast once Tag parsing/building succeeds so library-only apps still get it.
        pendingBroadcastPackage = targetPackage;
        pendingBroadcastTag = spec.broadcastTagBase64;

        Intent discovery;
        ComponentName component;
        if (explicitActivity != null) {
            String className = explicitActivity.startsWith(".")
                    ? targetPackage + explicitActivity
                    : explicitActivity;
            component = new ComponentName(targetPackage, className);
            discovery = buildExplicitIntent(spec);
            discovery.setComponent(component);
        } else {
            discovery = resolveTargetIntent(targetPackage, spec);
            if (discovery == null) {
                Log.i(LOG_TAG, TagSpec.eventError(
                        spec.id.isEmpty() ? fallbackId : spec.id,
                        "no activity in " + targetPackage + " handles NFC intents"));
                return;
            }
            component = discovery.getComponent();
        }

        discovery.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_SINGLE_TOP);
        discovery.putExtra(NfcAdapter.EXTRA_TAG, tag);
        discovery.putExtra(NfcAdapter.EXTRA_ID, spec.uid);
        if (spec.ndefMessage != null) {
            discovery.putExtra(NfcAdapter.EXTRA_NDEF_MESSAGES, new Parcelable[] { spec.ndefMessage });
        }

        startActivity(discovery);
        Log.i(LOG_TAG, TagSpec.eventDelivered(
                spec.id,
                component.getPackageName(),
                component.getClassName(),
                discovery.getAction()));
    }

    private Intent buildExplicitIntent(TagSpec spec) {
        Intent ndefIntent = buildNdefDiscoveryIntent(spec);
        if (ndefIntent != null) {
            return ndefIntent;
        }
        if (spec.techNames.length > 0) {
            return new Intent(NfcAdapter.ACTION_TECH_DISCOVERED);
        }
        return new Intent(NfcAdapter.ACTION_TAG_DISCOVERED);
    }

    private Intent resolveTargetIntent(String targetPackage, TagSpec spec) {
        PackageManager pm = getPackageManager();

        // 1. NDEF_DISCOVERED using the first record's MIME type or URI.
        Intent ndefIntent = buildNdefDiscoveryIntent(spec);
        if (ndefIntent != null) {
            ndefIntent.setPackage(targetPackage);
            ComponentName matched = firstExportedActivity(queryActivities(pm, ndefIntent, PackageManager.MATCH_DEFAULT_ONLY));
            if (matched != null) {
                ndefIntent.setComponent(matched);
                return ndefIntent;
            }
        }

        // 2. TECH_DISCOVERED matching an activity's <tech-list> metadata.
        Intent techIntent = new Intent(NfcAdapter.ACTION_TECH_DISCOVERED);
        techIntent.setPackage(targetPackage);
        List<ResolveInfo> techCandidates = queryActivities(
                pm, techIntent, PackageManager.MATCH_DEFAULT_ONLY | PackageManager.GET_META_DATA);
        for (ResolveInfo candidate : techCandidates) {
            ActivityInfo info = candidate.activityInfo;
            if (info != null && info.enabled && info.exported && matchesTechList(pm, info, spec.techNameSet)) {
                techIntent.setComponent(new ComponentName(info.packageName, info.name));
                return techIntent;
            }
        }

        // 3. TAG_DISCOVERED fallback.
        Intent tagIntent = new Intent(NfcAdapter.ACTION_TAG_DISCOVERED);
        tagIntent.setPackage(targetPackage);
        ComponentName tagMatch = firstExportedActivity(queryActivities(pm, tagIntent, PackageManager.MATCH_DEFAULT_ONLY));
        if (tagMatch != null) {
            tagIntent.setComponent(tagMatch);
            return tagIntent;
        }
        return null;
    }

    private static Intent buildNdefDiscoveryIntent(TagSpec spec) {
        if (spec.ndefMessage == null) {
            return null;
        }
        NdefRecord[] records = spec.ndefMessage.getRecords();
        if (records == null || records.length == 0) {
            return null;
        }
        NdefRecord first = records[0];
        String mime = first.toMimeType();
        Uri uri = first.toUri();
        if (mime == null && uri == null) {
            return null;
        }
        Intent intent = new Intent(NfcAdapter.ACTION_NDEF_DISCOVERED);
        if (mime != null) {
            intent.setType(mime);
        } else {
            intent.setData(uri);
        }
        return intent;
    }

    @SuppressWarnings("deprecation")
    private static List<ResolveInfo> queryActivities(PackageManager pm, Intent intent, int flags) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            return pm.queryIntentActivities(intent, PackageManager.ResolveInfoFlags.of(flags));
        }
        return pm.queryIntentActivities(intent, flags);
    }

    private static ComponentName firstExportedActivity(List<ResolveInfo> infos) {
        for (ResolveInfo ri : infos) {
            ActivityInfo info = ri.activityInfo;
            if (info != null && info.enabled && info.exported) {
                return new ComponentName(info.packageName, info.name);
            }
        }
        return null;
    }

    private static boolean matchesTechList(PackageManager pm, ActivityInfo info, Set<String> tagTechs) {
        XmlResourceParser parser = info.loadXmlMetaData(pm, NfcAdapter.ACTION_TECH_DISCOVERED);
        if (parser == null) {
            return false;
        }
        try {
            Set<String> currentList = null;
            int event = parser.getEventType();
            while (event != XmlPullParser.END_DOCUMENT) {
                if (event == XmlPullParser.START_TAG) {
                    String tagName = parser.getName();
                    if ("tech-list".equals(tagName)) {
                        currentList = new HashSet<>();
                    } else if ("tech".equals(tagName) && currentList != null) {
                        String tech = parser.nextText();
                        if (tech != null) {
                            tech = tech.trim();
                            if (!tech.isEmpty()) {
                                currentList.add(tech);
                            }
                        }
                    }
                } else if (event == XmlPullParser.END_TAG) {
                    if ("tech-list".equals(parser.getName()) && currentList != null) {
                        if (!currentList.isEmpty() && tagTechs.containsAll(currentList)) {
                            return true;
                        }
                        currentList = null;
                    }
                }
                event = parser.next();
            }
            return false;
        } catch (Exception e) {
            Log.d(LOG_TAG, "Failed reading tech metadata for " + info.name + ": " + e.getMessage());
            return false;
        } finally {
            parser.close();
        }
    }

    private static Tag buildTag(TagSpec spec) {
        Bundle[] extras = buildTechExtras(spec);
        byte[] expectedNdefBytes = spec.ndefMessage != null ? spec.ndefMessage.toByteArray() : null;
        boolean hasNdefTech = spec.hasTech(TagSpec.TECH_NDEF);

        IllegalStateException unsupported = new IllegalStateException(
                "No supported Tag parcel layout on API " + Build.VERSION.SDK_INT);
        boolean[] layouts = new boolean[] { true, false };
        for (boolean hasCookie : layouts) {
            String layout = hasCookie ? "with cookie" : "without cookie";
            Parcel parcel = Parcel.obtain();
            Parcel roundTrip = Parcel.obtain();
            try {
                // Tag writes explicit array lengths before Parcel's own length-prefixed arrays.
                parcel.writeInt(spec.uid.length);
                parcel.writeByteArray(spec.uid);
                parcel.writeInt(spec.techCodes.length);
                parcel.writeIntArray(spec.techCodes);
                parcel.writeTypedArray(extras, 0);
                parcel.writeInt(SERVICE_HANDLE);
                if (hasCookie) {
                    parcel.writeLong(COOKIE);
                }
                parcel.writeInt(IS_MOCK);

                parcel.setDataPosition(0);
                Tag tag = Tag.CREATOR.createFromParcel(parcel);
                if (parcel.dataAvail() != 0) {
                    throw new IllegalStateException(
                            "Tag.CREATOR left " + parcel.dataAvail() + " unread bytes");
                }
                tag.writeToParcel(roundTrip, 0);
                if (!Arrays.equals(parcel.marshall(), roundTrip.marshall())) {
                    throw new IllegalStateException("Tag round trip changed bytes");
                }
                if (!Arrays.equals(spec.uid, tag.getId())) {
                    throw new IllegalStateException("UID mismatch");
                }
                if (!Arrays.equals(spec.techNames, tag.getTechList())) {
                    throw new IllegalStateException("Technology list mismatch");
                }
                if (hasNdefTech) {
                    Ndef ndef = Ndef.get(tag);
                    if (ndef == null) {
                        throw new IllegalStateException("Ndef.get(tag) returned null");
                    }
                    NdefMessage cached = ndef.getCachedNdefMessage();
                    if (expectedNdefBytes == null) {
                        if (cached != null) {
                            throw new IllegalStateException("Expected blank cached NDEF");
                        }
                    } else if (cached == null || !Arrays.equals(expectedNdefBytes, cached.toByteArray())) {
                        throw new IllegalStateException("Cached NDEF mismatch");
                    }
                }
                Log.d(LOG_TAG, "Accepted Tag parcel layout " + layout);
                return tag;
            } catch (Exception e) {
                Log.d(LOG_TAG, "Rejected Tag parcel layout " + layout + ": " + e.getMessage());
                unsupported.addSuppressed(e);
            } finally {
                roundTrip.recycle();
                parcel.recycle();
            }
        }
        throw unsupported;
    }

    private static Bundle[] buildTechExtras(TagSpec spec) {
        boolean hasIsoDep = spec.hasTech(TagSpec.TECH_ISO_DEP);
        boolean hasNfcA = spec.hasTech(TagSpec.TECH_NFC_A);
        boolean hasNfcB = spec.hasTech(TagSpec.TECH_NFC_B);
        boolean hasUltralight = spec.hasTech(TagSpec.TECH_MIFARE_ULTRALIGHT);

        Bundle[] extras = new Bundle[spec.techCodes.length];
        for (int i = 0; i < spec.techCodes.length; i++) {
            Bundle b = new Bundle();
            switch (spec.techCodes[i]) {
                case TagSpec.TECH_NFC_A:
                    b.putShort("sak", (short) (hasIsoDep ? 0x20 : 0x00));
                    b.putByteArray("atqa", new byte[] { 0x04, 0x00 });
                    break;
                case TagSpec.TECH_NFC_B:
                    b.putByteArray("appdata", new byte[] { 0, 0, 0, 0 });
                    b.putByteArray("protinfo", new byte[] { 0, 0, 0 });
                    break;
                case TagSpec.TECH_ISO_DEP:
                    if (hasNfcB && !hasNfcA) {
                        b.putByteArray("hiLayerResp", new byte[0]);
                    } else {
                        b.putByteArray("histbytes", new byte[0]);
                    }
                    break;
                case TagSpec.TECH_NFC_F:
                    b.putByteArray("systemcode", new byte[] { 0, 0 });
                    b.putByteArray("pmm", new byte[8]);
                    break;
                case TagSpec.TECH_NFC_V:
                    b.putByte("respflags", (byte) 0);
                    b.putByte("dsfid", (byte) 0);
                    break;
                case TagSpec.TECH_NDEF:
                    if (spec.ndefMessage != null) {
                        b.putParcelable("ndefmsg", spec.ndefMessage);
                    }
                    b.putInt("ndefmaxlength", spec.maxSize - 2);
                    b.putInt("ndefcardstate", spec.writable ? NDEF_MODE_READ_WRITE : NDEF_MODE_READ_ONLY);
                    b.putInt("ndeftype", hasIsoDep ? NDEF_TYPE_4 : (hasUltralight ? NDEF_TYPE_2 : NDEF_TYPE_4));
                    break;
                default:
                    break;
            }
            extras[i] = b;
        }
        return extras;
    }
}
