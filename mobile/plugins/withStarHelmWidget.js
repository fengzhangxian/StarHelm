// Expo Config Plugin: injects StarHelm's native Android Home Screen Widget (TickTick-inspired dark frosted checklist)
// with scrollable RemoteViews ListView, priority-colored square checkboxes, thread-safe offline completion queue,
// Android 14/15 BAL-compliant action trampolines, view switcher (Today / Review / All), and deep-link quick-add.
const fs = require('node:fs');
const path = require('node:path');

const WIDGET_BG_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#CC181A20" />
    <corners android:radius="20dp" />
    <stroke android:width="1dp" android:color="#1FFFFFFF" />
</shape>
`;

const makeCheckboxDrawable = (strokeColor, fillColor = '#00000000') => `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="${fillColor}" />
    <corners android:radius="5dp" />
    <stroke android:width="1.8dp" android:color="${strokeColor}" />
    <size android:width="18dp" android:height="18dp" />
</shape>
`;

const WIDGET_INFO_XML = `<?xml version="1.0" encoding="utf-8"?>
<appwidget-provider xmlns:android="http://schemas.android.com/apk/res/android"
    android:description="@string/widget_starhelm_description"
    android:initialLayout="@layout/widget_starhelm"
    android:minWidth="250dp"
    android:minHeight="180dp"
    android:minResizeWidth="180dp"
    android:minResizeHeight="120dp"
    android:targetCellWidth="4"
    android:targetCellHeight="3"
    android:resizeMode="horizontal|vertical"
    android:updatePeriodMillis="1800000"
    android:widgetCategory="home_screen" />
`;

const WIDGET_LAYOUT_XML = `<?xml version="1.0" encoding="utf-8"?>
<LinearLayout xmlns:android="http://schemas.android.com/apk/res/android"
    android:id="@+id/widget_root"
    android:layout_width="match_parent"
    android:layout_height="match_parent"
    android:background="@drawable/widget_starhelm_bg"
    android:orientation="vertical"
    android:paddingStart="14dp"
    android:paddingEnd="14dp"
    android:paddingTop="12dp"
    android:paddingBottom="10dp">

    <LinearLayout
        android:layout_width="match_parent"
        android:layout_height="34dp"
        android:gravity="center_vertical"
        android:orientation="horizontal"
        android:paddingBottom="4dp">

        <TextView
            android:id="@+id/widget_view_title"
            android:layout_width="0dp"
            android:layout_height="wrap_content"
            android:layout_weight="1"
            android:text="今天 ▾"
            android:textColor="#F2F4F8"
            android:textSize="17sp"
            android:textStyle="bold"
            android:singleLine="true" />

        <TextView
            android:id="@+id/widget_btn_add"
            android:layout_width="36dp"
            android:layout_height="34dp"
            android:gravity="center"
            android:text="+"
            android:textColor="#E2E6EE"
            android:textSize="22sp" />

        <TextView
            android:id="@+id/widget_btn_refresh"
            android:layout_width="32dp"
            android:layout_height="34dp"
            android:gravity="center"
            android:text="⋮"
            android:textColor="#C2C8D4"
            android:textSize="19sp" />
    </LinearLayout>

    <ListView
        android:id="@+id/widget_list"
        android:layout_width="match_parent"
        android:layout_height="0dp"
        android:layout_weight="1"
        android:divider="#14FFFFFF"
        android:dividerHeight="0.5dp"
        android:listSelector="@android:color/transparent"
        android:scrollbars="none" />

    <TextView
        android:id="@+id/widget_empty"
        android:layout_width="match_parent"
        android:layout_height="0dp"
        android:layout_weight="1"
        android:gravity="center"
        android:text="暂无待办 · 点右上角 + 快速添加"
        android:textColor="#8E95A4"
        android:textSize="13sp"
        android:visibility="gone" />
</LinearLayout>
`;

const WIDGET_ITEM_XML = `<?xml version="1.0" encoding="utf-8"?>
<LinearLayout xmlns:android="http://schemas.android.com/apk/res/android"
    android:id="@+id/widget_item_root"
    android:layout_width="match_parent"
    android:layout_height="44dp"
    android:gravity="center_vertical"
    android:orientation="horizontal"
    android:paddingStart="0dp"
    android:paddingEnd="2dp">

    <ImageView
        android:id="@+id/widget_item_cb"
        android:layout_width="38dp"
        android:layout_height="44dp"
        android:paddingStart="4dp"
        android:paddingEnd="10dp"
        android:paddingTop="13dp"
        android:paddingBottom="13dp"
        android:scaleType="centerInside"
        android:src="@drawable/widget_cb_p0"
        android:contentDescription="完成待办" />

    <TextView
        android:id="@+id/widget_item_title"
        android:layout_width="0dp"
        android:layout_height="wrap_content"
        android:layout_weight="1"
        android:layout_marginEnd="8dp"
        android:ellipsize="end"
        android:maxLines="1"
        android:textColor="#F0F2F6"
        android:textSize="14.5sp" />

    <TextView
        android:id="@+id/widget_item_due"
        android:layout_width="wrap_content"
        android:layout_height="wrap_content"
        android:singleLine="true"
        android:textColor="#8E95A4"
        android:textSize="12.5sp" />
</LinearLayout>
`;

const WIDGET_STORE_KT = `package dev.starhelm.mobile.widget

import android.content.Context
import org.json.JSONArray
import org.json.JSONObject

object StarHelmWidgetStore {
    private const val PREFS_NAME = "starhelm_widget_prefs"
    private const val KEY_TASKS = "tasks_json"
    private const val KEY_PENDING = "pending_actions_json"
    private const val KEY_VIEW = "current_view"

    private fun pendingCompletedIdsLocked(context: Context): Set<String> {
        val raw = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(KEY_PENDING, "[]") ?: "[]"
        val out = HashSet<String>()
        try {
            val arr = JSONArray(raw)
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                if (obj.optString("action") == "complete") {
                    val tid = obj.optString("taskId")
                    if (tid.isNotBlank()) out.add(tid)
                }
            }
        } catch (_: Exception) {
        }
        return out
    }

    @Synchronized
    fun saveTasksJson(context: Context, json: String) {
        val pendingDone = pendingCompletedIdsLocked(context)
        val finalJson = if (pendingDone.isEmpty()) {
            json
        } else {
            try {
                val arr = JSONArray(json)
                val next = JSONArray()
                for (i in 0 until arr.length()) {
                    val obj = arr.optJSONObject(i) ?: continue
                    if (pendingDone.contains(obj.optString("id"))) {
                        obj.put("status", "done")
                    }
                    next.put(obj)
                }
                next.toString()
            } catch (_: Exception) {
                json
            }
        }
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putString(KEY_TASKS, finalJson)
            .apply()
    }

    @Synchronized
    fun loadTasksJson(context: Context): String {
        return context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(KEY_TASKS, "[]") ?: "[]"
    }

    @Synchronized
    fun getPendingCompletedIds(context: Context): Set<String> {
        return pendingCompletedIdsLocked(context)
    }

    @Synchronized
    fun getCurrentView(context: Context): String {
        return context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(KEY_VIEW, "today") ?: "today"
    }

    @Synchronized
    fun cycleView(context: Context): String {
        val next = when (getCurrentView(context)) {
            "today" -> "review"
            "review" -> "all"
            else -> "today"
        }
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putString(KEY_VIEW, next)
            .apply()
        return next
    }

    fun viewDisplayLabel(view: String): String {
        return when (view) {
            "review" -> "待验收 ▾"
            "all" -> "全部待办 ▾"
            else -> "今天 ▾"
        }
    }

    @Synchronized
    fun markTaskCompletedOffline(context: Context, taskId: String) {
        if (taskId.isBlank()) return
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        val rawTasks = prefs.getString(KEY_TASKS, "[]") ?: "[]"
        try {
            val arr = JSONArray(rawTasks)
            val next = JSONArray()
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                if (obj.optString("id") == taskId) {
                    obj.put("status", "done")
                }
                next.put(obj)
            }
            val rawPending = prefs.getString(KEY_PENDING, "[]") ?: "[]"
            val pending = try { JSONArray(rawPending) } catch (_: Exception) { JSONArray() }
            var exists = false
            for (i in 0 until pending.length()) {
                val p = pending.optJSONObject(i) ?: continue
                if (p.optString("taskId") == taskId && p.optString("action") == "complete") {
                    exists = true
                    break
                }
            }
            if (!exists) {
                val entry = JSONObject()
                entry.put("taskId", taskId)
                entry.put("action", "complete")
                entry.put("at", System.currentTimeMillis())
                pending.put(entry)
            }
            prefs.edit()
                .putString(KEY_TASKS, next.toString())
                .putString(KEY_PENDING, pending.toString())
                .apply()
        } catch (_: Exception) {
        }
    }

    @Synchronized
    fun getPendingActionsJson(context: Context): String {
        return context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(KEY_PENDING, "[]") ?: "[]"
    }

    @Synchronized
    fun removePendingActions(context: Context, taskIdsJson: String) {
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        try {
            val toRemove = HashSet<String>()
            val rmArr = JSONArray(taskIdsJson)
            for (i in 0 until rmArr.length()) {
                val s = rmArr.optString(i)
                if (s.isNotBlank()) toRemove.add(s)
            }
            if (toRemove.isEmpty()) return
            val curArr = JSONArray(prefs.getString(KEY_PENDING, "[]") ?: "[]")
            val kept = JSONArray()
            for (i in 0 until curArr.length()) {
                val obj = curArr.optJSONObject(i) ?: continue
                if (!toRemove.contains(obj.optString("taskId"))) {
                    kept.put(obj)
                }
            }
            prefs.edit().putString(KEY_PENDING, kept.toString()).apply()
        } catch (_: Exception) {
        }
    }

    @Synchronized
    fun clearPendingActions(context: Context) {
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putString(KEY_PENDING, "[]")
            .apply()
    }
}
`;

const WIDGET_ACTION_ACTIVITY_KT = `package dev.starhelm.mobile.widget

import android.app.Activity
import android.content.Intent
import android.net.Uri
import android.os.Bundle

/**
 * Transparent no-history trampoline Activity launched directly from AppWidget PendingIntent.getActivity
 * so Android 14/15 Background Activity Launch (BAL) hardening never blocks widget item taps.
 */
class StarHelmWidgetActionActivity : Activity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val itemAction = intent?.getStringExtra(StarHelmWidgetProvider.EXTRA_ITEM_ACTION) ?: "open"
        val taskId = intent?.getStringExtra(StarHelmWidgetProvider.EXTRA_TASK_ID) ?: ""
        if (itemAction == "toggle" && taskId.isNotBlank()) {
            StarHelmWidgetStore.markTaskCompletedOffline(applicationContext, taskId)
            StarHelmWidgetProvider.updateAllWidgets(applicationContext)
        } else if (taskId.isNotBlank()) {
            val openIntent = Intent(Intent.ACTION_VIEW, Uri.parse("starhelm://task/" + Uri.encode(taskId))).apply {
                setPackage(packageName)
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
            }
            try {
                startActivity(openIntent)
            } catch (_: Exception) {
            }
        }
        finish()
    }
}
`;

const WIDGET_PROVIDER_KT = `package dev.starhelm.mobile.widget

import android.app.ActivityOptions
import android.app.PendingIntent
import android.appwidget.AppWidgetManager
import android.appwidget.AppWidgetProvider
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.widget.RemoteViews
import dev.starhelm.mobile.R

class StarHelmWidgetProvider : AppWidgetProvider() {

    companion object {
        const val ACTION_SWITCH_VIEW = "dev.starhelm.mobile.widget.ACTION_SWITCH_VIEW"
        const val EXTRA_ITEM_ACTION = "item_action"
        const val EXTRA_TASK_ID = "task_id"

        fun updateAllWidgets(context: Context) {
            val mgr = AppWidgetManager.getInstance(context)
            val cn = ComponentName(context, StarHelmWidgetProvider::class.java)
            val ids = mgr.getAppWidgetIds(cn)
            if (ids.isEmpty()) return
            for (id in ids) {
                updateAppWidget(context, mgr, id)
            }
            mgr.notifyAppWidgetViewDataChanged(ids, R.id.widget_list)
        }

        private fun mutableFlags(): Int {
            return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_MUTABLE
            } else {
                PendingIntent.FLAG_UPDATE_CURRENT
            }
        }

        private fun immutableFlags(): Int {
            return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.M) {
                PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
            } else {
                PendingIntent.FLAG_UPDATE_CURRENT
            }
        }

        private fun balOptionsBundle(): Bundle? {
            return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
                ActivityOptions.makeBasic()
                    .setPendingIntentBackgroundActivityStartMode(
                        ActivityOptions.MODE_BACKGROUND_ACTIVITY_START_ALLOWED
                    )
                    .toBundle()
            } else {
                null
            }
        }

        private fun activityPendingIntent(context: Context, reqCode: Int, intent: Intent, flags: Int): PendingIntent {
            val opts = balOptionsBundle()
            return if (opts != null && Build.VERSION.SDK_INT >= Build.VERSION_CODES.JELLY_BEAN) {
                PendingIntent.getActivity(context, reqCode, intent, flags, opts)
            } else {
                PendingIntent.getActivity(context, reqCode, intent, flags)
            }
        }

        fun updateAppWidget(context: Context, mgr: AppWidgetManager, appWidgetId: Int) {
            val views = RemoteViews(context.packageName, R.layout.widget_starhelm)
            val curView = StarHelmWidgetStore.getCurrentView(context)
            views.setTextViewText(R.id.widget_view_title, StarHelmWidgetStore.viewDisplayLabel(curView))

            // View switcher header click (explicit broadcast, no BAL needed)
            val switchIntent = Intent(context, StarHelmWidgetProvider::class.java).apply {
                action = ACTION_SWITCH_VIEW
            }
            val switchPi = PendingIntent.getBroadcast(context, 101, switchIntent, immutableFlags())
            views.setOnClickPendingIntent(R.id.widget_view_title, switchPi)

            // Quick-add (+) launches StarHelm directly into AI Quick-Add sheet (BAL-safe on API 34+)
            val addIntent = Intent(Intent.ACTION_VIEW, Uri.parse("starhelm://quick-add")).apply {
                setPackage(context.packageName)
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
            }
            views.setOnClickPendingIntent(R.id.widget_btn_add, activityPendingIntent(context, 102, addIntent, immutableFlags()))

            // More/Open button launches StarHelm tasks directly (BAL-safe on API 34+)
            val openTasksIntent = Intent(Intent.ACTION_VIEW, Uri.parse("starhelm://tasks")).apply {
                setPackage(context.packageName)
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
            }
            views.setOnClickPendingIntent(R.id.widget_btn_refresh, activityPendingIntent(context, 103, openTasksIntent, immutableFlags()))

            // Bind scrollable ListView adapter
            val serviceIntent = Intent(context, StarHelmWidgetService::class.java).apply {
                putExtra(AppWidgetManager.EXTRA_APPWIDGET_ID, appWidgetId)
                data = Uri.parse(toUri(Intent.URI_INTENT_SCHEME))
            }
            @Suppress("DEPRECATION")
            views.setRemoteAdapter(R.id.widget_list, serviceIntent)
            views.setEmptyView(R.id.widget_list, R.id.widget_empty)

            // Collection item click template via dedicated NoDisplay Activity (BAL-safe on Android 14/15)
            val itemTemplate = Intent(context, StarHelmWidgetActionActivity::class.java).apply {
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
            }
            views.setPendingIntentTemplate(
                R.id.widget_list,
                activityPendingIntent(context, 104, itemTemplate, mutableFlags())
            )

            mgr.updateAppWidget(appWidgetId, views)
        }
    }

    override fun onUpdate(context: Context, appWidgetManager: AppWidgetManager, appWidgetIds: IntArray) {
        for (appWidgetId in appWidgetIds) {
            updateAppWidget(context, appWidgetManager, appWidgetId)
        }
        appWidgetManager.notifyAppWidgetViewDataChanged(appWidgetIds, R.id.widget_list)
    }

    override fun onReceive(context: Context, intent: Intent) {
        super.onReceive(context, intent)
        if (intent.action == ACTION_SWITCH_VIEW) {
            StarHelmWidgetStore.cycleView(context)
            updateAllWidgets(context)
        }
    }
}
`;

const WIDGET_SERVICE_KT = `package dev.starhelm.mobile.widget

import android.content.Context
import android.content.Intent
import android.graphics.Color
import android.widget.RemoteViews
import android.widget.RemoteViewsService
import dev.starhelm.mobile.R
import org.json.JSONArray
import org.json.JSONObject

data class WidgetTaskItem(
    val id: String,
    val title: String,
    val status: String,
    val priority: Int,
    val dueLabel: String,
    val overdue: Boolean,
    val isToday: Boolean,
)

class StarHelmWidgetService : RemoteViewsService() {
    override fun onGetViewFactory(intent: Intent): RemoteViewsFactory {
        return StarHelmWidgetFactory(applicationContext)
    }
}

private class StarHelmWidgetFactory(private val context: Context) : RemoteViewsService.RemoteViewsFactory {
    @Volatile
    private var items: List<WidgetTaskItem> = emptyList()

    override fun onCreate() {}

    override fun onDataSetChanged() {
        val next = ArrayList<WidgetTaskItem>()
        val view = StarHelmWidgetStore.getCurrentView(context)
        val raw = StarHelmWidgetStore.loadTasksJson(context)
        val pendingDone = StarHelmWidgetStore.getPendingCompletedIds(context)
        try {
            val arr = JSONArray(raw)
            for (i in 0 until arr.length()) {
                val obj: JSONObject = arr.optJSONObject(i) ?: continue
                val tid = obj.optString("id", "")
                val status = obj.optString("status", "inbox")
                if (tid.isBlank() || pendingDone.contains(tid)) continue
                if (status == "done" || status == "cancelled" || status == "archived" || status == "shelved") {
                    continue
                }
                val overdue = obj.optBoolean("overdue", false)
                val isToday = obj.optBoolean("isToday", true)
                val keep = when (view) {
                    "review" -> status == "review" || status == "needs_me"
                    "all" -> true
                    else -> overdue || isToday || status == "running" || status == "needs_me" || status == "review"
                }
                if (!keep) continue
                next.add(
                    WidgetTaskItem(
                        id = tid,
                        title = obj.optString("title", ""),
                        status = status,
                        priority = obj.optInt("priority", 0),
                        dueLabel = obj.optString("dueLabel", ""),
                        overdue = overdue,
                        isToday = isToday,
                    )
                )
            }
            next.sortWith(compareByDescending<WidgetTaskItem> { it.overdue }.thenByDescending { it.priority })
        } catch (_: Exception) {
        }
        items = next
    }

    override fun onDestroy() {
        items = emptyList()
    }

    override fun getCount(): Int = items.size

    override fun getViewAt(position: Int): RemoteViews {
        val snap = items
        val rv = RemoteViews(context.packageName, R.layout.widget_starhelm_item)
        if (position < 0 || position >= snap.size) return rv
        val item = snap[position]
        rv.setTextViewText(R.id.widget_item_title, item.title)
        rv.setTextViewText(R.id.widget_item_due, item.dueLabel)
        rv.setTextColor(
            R.id.widget_item_due,
            if (item.overdue) Color.parseColor("#EF5B5B") else Color.parseColor("#8E95A4")
        )
        val cbRes = when {
            item.priority >= 5 -> R.drawable.widget_cb_p5
            item.priority >= 3 -> R.drawable.widget_cb_p3
            item.priority >= 1 -> R.drawable.widget_cb_p1
            else -> R.drawable.widget_cb_p0
        }
        rv.setImageViewResource(R.id.widget_item_cb, cbRes)

        val openFill = Intent().apply {
            putExtra(StarHelmWidgetProvider.EXTRA_ITEM_ACTION, "open")
            putExtra(StarHelmWidgetProvider.EXTRA_TASK_ID, item.id)
        }
        rv.setOnClickFillInIntent(R.id.widget_item_root, openFill)

        val toggleFill = Intent().apply {
            putExtra(StarHelmWidgetProvider.EXTRA_ITEM_ACTION, "toggle")
            putExtra(StarHelmWidgetProvider.EXTRA_TASK_ID, item.id)
        }
        rv.setOnClickFillInIntent(R.id.widget_item_cb, toggleFill)
        return rv
    }

    override fun getLoadingView(): RemoteViews? = null
    override fun getViewTypeCount(): Int = 1
    override fun getItemId(position: Int): Long = position.toLong()
    override fun hasStableIds(): Boolean = false
}
`;

const WIDGET_BRIDGE_MODULE_KT = `package dev.starhelm.mobile.widget

import com.facebook.react.bridge.Promise
import com.facebook.react.bridge.ReactApplicationContext
import com.facebook.react.bridge.ReactContextBaseJavaModule
import com.facebook.react.bridge.ReactMethod

class StarHelmWidgetBridgeModule(private val reactCtx: ReactApplicationContext) :
    ReactContextBaseJavaModule(reactCtx) {

    override fun getName(): String = "StarHelmWidgetBridge"

    @ReactMethod
    fun updateTasks(tasksJson: String, promise: Promise) {
        try {
            StarHelmWidgetStore.saveTasksJson(reactCtx, tasksJson)
            StarHelmWidgetProvider.updateAllWidgets(reactCtx)
            promise.resolve(true)
        } catch (e: Exception) {
            promise.reject("WIDGET_UPDATE_ERR", e)
        }
    }

    @ReactMethod
    fun getPendingActions(promise: Promise) {
        try {
            promise.resolve(StarHelmWidgetStore.getPendingActionsJson(reactCtx))
        } catch (e: Exception) {
            promise.reject("WIDGET_READ_ERR", e)
        }
    }

    @ReactMethod
    fun removePendingActions(taskIdsJson: String, promise: Promise) {
        try {
            StarHelmWidgetStore.removePendingActions(reactCtx, taskIdsJson)
            promise.resolve(true)
        } catch (e: Exception) {
            promise.reject("WIDGET_REMOVE_ERR", e)
        }
    }

    @ReactMethod
    fun clearPendingActions(promise: Promise) {
        try {
            StarHelmWidgetStore.clearPendingActions(reactCtx)
            promise.resolve(true)
        } catch (e: Exception) {
            promise.reject("WIDGET_CLEAR_ERR", e)
        }
    }
}
`;

const WIDGET_BRIDGE_PACKAGE_KT = `package dev.starhelm.mobile.widget

import com.facebook.react.ReactPackage
import com.facebook.react.bridge.NativeModule
import com.facebook.react.bridge.ReactApplicationContext
import com.facebook.react.uimanager.ViewManager

class StarHelmWidgetBridgePackage : ReactPackage {
    override fun createNativeModules(reactContext: ReactApplicationContext): List<NativeModule> {
        return listOf(StarHelmWidgetBridgeModule(reactContext))
    }

    override fun createViewManagers(reactContext: ReactApplicationContext): List<ViewManager<*, *>> {
        return emptyList()
    }
}
`;

function writeAndroidWidgetFiles(platformProjectRoot) {
  const resDir = path.join(platformProjectRoot, 'app', 'src', 'main', 'res');
  const drawableDir = path.join(resDir, 'drawable');
  const layoutDir = path.join(resDir, 'layout');
  const xmlDir = path.join(resDir, 'xml');
  const ktDir = path.join(
    platformProjectRoot,
    'app',
    'src',
    'main',
    'java',
    'dev',
    'starhelm',
    'mobile',
    'widget',
  );

  for (const dir of [drawableDir, layoutDir, xmlDir, ktDir]) {
    fs.mkdirSync(dir, { recursive: true });
  }

  fs.writeFileSync(path.join(drawableDir, 'widget_starhelm_bg.xml'), WIDGET_BG_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_cb_p5.xml'), makeCheckboxDrawable('#E5534B'), 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_cb_p3.xml'), makeCheckboxDrawable('#E3A018'), 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_cb_p1.xml'), makeCheckboxDrawable('#4C8DFF'), 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_cb_p0.xml'), makeCheckboxDrawable('#59FFFFFF'), 'utf8');

  fs.writeFileSync(path.join(xmlDir, 'widget_starhelm_info.xml'), WIDGET_INFO_XML, 'utf8');
  fs.writeFileSync(path.join(layoutDir, 'widget_starhelm.xml'), WIDGET_LAYOUT_XML, 'utf8');
  fs.writeFileSync(path.join(layoutDir, 'widget_starhelm_item.xml'), WIDGET_ITEM_XML, 'utf8');

  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetStore.kt'), WIDGET_STORE_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetActionActivity.kt'), WIDGET_ACTION_ACTIVITY_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetProvider.kt'), WIDGET_PROVIDER_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetService.kt'), WIDGET_SERVICE_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetBridgeModule.kt'), WIDGET_BRIDGE_MODULE_KT, 'utf8');
  fs.writeFileSync(path.join(ktDir, 'StarHelmWidgetBridgePackage.kt'), WIDGET_BRIDGE_PACKAGE_KT, 'utf8');
}

function patchMainApplicationSource(src) {
  let out = String(src || '');
  const importLine = 'import dev.starhelm.mobile.widget.StarHelmWidgetBridgePackage';
  if (!out.includes(importLine)) {
    out = out.replace(/(package\s+[\w.]+\s*\r?\n)/, `$1${importLine}\n`);
  }
  if (!out.includes('StarHelmWidgetBridgePackage()')) {
    if (/val\s+packages\s*=\s*PackageList\(this\)\.packages/.test(out)) {
      out = out.replace(
        /(val\s+packages\s*=\s*PackageList\(this\)\.packages)/,
        '$1\n            packages.add(StarHelmWidgetBridgePackage())',
      );
    } else if (/PackageList\(this\)\.packages\.apply\s*\{/.test(out)) {
      out = out.replace(
        /(PackageList\(this\)\.packages\.apply\s*\{)/,
        '$1\n            add(StarHelmWidgetBridgePackage())',
      );
    } else if (/return\s+PackageList\(this\)\.packages/.test(out)) {
      out = out.replace(
        /return\s+PackageList\(this\)\.packages/,
        'return PackageList(this).packages.apply { add(StarHelmWidgetBridgePackage()) }',
      );
    } else {
      throw new Error('withStarHelmWidget: failed to locate PackageList(this).packages in MainApplication');
    }
  }
  return out;
}

function withStarHelmWidget(config) {
  let withAndroidManifest;
  let withDangerousMod;
  let withMainApplication;
  let withStringsXml;
  let AndroidConfig;
  try {
    ({
      withAndroidManifest,
      withDangerousMod,
      withMainApplication,
      withStringsXml,
      AndroidConfig,
    } = require('@expo/config-plugins'));
  } catch {
    return config;
  }

  config = withDangerousMod(config, [
    'android',
    async cfg => {
      writeAndroidWidgetFiles(cfg.modRequest.platformProjectRoot);
      return cfg;
    },
  ]);

  if (withStringsXml && AndroidConfig?.Strings?.setStringItem) {
    config = withStringsXml(config, cfg => {
      cfg.modResults = AndroidConfig.Strings.setStringItem(
        [
          {
            $: { name: 'widget_starhelm_description', translatable: 'false' },
            _: '星舵待办清单（支持桌面勾选、AI 快建与离线同步）',
          },
        ],
        cfg.modResults,
      );
      return cfg;
    });
  }

  config = withAndroidManifest(config, cfg => {
    const app = cfg.modResults.manifest.application?.[0];
    if (!app) return cfg;

    // 1. Exported AppWidgetProvider receiver (ONLY standard APPWIDGET_UPDATE in intent-filter to prevent spoofing)
    app.receiver = app.receiver || [];
    const hasReceiver = app.receiver.some(
      r => r?.$?.['android:name'] === '.widget.StarHelmWidgetProvider',
    );
    if (!hasReceiver) {
      app.receiver.push({
        $: {
          'android:name': '.widget.StarHelmWidgetProvider',
          'android:exported': 'true',
          'android:label': '星舵待办',
        },
        'intent-filter': [
          {
            action: [
              { $: { 'android:name': 'android.appwidget.action.APPWIDGET_UPDATE' } },
            ],
          },
        ],
        'meta-data': [
          {
            $: {
              'android:name': 'android.appwidget.provider',
              'android:resource': '@xml/widget_starhelm_info',
            },
          },
        ],
      });
    }

    // 2. Non-exported NoDisplay trampoline Activity for BAL-safe Android 14/15 widget clicks
    app.activity = app.activity || [];
    const hasActionActivity = app.activity.some(
      a => a?.$?.['android:name'] === '.widget.StarHelmWidgetActionActivity',
    );
    if (!hasActionActivity) {
      app.activity.push({
        $: {
          'android:name': '.widget.StarHelmWidgetActionActivity',
          'android:exported': 'false',
          'android:theme': '@android:style/Theme.NoDisplay',
          'android:excludeFromRecents': 'true',
          'android:noHistory': 'true',
          'android:taskAffinity': '',
        },
      });
    }

    // 3. RemoteViewsService for scrollable ListView
    app.service = app.service || [];
    const hasService = app.service.some(
      s => s?.$?.['android:name'] === '.widget.StarHelmWidgetService',
    );
    if (!hasService) {
      app.service.push({
        $: {
          'android:name': '.widget.StarHelmWidgetService',
          'android:permission': 'android.permission.BIND_REMOTEVIEWS',
          'android:exported': 'false',
        },
      });
    }

    return cfg;
  });

  if (withMainApplication) {
    config = withMainApplication(config, cfg => {
      if (cfg.modResults?.contents) {
        cfg.modResults.contents = patchMainApplicationSource(cfg.modResults.contents);
      }
      return cfg;
    });
  }

  return config;
}

withStarHelmWidget.writeAndroidWidgetFiles = writeAndroidWidgetFiles;
withStarHelmWidget.patchMainApplicationSource = patchMainApplicationSource;

module.exports = withStarHelmWidget;
