// Expo Config Plugin: injects StarHelm's native Android Home Screen Widget (TickTick-aligned dark frosted checklist)
// with borderless translucent surface, crisp vector icons, API 31+ RemoteCollectionItems (Samsung freeze-proof)
// + RemoteViewsService fallback, priority-colored square checkboxes, thread-safe offline completion queue,
// Android 14/15/16 compliant click handling, view switcher (Today / Review / All), and deep-link quick-add.
const fs = require('node:fs');
const path = require('node:path');

const WIDGET_BG_XML = `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="#DF242529" />
    <corners android:radius="22dp" />
</shape>
`;

const makeCheckboxDrawable = (strokeColor, fillColor = '#00000000') => `<?xml version="1.0" encoding="utf-8"?>
<shape xmlns:android="http://schemas.android.com/apk/res/android" android:shape="rectangle">
    <solid android:color="${fillColor}" />
    <corners android:radius="4.5dp" />
    <stroke android:width="1.7dp" android:color="${strokeColor}" />
    <size android:width="18dp" android:height="18dp" />
</shape>
`;

const ICON_CHEVRON_XML = `<?xml version="1.0" encoding="utf-8"?>
<vector xmlns:android="http://schemas.android.com/apk/res/android"
    android:width="16dp"
    android:height="16dp"
    android:viewportWidth="16"
    android:viewportHeight="16">
    <path
        android:fillColor="#00000000"
        android:pathData="M4,6.2 L8,10.2 L12,6.2"
        android:strokeColor="#B4BAC7"
        android:strokeLineCap="round"
        android:strokeLineJoin="round"
        android:strokeWidth="1.7" />
</vector>
`;

const ICON_ADD_XML = `<?xml version="1.0" encoding="utf-8"?>
<vector xmlns:android="http://schemas.android.com/apk/res/android"
    android:width="22dp"
    android:height="22dp"
    android:viewportWidth="24"
    android:viewportHeight="24">
    <path
        android:fillColor="#00000000"
        android:pathData="M12,4.5 L12,19.5 M4.5,12 L19.5,12"
        android:strokeColor="#ECEFF5"
        android:strokeLineCap="round"
        android:strokeWidth="1.9" />
</vector>
`;

const ICON_MORE_XML = `<?xml version="1.0" encoding="utf-8"?>
<vector xmlns:android="http://schemas.android.com/apk/res/android"
    android:width="22dp"
    android:height="22dp"
    android:viewportWidth="24"
    android:viewportHeight="24">
    <path
        android:fillColor="#D4D9E3"
        android:pathData="M12,5 m-1.7,0 a1.7,1.7 0 1,0 3.4,0 a1.7,1.7 0 1,0 -3.4,0" />
    <path
        android:fillColor="#D4D9E3"
        android:pathData="M12,12 m-1.7,0 a1.7,1.7 0 1,0 3.4,0 a1.7,1.7 0 1,0 -3.4,0" />
    <path
        android:fillColor="#D4D9E3"
        android:pathData="M12,19 m-1.7,0 a1.7,1.7 0 1,0 3.4,0 a1.7,1.7 0 1,0 -3.4,0" />
</vector>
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
    android:paddingStart="15dp"
    android:paddingEnd="12dp"
    android:paddingTop="10dp"
    android:paddingBottom="6dp">

    <LinearLayout
        android:layout_width="match_parent"
        android:layout_height="38dp"
        android:gravity="center_vertical"
        android:orientation="horizontal"
        android:paddingBottom="4dp">

        <LinearLayout
            android:id="@+id/widget_view_switcher"
            android:layout_width="wrap_content"
            android:layout_height="match_parent"
            android:gravity="center_vertical"
            android:orientation="horizontal"
            android:paddingStart="0dp"
            android:paddingEnd="10dp">

            <TextView
                android:id="@+id/widget_view_title"
                android:layout_width="wrap_content"
                android:layout_height="wrap_content"
                android:singleLine="true"
                android:text="今天"
                android:textColor="#F5F7FA"
                android:textSize="19.5sp"
                android:textStyle="bold" />

            <ImageView
                android:id="@+id/widget_view_chevron"
                android:layout_width="16dp"
                android:layout_height="16dp"
                android:layout_marginStart="6dp"
                android:contentDescription="切换视图"
                android:scaleType="centerInside"
                android:src="@drawable/ic_widget_chevron" />
        </LinearLayout>

        <TextView
            android:id="@+id/widget_header_spacer"
            android:layout_width="0dp"
            android:layout_height="match_parent"
            android:layout_weight="1"
            android:text="" />

        <ImageView
            android:id="@+id/widget_btn_add"
            android:layout_width="36dp"
            android:layout_height="36dp"
            android:layout_marginEnd="2dp"
            android:contentDescription="快速添加待办"
            android:padding="7dp"
            android:scaleType="centerInside"
            android:src="@drawable/ic_widget_add" />

        <ImageView
            android:id="@+id/widget_btn_refresh"
            android:layout_width="28dp"
            android:layout_height="36dp"
            android:contentDescription="打开任务列表"
            android:paddingStart="4dp"
            android:paddingEnd="0dp"
            android:paddingTop="7dp"
            android:paddingBottom="7dp"
            android:scaleType="centerInside"
            android:src="@drawable/ic_widget_more" />
    </LinearLayout>

    <ListView
        android:id="@+id/widget_list"
        android:layout_width="match_parent"
        android:layout_height="0dp"
        android:layout_weight="1"
        android:divider="@null"
        android:dividerHeight="0dp"
        android:fadingEdgeLength="24dp"
        android:listSelector="@android:color/transparent"
        android:requiresFadingEdge="vertical"
        android:scrollbars="none" />

    <TextView
        android:id="@+id/widget_empty"
        android:layout_width="match_parent"
        android:layout_height="0dp"
        android:layout_weight="1"
        android:gravity="center"
        android:padding="12dp"
        android:text="暂无待办 · 点右上角 + 快速添加"
        android:textColor="#8E95A4"
        android:textSize="13.5sp"
        android:visibility="gone" />
</LinearLayout>
`;

const WIDGET_ITEM_XML = `<?xml version="1.0" encoding="utf-8"?>
<LinearLayout xmlns:android="http://schemas.android.com/apk/res/android"
    android:id="@+id/widget_item_root"
    android:layout_width="match_parent"
    android:layout_height="36dp"
    android:gravity="center_vertical"
    android:orientation="horizontal"
    android:paddingStart="0dp"
    android:paddingEnd="2dp">

    <ImageView
        android:id="@+id/widget_item_cb"
        android:layout_width="32dp"
        android:layout_height="36dp"
        android:contentDescription="完成待办"
        android:paddingStart="0dp"
        android:paddingEnd="14dp"
        android:paddingTop="9dp"
        android:paddingBottom="9dp"
        android:scaleType="centerInside"
        android:src="@drawable/widget_cb_p0" />

    <TextView
        android:id="@+id/widget_item_title"
        android:layout_width="0dp"
        android:layout_height="wrap_content"
        android:layout_marginEnd="10dp"
        android:layout_weight="1"
        android:ellipsize="end"
        android:maxLines="1"
        android:textColor="#F2F4F8"
        android:textSize="15.5sp" />

    <TextView
        android:id="@+id/widget_item_due"
        android:layout_width="wrap_content"
        android:layout_height="wrap_content"
        android:singleLine="true"
        android:textColor="#8C92A0"
        android:textSize="12.5sp" />
</LinearLayout>
`;

const WIDGET_STORE_KT = `package dev.starhelm.mobile.widget

import android.content.Context
import android.content.Intent
import android.graphics.Color
import android.widget.RemoteViews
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
    val isTomorrow: Boolean,
    val inNext7Days: Boolean,
)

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
            "today" -> "tomorrow"
            "tomorrow" -> "week"
            "week" -> "all"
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
            "tomorrow" -> "明天"
            "week" -> "最近7天"
            "all" -> "所有"
            else -> "今天"
        }
    }

    fun emptyMessageForView(view: String): String {
        return when (view) {
            "tomorrow" -> "明天暂无待办 · 点标题切换时间范围"
            "week" -> "最近 7 天暂无待办 · 点右上角 + 添加"
            "all" -> "暂无待办 · 点右上角 + 快速添加"
            else -> "今天暂无待办 · 点右上角 + 快速添加"
        }
    }

    fun loadFilteredItems(context: Context, view: String = getCurrentView(context), maxItems: Int = 40): List<WidgetTaskItem> {
        val next = ArrayList<WidgetTaskItem>()
        val raw = loadTasksJson(context)
        val pendingDone = getPendingCompletedIds(context)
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
                val isToday = obj.optBoolean("isToday", false)
                val isTomorrow = obj.optBoolean("isTomorrow", false)
                val inNext7Days = obj.optBoolean("inNext7Days", false)
                val keep = when (view) {
                    "tomorrow" -> isTomorrow
                    "week" -> overdue || inNext7Days
                    "all" -> true
                    else -> overdue || isToday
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
                        isTomorrow = isTomorrow,
                        inNext7Days = inNext7Days,
                    )
                )
            }
            next.sortWith(compareByDescending<WidgetTaskItem> { it.overdue }.thenByDescending { it.priority })
        } catch (_: Exception) {
        }
        return if (next.size > maxItems) next.subList(0, maxItems) else next
    }

    fun buildItemRemoteViews(context: Context, item: WidgetTaskItem, view: String = "today"): RemoteViews {
        val rv = RemoteViews(context.packageName, R.layout.widget_starhelm_item)
        rv.setTextViewText(R.id.widget_item_title, item.title)

        val rightText = when {
            item.dueLabel.isNotBlank() -> item.dueLabel
            item.status == "needs_me" -> "需处理"
            item.status == "running" -> "执行中"
            item.status == "review" && view != "review" -> "待验收"
            else -> ""
        }
        rv.setTextViewText(R.id.widget_item_due, rightText)
        val dueColor = when {
            item.overdue -> Color.parseColor("#F06060")
            item.dueLabel.isBlank() && (item.status == "review" || item.status == "needs_me") -> Color.parseColor("#6EA8FE")
            item.dueLabel.isBlank() && item.status == "running" -> Color.parseColor("#4ADE80")
            else -> Color.parseColor("#8C92A0")
        }
        rv.setTextColor(R.id.widget_item_due, dueColor)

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
        rv.setOnClickFillInIntent(R.id.widget_item_title, openFill)
        rv.setOnClickFillInIntent(R.id.widget_item_due, openFill)

        val toggleFill = Intent().apply {
            putExtra(StarHelmWidgetProvider.EXTRA_ITEM_ACTION, "toggle")
            putExtra(StarHelmWidgetProvider.EXTRA_TASK_ID, item.id)
        }
        rv.setOnClickFillInIntent(R.id.widget_item_cb, toggleFill)
        return rv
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
import android.util.Log

/**
 * Transparent no-history trampoline Activity launched directly from AppWidget PendingIntent.getActivity
 * so Android 14/15/16 Background Activity Launch (BAL) hardening never blocks widget item taps.
 */
class StarHelmWidgetActionActivity : Activity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val itemAction = intent?.getStringExtra(StarHelmWidgetProvider.EXTRA_ITEM_ACTION) ?: "open"
        val taskId = intent?.getStringExtra(StarHelmWidgetProvider.EXTRA_TASK_ID) ?: ""
        Log.i("StarHelmWidget", "ActionActivity action=$itemAction taskId=$taskId")
        if (itemAction == "toggle" && taskId.isNotBlank()) {
            StarHelmWidgetStore.markTaskCompletedOffline(applicationContext, taskId)
            StarHelmWidgetProvider.updateAllWidgets(applicationContext)
        } else if (taskId.isNotBlank()) {
            val openIntent = Intent(Intent.ACTION_VIEW, Uri.parse("starhelm://task/" + Uri.encode(taskId))).apply {
                setClassName(packageName, "$packageName.MainActivity")
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP
            }
            try {
                startActivity(openIntent)
            } catch (e: Exception) {
                Log.e("StarHelmWidget", "Failed to open task $taskId", e)
            }
        }
        finish()
        @Suppress("DEPRECATION")
        overridePendingTransition(0, 0)
    }
}
`;

const WIDGET_PROVIDER_KT = `package dev.starhelm.mobile.widget

import android.app.PendingIntent
import android.appwidget.AppWidgetManager
import android.appwidget.AppWidgetProvider
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.util.Log
import android.view.View
import android.widget.RemoteViews
import dev.starhelm.mobile.R

class StarHelmWidgetProvider : AppWidgetProvider() {

    companion object {
        private const val TAG = "StarHelmWidget"
        const val ACTION_SWITCH_VIEW = "dev.starhelm.mobile.widget.ACTION_SWITCH_VIEW"
        const val EXTRA_ITEM_ACTION = "item_action"
        const val EXTRA_TASK_ID = "task_id"

        fun updateAllWidgets(context: Context) {
            try {
                val mgr = AppWidgetManager.getInstance(context)
                val cn = ComponentName(context, StarHelmWidgetProvider::class.java)
                val ids = mgr.getAppWidgetIds(cn)
                Log.i(TAG, "updateAllWidgets ids=\${ids.joinToString(",")}")
                if (ids.isEmpty()) return
                for (id in ids) {
                    updateAppWidget(context, mgr, id)
                }
                if (Build.VERSION.SDK_INT < Build.VERSION_CODES.S) {
                    @Suppress("DEPRECATION")
                    mgr.notifyAppWidgetViewDataChanged(ids, R.id.widget_list)
                }
            } catch (e: Exception) {
                Log.e(TAG, "updateAllWidgets failed", e)
            }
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

        private fun mainActivityIntent(context: Context, uriString: String): Intent {
            return Intent(Intent.ACTION_VIEW, Uri.parse(uriString)).apply {
                setClassName(context.packageName, "\${context.packageName}.MainActivity")
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP
            }
        }

        fun updateAppWidget(context: Context, mgr: AppWidgetManager, appWidgetId: Int) {
            try {
                val views = RemoteViews(context.packageName, R.layout.widget_starhelm)
                val curView = StarHelmWidgetStore.getCurrentView(context)
                val items = StarHelmWidgetStore.loadFilteredItems(context, curView, 40)

                views.setTextViewText(R.id.widget_view_title, StarHelmWidgetStore.viewDisplayLabel(curView))
                views.setTextViewText(R.id.widget_empty, StarHelmWidgetStore.emptyMessageForView(curView))

                // View switcher header click (explicit broadcast)
                val switchIntent = Intent(context, StarHelmWidgetProvider::class.java).apply {
                    action = ACTION_SWITCH_VIEW
                }
                val switchPi = PendingIntent.getBroadcast(context, 101, switchIntent, immutableFlags())
                views.setOnClickPendingIntent(R.id.widget_view_switcher, switchPi)
                views.setOnClickPendingIntent(R.id.widget_view_title, switchPi)
                views.setOnClickPendingIntent(R.id.widget_view_chevron, switchPi)

                // Quick-add (+) launches MainActivity directly into Quick-Add sheet
                val addPi = PendingIntent.getActivity(
                    context,
                    102,
                    mainActivityIntent(context, "starhelm://quick-add"),
                    immutableFlags()
                )
                views.setOnClickPendingIntent(R.id.widget_btn_add, addPi)

                // More (⋮) & header empty space open Tasks list directly
                val openTasksPi = PendingIntent.getActivity(
                    context,
                    103,
                    mainActivityIntent(context, "starhelm://tasks"),
                    immutableFlags()
                )
                views.setOnClickPendingIntent(R.id.widget_btn_refresh, openTasksPi)
                views.setOnClickPendingIntent(R.id.widget_header_spacer, openTasksPi)

                // Empty state tap opens Quick-Add (or switches view in review mode)
                views.setOnClickPendingIntent(
                    R.id.widget_empty,
                    if (curView == "review") switchPi else addPi
                )

                // Explicitly toggle empty vs list visibility so the widget is NEVER a blank void
                if (items.isEmpty()) {
                    views.setViewVisibility(R.id.widget_list, View.GONE)
                    views.setViewVisibility(R.id.widget_empty, View.VISIBLE)
                } else {
                    views.setViewVisibility(R.id.widget_list, View.VISIBLE)
                    views.setViewVisibility(R.id.widget_empty, View.GONE)
                }

                // Collection item click template via dedicated NoDisplay Activity
                val itemTemplate = Intent(context, StarHelmWidgetActionActivity::class.java).apply {
                    flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
                }
                views.setPendingIntentTemplate(
                    R.id.widget_list,
                    PendingIntent.getActivity(context, 104, itemTemplate, mutableFlags())
                )

                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                    // Android 12–16 native RemoteCollectionItems: zero RemoteViewsService bind lag, immune to background freeze!
                    val builder = RemoteViews.RemoteCollectionItems.Builder()
                        .setHasStableIds(true)
                        .setViewTypeCount(1)
                    for (item in items) {
                        builder.addItem(item.id.hashCode().toLong(), StarHelmWidgetStore.buildItemRemoteViews(context, item, curView))
                    }
                    views.setRemoteAdapter(R.id.widget_list, builder.build())
                } else {
                    val serviceIntent = Intent(context, StarHelmWidgetService::class.java).apply {
                        putExtra(AppWidgetManager.EXTRA_APPWIDGET_ID, appWidgetId)
                        data = Uri.parse(toUri(Intent.URI_INTENT_SCHEME))
                    }
                    @Suppress("DEPRECATION")
                    views.setRemoteAdapter(R.id.widget_list, serviceIntent)
                    views.setEmptyView(R.id.widget_list, R.id.widget_empty)
                }

                mgr.updateAppWidget(appWidgetId, views)
                Log.i(TAG, "updateAppWidget id=$appWidgetId view=$curView items=\${items.size} api=\${Build.VERSION.SDK_INT}")
            } catch (e: Exception) {
                Log.e(TAG, "updateAppWidget id=$appWidgetId failed", e)
            }
        }
    }

    override fun onUpdate(context: Context, appWidgetManager: AppWidgetManager, appWidgetIds: IntArray) {
        Log.i(TAG, "onUpdate ids=\${appWidgetIds.joinToString(",")}")
        for (appWidgetId in appWidgetIds) {
            updateAppWidget(context, appWidgetManager, appWidgetId)
        }
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.S) {
            @Suppress("DEPRECATION")
            appWidgetManager.notifyAppWidgetViewDataChanged(appWidgetIds, R.id.widget_list)
        }
    }

    override fun onAppWidgetOptionsChanged(
        context: Context,
        appWidgetManager: AppWidgetManager,
        appWidgetId: Int,
        newOptions: Bundle
    ) {
        super.onAppWidgetOptionsChanged(context, appWidgetManager, appWidgetId, newOptions)
        updateAppWidget(context, appWidgetManager, appWidgetId)
    }

    override fun onReceive(context: Context, intent: Intent) {
        super.onReceive(context, intent)
        if (intent.action == ACTION_SWITCH_VIEW) {
            val next = StarHelmWidgetStore.cycleView(context)
            Log.i(TAG, "ACTION_SWITCH_VIEW -> $next")
            updateAllWidgets(context)
        }
    }
}
`;

const WIDGET_SERVICE_KT = `package dev.starhelm.mobile.widget

import android.content.Context
import android.content.Intent
import android.widget.RemoteViews
import android.widget.RemoteViewsService
import dev.starhelm.mobile.R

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
        items = StarHelmWidgetStore.loadFilteredItems(context, StarHelmWidgetStore.getCurrentView(context), 40)
    }

    override fun onDestroy() {
        items = emptyList()
    }

    override fun getCount(): Int = items.size

    override fun getViewAt(position: Int): RemoteViews {
        val snap = items
        if (position < 0 || position >= snap.size) {
            return RemoteViews(context.packageName, R.layout.widget_starhelm_item)
        }
        return StarHelmWidgetStore.buildItemRemoteViews(context, snap[position], StarHelmWidgetStore.getCurrentView(context))
    }

    override fun getLoadingView(): RemoteViews? = null
    override fun getViewTypeCount(): Int = 1
    override fun getItemId(position: Int): Long = items.getOrNull(position)?.id?.hashCode()?.toLong() ?: position.toLong()
    override fun hasStableIds(): Boolean = true
}
`;

const WIDGET_BRIDGE_MODULE_KT = `package dev.starhelm.mobile.widget

import android.util.Log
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
            Log.e("StarHelmWidget", "Bridge updateTasks failed", e)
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
  fs.writeFileSync(path.join(drawableDir, 'ic_widget_chevron.xml'), ICON_CHEVRON_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'ic_widget_add.xml'), ICON_ADD_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'ic_widget_more.xml'), ICON_MORE_XML, 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_cb_p5.xml'), makeCheckboxDrawable('#E5534B'), 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_cb_p3.xml'), makeCheckboxDrawable('#F0B43C'), 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_cb_p1.xml'), makeCheckboxDrawable('#4C8DFF'), 'utf8');
  fs.writeFileSync(path.join(drawableDir, 'widget_cb_p0.xml'), makeCheckboxDrawable('#7A808E'), 'utf8');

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

    // 2. Non-exported NoDisplay trampoline Activity for BAL-safe Android 14/15/16 widget clicks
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

    // 3. RemoteViewsService for API < 31 scrollable ListView fallback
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
