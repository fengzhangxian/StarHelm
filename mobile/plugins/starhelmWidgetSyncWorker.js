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
import java.util.concurrent.atomic.AtomicReference

/**
 * Silent background sync scheduler for StarHelm Android Home Screen Widgets.
 * Uses Android Jetpack WorkManager (100% Android 12-16 / One UI safe, zero BackgroundServiceStartNotAllowedException).
 */
object StarHelmWidgetSyncScheduler {
    private const val TAG = "StarHelmWidgetSync"
    private const val PREFS_NAME = "starhelm_widget_prefs"
    private const val KEY_LAST_TRIGGER_MS = "last_bg_sync_trigger_ms"
    private const val PERIODIC_WORK_NAME = "starhelm_widget_periodic_sync"
    private const val IMMEDIATE_WORK_NAME = "starhelm_widget_sync_now"
    private const val PASSIVE_COOLDOWN_MS = 90_000L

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

    fun triggerImmediate(context: Context, reason: String, force: Boolean = false) {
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
            prefs.edit().putLong(KEY_LAST_TRIGGER_MS, now).apply()

            val constraints = Constraints.Builder()
                .setRequiredNetworkType(NetworkType.CONNECTED)
                .build()
            val req = OneTimeWorkRequestBuilder<StarHelmWidgetSyncWorker>()
                .setConstraints(constraints)
                .setInputData(Data.Builder().putString("reason", reason).build())
                .build()
            WorkManager.getInstance(appCtx).enqueueUniqueWork(
                IMMEDIATE_WORK_NAME,
                ExistingWorkPolicy.REPLACE,
                req
            )
        } catch (e: Exception) {
            Log.w(TAG, "triggerImmediate($reason) failed", e)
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
    }

    override fun doWork(): Result {
        val reason = inputData.getString("reason") ?: "worker"
        val reactApp = applicationContext as? ReactApplication
            ?: return Result.success()

        val mainHandler = Handler(Looper.getMainLooper())
        val ctxRef = AtomicReference<ReactContext?>(null)
        val ctxLatch = CountDownLatch(1)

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
                                reactHost.removeReactInstanceEventListener(this)
                                ctxRef.set(context)
                                ctxLatch.countDown()
                            }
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
                            mgr.removeReactInstanceEventListener(this)
                            ctxRef.set(context)
                            ctxLatch.countDown()
                        }
                    }
                    mgr.addReactInstanceEventListener(listener)
                    if (!mgr.hasStartedCreatingInitialContext()) {
                        mgr.createReactContextInBackground()
                    }
                }
            } catch (t: Throwable) {
                Log.w(TAG, "Failed to obtain ReactContext for widget sync ($reason)", t)
                ctxLatch.countDown()
            }
        }

        if (!ctxLatch.await(12, TimeUnit.SECONDS)) {
            Log.w(TAG, "Timed out waiting for ReactContext ($reason)")
            return Result.success()
        }
        val reactContext = ctxRef.get() ?: return Result.success()

        val doneLatch = CountDownLatch(1)
        val taskIdRef = AtomicReference<Int>(-1)
        val headlessCtx = HeadlessJsTaskContext.getInstance(reactContext)
        val taskListener = object : HeadlessJsTaskEventListener {
            override fun onHeadlessJsTaskStart(taskId: Int) {}
            override fun onHeadlessJsTaskFinish(taskId: Int) {
                if (taskId == taskIdRef.get()) {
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
                    22_000L,
                    true
                )
                val id = headlessCtx.startTask(config)
                taskIdRef.set(id)
            } catch (t: Throwable) {
                Log.w(TAG, "HeadlessJsTask start failed ($reason)", t)
                doneLatch.countDown()
            }
        }

        try {
            doneLatch.await(25, TimeUnit.SECONDS)
        } finally {
            mainHandler.post {
                try {
                    headlessCtx.removeTaskEventListener(taskListener)
                } catch (_: Throwable) {}
            }
        }
        return Result.success()
    }
}
`;

module.exports = {
  WIDGET_SYNC_WORKER_KT,
};
