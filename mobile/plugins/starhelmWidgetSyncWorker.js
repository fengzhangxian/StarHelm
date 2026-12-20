// Native Android WorkManager + React Native HeadlessJS background sync worker
// Keeps all 4 StarHelm Android Home Screen Widgets fresh automatically without opening MainActivity!
'use strict';

const WIDGET_SYNC_WORKER_KT = `package dev.starhelm.mobile.widget

import android.content.Context
import android.os.Handler
import android.os.Looper
import android.util.Log
import androidx.work.Constraints
import androidx.work.Data
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.Worker
import androidx.work.WorkerParameters
import com.facebook.react.ReactApplication
import com.facebook.react.ReactInstanceEventListener
import com.facebook.react.bridge.Arguments
import com.facebook.react.bridge.ReactContext
import com.facebook.react.jstasks.HeadlessJsTaskConfig
import com.facebook.react.jstasks.HeadlessJsTaskContext
import com.facebook.react.jstasks.HeadlessJsTaskEventListener
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicReference

/**
 * Silent background sync scheduler for StarHelm Android Home Screen Widgets.
 * Uses Android Jetpack WorkManager (100% Android 12-16 / One UI safe, zero BackgroundServiceStartNotAllowedException).
 */
object StarHelmWidgetSyncScheduler {
    private const val TAG = "StarHelmWidgetSync"
    internal const val PREFS_NAME = "starhelm_widget_prefs"
    private const val KEY_LAST_TRIGGER_MS = "last_bg_sync_trigger_ms"
    internal const val KEY_SYNC_AGAIN = "bg_sync_again"
    internal const val KEY_SYNC_AGAIN_REASON = "bg_sync_again_reason"
    internal const val KEY_SYNC_AGAIN_REQUIRE_NET = "bg_sync_again_require_net"
    private const val PERIODIC_WORK_NAME = "starhelm_widget_periodic_sync"
    private const val IMMEDIATE_WORK_NAME = "starhelm_widget_sync_now"
    private const val IMMEDIATE_LOCAL_WORK_NAME = "starhelm_widget_sync_now_local"
    private const val PASSIVE_COOLDOWN_MS = 20_000L

    internal val syncLock = Any()
    internal val workerExecLock = Any()
    internal val isWorkerRunning = AtomicBoolean(false)

    fun schedulePeriodic(context: Context) {
        try {
            val constraints = Constraints.Builder()
                .setRequiredNetworkType(NetworkType.CONNECTED)
                .build()
            val req = PeriodicWorkRequestBuilder<StarHelmWidgetSyncWorker>(15, TimeUnit.MINUTES)
                .setConstraints(constraints)
                .setInputData(Data.Builder().putString("reason", "periodic").build())
                .build()
            WorkManager.getInstance(context.applicationContext).enqueueUniquePeriodicWork(
                PERIODIC_WORK_NAME,
                ExistingPeriodicWorkPolicy.KEEP,
                req
            )
        } catch (e: Exception) {
            Log.w(TAG, "schedulePeriodic failed", e)
        }
    }

    fun triggerImmediate(
        context: Context,
        reason: String,
        force: Boolean = false,
        requireNetwork: Boolean = true,
    ) {
        try {
            val appCtx = context.applicationContext
            val prefs = appCtx.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            val now = System.currentTimeMillis()
            if (!force) {
                val last = prefs.getLong(KEY_LAST_TRIGGER_MS, 0L)
                if (now - last < PASSIVE_COOLDOWN_MS) {
                    return
                }
            }

            val policy = synchronized(syncLock) {
                val prevSyncAgain = prefs.getBoolean(KEY_SYNC_AGAIN, false)
                val prevReqNet = prefs.getBoolean(KEY_SYNC_AGAIN_REQUIRE_NET, true)
                val effReqNet = if (prevSyncAgain) (prevReqNet && requireNetwork) else requireNetwork
                prefs.edit()
                    .putLong(KEY_LAST_TRIGGER_MS, now)
                    .putBoolean(KEY_SYNC_AGAIN, true)
                    .putString(KEY_SYNC_AGAIN_REASON, reason)
                    .putBoolean(KEY_SYNC_AGAIN_REQUIRE_NET, effReqNet)
                    .apply()
                // Never use REPLACE: rapid widget taps must NOT cancel an actively running drain/sync worker.
                // When already running, KEEP lets the active worker finish and re-check KEY_SYNC_AGAIN in finally;
                // when idle/finishing, APPEND_OR_REPLACE queues cleanly without aborting in-flight work.
                if (isWorkerRunning.get()) ExistingWorkPolicy.KEEP else ExistingWorkPolicy.APPEND_OR_REPLACE
            }

            val workName = if (requireNetwork) IMMEDIATE_WORK_NAME else IMMEDIATE_LOCAL_WORK_NAME
            val constraints = Constraints.Builder()
                .setRequiredNetworkType(if (requireNetwork) NetworkType.CONNECTED else NetworkType.NOT_REQUIRED)
                .build()
            val req = OneTimeWorkRequestBuilder<StarHelmWidgetSyncWorker>()
                .setConstraints(constraints)
                .setInputData(Data.Builder().putString("reason", reason).build())
                .build()
            WorkManager.getInstance(appCtx).enqueueUniqueWork(
                workName,
                policy,
                req
            )
        } catch (e: Exception) {
            Log.w(TAG, "triggerImmediate($reason) failed", e)
        }
    }

    internal fun enqueueFollowup(context: Context, reason: String, requireNetwork: Boolean = true) {
        try {
            val appCtx = context.applicationContext
            val workName = if (requireNetwork) IMMEDIATE_WORK_NAME else IMMEDIATE_LOCAL_WORK_NAME
            val policy = if (!requireNetwork && isWorkerRunning.get()) {
                ExistingWorkPolicy.KEEP
            } else {
                ExistingWorkPolicy.APPEND_OR_REPLACE
            }
            val constraints = Constraints.Builder()
                .setRequiredNetworkType(if (requireNetwork) NetworkType.CONNECTED else NetworkType.NOT_REQUIRED)
                .build()
            val req = OneTimeWorkRequestBuilder<StarHelmWidgetSyncWorker>()
                .setConstraints(constraints)
                .setInputData(Data.Builder().putString("reason", reason).build())
                .build()
            WorkManager.getInstance(appCtx).enqueueUniqueWork(
                workName,
                policy,
                req
            )
        } catch (e: Exception) {
            Log.w(TAG, "enqueueFollowup($reason) failed", e)
        }
    }
}

/**
 * WorkManager Worker that wakes the React Native JS runtime (both New Arch ReactHost & Legacy ReactInstanceManager)
 * and runs the registered HeadlessJS task \`StarHelmWidgetSyncTask\` to drain offline widget actions
 * and pull fresh snapshot data over E2EE LAN/Tailscale/Relay into all 4 home screen widgets.
 */
class StarHelmWidgetSyncWorker(
    appContext: Context,
    workerParams: WorkerParameters
) : Worker(appContext, workerParams) {

    companion object {
        private const val TAG = "StarHelmWidgetSync"
        private const val HEADLESS_TASK_NAME = "StarHelmWidgetSyncTask"
        private const val MAX_INLINE_PASSES = 3
    }

    override fun doWork(): Result {
        val initialReason = inputData.getString("reason") ?: "worker"
        val reactApp = applicationContext as? ReactApplication
            ?: return Result.success()

        return synchronized(StarHelmWidgetSyncScheduler.workerExecLock) {
            val prefs = applicationContext.getSharedPreferences(
                StarHelmWidgetSyncScheduler.PREFS_NAME,
                Context.MODE_PRIVATE
            )
            synchronized(StarHelmWidgetSyncScheduler.syncLock) {
                StarHelmWidgetSyncScheduler.isWorkerRunning.set(true)
            }

            val mainHandler = Handler(Looper.getMainLooper())
            val ctxRef = AtomicReference<ReactContext?>(null)
            val ctxLatch = CountDownLatch(1)
            val listenerCleanupRef = AtomicReference<(() -> Unit)?>(null)
            var shouldRetry = false

            try {
                mainHandler.post {
                    try {
                        // Prefer New Architecture ReactHost when available, falling back to Legacy ReactNativeHost
                        val reactHost = try { reactApp.reactHost } catch (_: Throwable) { null }
                        if (reactHost != null) {
                            val existing = reactHost.currentReactContext
                            if (existing != null) {
                                ctxRef.set(existing)
                                ctxLatch.countDown()
                            } else {
                                val listener = object : ReactInstanceEventListener {
                                    override fun onReactContextInitialized(context: ReactContext) {
                                        listenerCleanupRef.set(null)
                                        reactHost.removeReactInstanceEventListener(this)
                                        ctxRef.set(context)
                                        ctxLatch.countDown()
                                    }
                                }
                                listenerCleanupRef.set {
                                    try { reactHost.removeReactInstanceEventListener(listener) } catch (_: Throwable) {}
                                }
                                reactHost.addReactInstanceEventListener(listener)
                                reactHost.start()
                            }
                            return@post
                        }

                        val mgr = reactApp.reactNativeHost.reactInstanceManager
                        val existing = mgr.currentReactContext
                        if (existing != null) {
                            ctxRef.set(existing)
                            ctxLatch.countDown()
                        } else {
                            val listener = object : ReactInstanceEventListener {
                                override fun onReactContextInitialized(context: ReactContext) {
                                    listenerCleanupRef.set(null)
                                    mgr.removeReactInstanceEventListener(this)
                                    ctxRef.set(context)
                                    ctxLatch.countDown()
                                }
                            }
                            listenerCleanupRef.set {
                                try { mgr.removeReactInstanceEventListener(listener) } catch (_: Throwable) {}
                            }
                            mgr.addReactInstanceEventListener(listener)
                            if (!mgr.hasStartedCreatingInitialContext()) {
                                mgr.createReactContextInBackground()
                            }
                        }
                    } catch (t: Throwable) {
                        Log.w(TAG, "Failed to obtain ReactContext for widget sync ($initialReason)", t)
                        ctxLatch.countDown()
                    }
                }

                if (!ctxLatch.await(12, TimeUnit.SECONDS)) {
                    Log.w(TAG, "Timed out waiting for ReactContext ($initialReason); scheduling retry")
                    shouldRetry = true
                    return@synchronized Result.retry()
                }
                val reactContext = ctxRef.get()
                if (reactContext == null) {
                    shouldRetry = true
                    return@synchronized Result.retry()
                }

                // Clear KEY_SYNC_AGAIN only AFTER ReactContext is ready so failed boots never drop pending triggers
                synchronized(StarHelmWidgetSyncScheduler.syncLock) {
                    prefs.edit().putBoolean(StarHelmWidgetSyncScheduler.KEY_SYNC_AGAIN, false).apply()
                }

                var currentReason = initialReason
                var pass = 0
                while (pass < MAX_INLINE_PASSES) {
                    pass++
                    runHeadlessSyncPass(mainHandler, reactContext, currentReason)

                    var shouldLoop = false
                    synchronized(StarHelmWidgetSyncScheduler.syncLock) {
                        val syncAgain = prefs.getBoolean(StarHelmWidgetSyncScheduler.KEY_SYNC_AGAIN, false)
                        if (syncAgain && pass < MAX_INLINE_PASSES) {
                            currentReason = prefs.getString(
                                StarHelmWidgetSyncScheduler.KEY_SYNC_AGAIN_REASON,
                                "sync_again"
                            ) ?: "sync_again"
                            prefs.edit().putBoolean(StarHelmWidgetSyncScheduler.KEY_SYNC_AGAIN, false).apply()
                            shouldLoop = true
                        }
                    }
                    if (!shouldLoop) break
                }
                Result.success()
            } finally {
                listenerCleanupRef.getAndSet(null)?.let { cleanup ->
                    mainHandler.post { cleanup() }
                }
                var followupReason: String? = null
                var followupRequireNetwork = true
                synchronized(StarHelmWidgetSyncScheduler.syncLock) {
                    if (!shouldRetry && prefs.getBoolean(StarHelmWidgetSyncScheduler.KEY_SYNC_AGAIN, false)) {
                        followupReason = prefs.getString(
                            StarHelmWidgetSyncScheduler.KEY_SYNC_AGAIN_REASON,
                            "sync_again"
                        ) ?: "sync_again"
                        followupRequireNetwork = prefs.getBoolean(
                            StarHelmWidgetSyncScheduler.KEY_SYNC_AGAIN_REQUIRE_NET,
                            true
                        )
                        prefs.edit().putBoolean(StarHelmWidgetSyncScheduler.KEY_SYNC_AGAIN, false).apply()
                    }
                    StarHelmWidgetSyncScheduler.isWorkerRunning.set(false)
                }
                if (followupReason != null) {
                    StarHelmWidgetSyncScheduler.enqueueFollowup(
                        applicationContext,
                        followupReason!!,
                        followupRequireNetwork
                    )
                }
            }
        }
    }

    private fun runHeadlessSyncPass(mainHandler: Handler, reactContext: ReactContext, reason: String) {
        val doneLatch = CountDownLatch(1)
        val taskStateLock = Any()
        var activeTaskId = -1
        val finishedTaskIds = HashSet<Int>()
        val headlessCtx = HeadlessJsTaskContext.getInstance(reactContext)
        val taskListener = object : HeadlessJsTaskEventListener {
            override fun onHeadlessJsTaskStart(taskId: Int) {}
            override fun onHeadlessJsTaskFinish(taskId: Int) {
                val matched = synchronized(taskStateLock) {
                    finishedTaskIds.add(taskId)
                    activeTaskId != -1 && taskId == activeTaskId
                }
                if (matched) {
                    doneLatch.countDown()
                }
            }
        }

        mainHandler.post {
            try {
                headlessCtx.addTaskEventListener(taskListener)
                val data = Arguments.createMap().apply {
                    putString("reason", reason)
                }
                val config = HeadlessJsTaskConfig(
                    HEADLESS_TASK_NAME,
                    data,
                    65_000L,
                    true
                )
                val id = headlessCtx.startTask(config)
                val alreadyFinished = synchronized(taskStateLock) {
                    activeTaskId = id
                    finishedTaskIds.contains(id)
                }
                if (alreadyFinished) {
                    doneLatch.countDown()
                }
            } catch (t: Throwable) {
                Log.w(TAG, "HeadlessJsTask start failed ($reason)", t)
                doneLatch.countDown()
            }
        }

        try {
            doneLatch.await(68, TimeUnit.SECONDS)
        } finally {
            mainHandler.post {
                try {
                    headlessCtx.removeTaskEventListener(taskListener)
                } catch (_: Throwable) {}
            }
        }
    }
}
`;

const PUSH_SYNC_RECEIVER_KT = `package dev.starhelm.mobile.widget

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.util.Log
import org.json.JSONObject

/**
 * Passive, non-aborting FCM BroadcastReceiver that intercepts incoming StarHelm silent & alert pushes
 * even when the app is killed, immediately triggering StarHelmWidgetSyncWorker for 2-5s widget freshness.
 * Never aborts or modifies the broadcast so expo-notifications / FirebaseMessagingService remains unaffected.
 */
class StarHelmPushSyncReceiver : BroadcastReceiver() {
    companion object {
        private const val TAG = "StarHelmPushSync"
        private const val ACTION_C2DM_RECEIVE = "com.google.android.c2dm.intent.RECEIVE"
    }

    override fun onReceive(context: Context, intent: Intent?) {
        if (intent?.action != ACTION_C2DM_RECEIVE) return
        val extras = intent.extras ?: return
        try {
            var eventType = extras.getString("eventType")?.trim().orEmpty()
            var hostId = extras.getString("hostId")?.trim().orEmpty()
            var targetType = extras.getString("targetType")?.trim().orEmpty()
            var targetId = extras.getString("targetId")?.trim().orEmpty()
            var syncKey = extras.getString("syncKey")?.trim().orEmpty()
            var silentRaw = extras.get("silent")?.toString()?.trim()?.lowercase().orEmpty()
            val bodyStr = extras.getString("body")?.trim().orEmpty()

            // Expo Push alert payloads wrap custom data JSON inside extras.getString("body")
            if (bodyStr.startsWith("{")) {
                val bodyJson = try { JSONObject(bodyStr) } catch (_: Exception) { null }
                val nestedData = bodyJson?.optJSONObject("data")
                fun pickField(key: String): String {
                    val v1 = bodyJson?.optString(key, "")?.trim().orEmpty()
                    if (v1.isNotEmpty()) return v1
                    return nestedData?.optString(key, "")?.trim().orEmpty()
                }
                if (eventType.isEmpty()) eventType = pickField("eventType")
                if (hostId.isEmpty()) hostId = pickField("hostId")
                if (targetType.isEmpty()) targetType = pickField("targetType")
                if (targetId.isEmpty()) targetId = pickField("targetId")
                if (syncKey.isEmpty()) syncKey = pickField("syncKey")
                if (silentRaw.isEmpty()) silentRaw = pickField("silent").lowercase()
            }

            val isSilentSync = eventType == "widget_sync" || silentRaw == "true" || silentRaw == "1"
            val isStarHelmPush = isSilentSync ||
                eventType.isNotEmpty() ||
                hostId.isNotEmpty() ||
                targetType.isNotEmpty() ||
                targetId.isNotEmpty() ||
                syncKey.isNotEmpty() ||
                bodyStr.contains("starhelm", ignoreCase = true) ||
                bodyStr.contains("widget_sync", ignoreCase = true)

            if (!isStarHelmPush) {
                return
            }
            val reason = if (eventType.isNotEmpty()) "push_sync:$eventType" else "push_sync"
            Log.i(TAG, "Push received ($reason), triggering immediate widget sync")
            StarHelmWidgetSyncScheduler.triggerImmediate(context.applicationContext, reason, force = true)
        } catch (e: Exception) {
            Log.w(TAG, "Failed to handle push broadcast", e)
        }
    }
}
`;

module.exports = {
  WIDGET_SYNC_WORKER_KT,
  PUSH_SYNC_RECEIVER_KT,
};
