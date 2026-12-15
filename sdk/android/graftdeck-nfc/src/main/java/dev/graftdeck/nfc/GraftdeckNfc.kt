package dev.graftdeck.nfc

import android.annotation.SuppressLint
import android.app.Activity
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.content.pm.ApplicationInfo
import android.nfc.NfcAdapter
import android.os.Build
import android.os.Bundle
import android.util.Log
import java.util.IdentityHashMap
import java.util.concurrent.Executors

object GraftdeckNfc {
    const val ACTION_TAG = "dev.graftdeck.nfc.TAG"
    const val ACTION_REMOVE = "dev.graftdeck.nfc.REMOVE"
    const val EXTRA_TAG = "tag"
    const val EXTRA_ID = "id"
    const val LOG_TAG = "GraftdeckNFC"
    const val DEFAULT_READER_FLAGS =
        NfcAdapter.FLAG_READER_NFC_A or
            NfcAdapter.FLAG_READER_NFC_B or
            NfcAdapter.FLAG_READER_NFC_F or
            NfcAdapter.FLAG_READER_NFC_V

    fun interface TagCallback {
        fun onTagDiscovered(tag: NfcTagHandle)
    }

    private class Registration(
        val appContext: Context,
        var receiver: BroadcastReceiver? = null,
        var activeHandle: FakeNfcTagHandle? = null,
    )

    private val lock = Any()
    private val registrations = IdentityHashMap<Activity, Registration>()
    private val callbackExecutor = Executors.newSingleThreadExecutor { runnable ->
        Thread(runnable, "graftdeck-nfc-reader").apply { isDaemon = true }
    }

    @JvmOverloads
    fun enableReaderMode(
        activity: Activity,
        flags: Int,
        callback: TagCallback,
        extras: Bundle? = null,
    ) {
        NfcAdapter.getDefaultAdapter(activity)?.enableReaderMode(
            activity,
            { tag -> callback.onTagDiscovered(RealNfcTagHandle(tag)) },
            flags,
            extras,
        )

        if (!isDebuggable(activity)) return

        val appContext = activity.applicationContext
        val filter = IntentFilter().apply {
            addAction(ACTION_TAG)
            addAction(ACTION_REMOVE)
        }
        val registration = Registration(appContext)
        val receiver = object : BroadcastReceiver() {
            override fun onReceive(context: Context?, intent: Intent?) {
                if (intent == null) return
                when (intent.action) {
                    ACTION_TAG -> handleTagBroadcast(appContext, registration, callback, intent)
                    ACTION_REMOVE -> handleRemoveBroadcast(registration, intent)
                }
            }
        }
        registration.receiver = receiver

        synchronized(lock) {
            registrations.remove(activity)?.let(::unregisterLocked)
            registerReceiverCompat(appContext, receiver, filter)
            registrations[activity] = registration
        }
    }

    fun disableReaderMode(activity: Activity) {
        NfcAdapter.getDefaultAdapter(activity)?.disableReaderMode(activity)
        if (!isDebuggable(activity)) return
        synchronized(lock) {
            registrations.remove(activity)?.let(::unregisterLocked)
        }
    }

    fun isAvailable(context: Context): Boolean {
        if (isDebuggable(context)) {
            val hasReceiver = synchronized(lock) { registrations.isNotEmpty() }
            if (hasReceiver) return true
        }
        return NfcAdapter.getDefaultAdapter(context)?.isEnabled == true
    }

    private fun handleTagBroadcast(
        appContext: Context,
        registration: Registration,
        callback: TagCallback,
        intent: Intent,
    ) {
        val encoded = intent.getStringExtra(EXTRA_TAG)
        val fallbackId = TagSpec.extractIdBestEffort(encoded)
        val spec = try {
            if (encoded == null) throw IllegalArgumentException("Missing tag extra")
            TagSpec.parseBase64Url(encoded)
        } catch (e: Exception) {
            Log.i(LOG_TAG, TagSpec.eventError(fallbackId, e.message ?: e.javaClass.simpleName))
            return
        }

        val engine = Type4TagEngine(spec)
        val handle = FakeNfcTagHandle(spec, engine) { eventJson ->
            Log.i(LOG_TAG, eventJson)
        }

        synchronized(lock) {
            registration.activeHandle?.markRemoved()
            registration.activeHandle = handle
        }

        Log.i(LOG_TAG, TagSpec.eventLibrary(spec.id, appContext.packageName))

        callbackExecutor.execute {
            try {
                callback.onTagDiscovered(handle)
            } catch (e: Exception) {
                Log.i(LOG_TAG, TagSpec.eventError(spec.id, e.message ?: e.javaClass.simpleName))
            }
        }
    }

    private fun handleRemoveBroadcast(registration: Registration, intent: Intent) {
        val removeId = intent.getStringExtra(EXTRA_ID)
        synchronized(lock) {
            val active = registration.activeHandle ?: return
            if (removeId.isNullOrEmpty() || active.id == removeId) {
                active.markRemoved()
                registration.activeHandle = null
            }
        }
    }

    private fun unregisterLocked(reg: Registration) {
        reg.activeHandle?.markRemoved()
        reg.activeHandle = null
        reg.receiver?.let { r -> runCatching { reg.appContext.unregisterReceiver(r) } }
        reg.receiver = null
    }

    @SuppressLint("UnspecifiedRegisterReceiverFlag")
    private fun registerReceiverCompat(
        context: Context,
        receiver: BroadcastReceiver,
        filter: IntentFilter,
    ) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            context.registerReceiver(receiver, filter, Context.RECEIVER_EXPORTED)
        } else {
            context.registerReceiver(receiver, filter)
        }
    }

    private fun isDebuggable(context: Context): Boolean =
        (context.applicationInfo.flags and ApplicationInfo.FLAG_DEBUGGABLE) != 0
}
