// Companion Kotlin native Activities for StarHelm Android Home Screen Widgets:
//   1. StarHelmWidgetConfigActivity — TickTick-style per-widget Settings page (Theme, Opacity 0-100%, Font Size S/M/L/XL, Default View, Toggles, Live Preview)
//   2. StarHelmWidgetQuickAddActivity — Translucent floating Quick-Add dialog over Home Screen (ZERO jump to StarHelm MainActivity!)
//   3. StarHelmWidgetCalendarPopupActivity — Translucent floating Interactive Monthly Calendar over Home Screen (ZERO jump to StarHelm MainActivity!)
//   4. StarHelmWidgetTaskDetailActivity — Translucent floating Task Quick-Peek card over Home Screen (ZERO jump to StarHelm MainActivity!)

const WIDGET_CONFIG_ACTIVITY_KT = `package dev.starhelm.mobile.widget

import android.app.Activity
import android.appwidget.AppWidgetManager
import android.content.Intent
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.os.Build
import android.os.Bundle
import android.util.TypedValue
import android.view.Gravity
import android.view.View
import android.view.WindowInsets
import android.widget.FrameLayout
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.SeekBar
import android.widget.TextView
import android.widget.Toast
import dev.starhelm.mobile.R

/**
 * TickTick-aligned native Widget Settings Activity:
 * Accessible from both widget "设置/⋮" button and Android Launcher's long-press "设置" (android:configure).
 * Lets users tune Theme (深色/浅色/纯黑), Background Opacity (0-100%), Font Size (小/标准/大/特大),
 * Default View, and Display Toggles with an instant Live Preview card.
 */
class StarHelmWidgetConfigActivity : Activity() {

    private var appWidgetId: Int = AppWidgetManager.INVALID_APPWIDGET_ID
    private lateinit var draft: WidgetAppearanceConfig

    private lateinit var previewCard: LinearLayout
    private lateinit var previewHeader: TextView
    private lateinit var previewCalIcon: ImageView
    private lateinit var previewAddIcon: ImageView
    private lateinit var previewSetIcon: ImageView
    private lateinit var previewStatusRow: LinearLayout
    private val previewStatusPills = ArrayList<TextView>()
    private lateinit var previewTask1: TextView
    private lateinit var previewTask2: TextView
    private lateinit var previewDue1: TextView
    private lateinit var previewDue2: TextView
    private lateinit var opacityValText: TextView

    private val themeBtns = LinkedHashMap<String, TextView>()
    private val fontBtns = LinkedHashMap<String, TextView>()
    private val viewBtns = LinkedHashMap<String, TextView>()

    private fun dp(v: Int): Int = TypedValue.applyDimension(
        TypedValue.COMPLEX_UNIT_DIP, v.toFloat(), resources.displayMetrics
    ).toInt()

    private fun roundBg(fillColor: Int, radiusDp: Int, strokeColor: Int = 0, strokeDp: Int = 0): GradientDrawable {
        return GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = dp(radiusDp).toFloat()
            setColor(fillColor)
            if (strokeDp > 0 && strokeColor != 0) {
                setStroke(dp(strokeDp), strokeColor)
            }
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setResult(RESULT_CANCELED)
        appWidgetId = intent?.getIntExtra(
            AppWidgetManager.EXTRA_APPWIDGET_ID,
            AppWidgetManager.INVALID_APPWIDGET_ID
        ) ?: AppWidgetManager.INVALID_APPWIDGET_ID

        window.statusBarColor = Color.parseColor("#0F1219")
        window.navigationBarColor = Color.parseColor("#0F1219")

        draft = StarHelmWidgetStore.getConfig(this)

        val root = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundColor(Color.parseColor("#0F1219"))
        }

        // Top Navigation Bar
        val topBar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(dp(14), dp(12), dp(14), dp(12))
            setBackgroundColor(Color.parseColor("#141824"))
        }
        val cancelBtn = TextView(this).apply {
            text = "取消"
            setTextColor(Color.parseColor("#9AA4B7"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 15f)
            setPadding(dp(6), dp(6), dp(12), dp(6))
            setOnClickListener { finish() }
        }
        val titleTv = TextView(this).apply {
            text = "星舵小组件设置"
            setTextColor(Color.parseColor("#F5F7FA"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 17f)
            typeface = Typeface.DEFAULT_BOLD
            gravity = Gravity.CENTER
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        }
        val saveBtn = TextView(this).apply {
            text = "保存"
            setTextColor(Color.WHITE)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 14f)
            typeface = Typeface.DEFAULT_BOLD
            background = roundBg(Color.parseColor("#4C8DFF"), 16)
            setPadding(dp(16), dp(7), dp(16), dp(7))
            setOnClickListener { saveAndExit() }
        }
        topBar.addView(cancelBtn)
        topBar.addView(titleTv)
        topBar.addView(saveBtn)
        root.addView(topBar)

        val scroll = ScrollView(this).apply {
            clipToPadding = false
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, 0, 1f
            )
        }
        val body = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(dp(16), dp(14), dp(16), dp(52))
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            root.setOnApplyWindowInsetsListener { _, insets ->
                val bars = insets.getInsets(WindowInsets.Type.systemBars())
                topBar.setPadding(dp(14) + bars.left, dp(12) + bars.top, dp(14) + bars.right, dp(12))
                body.setPadding(dp(16) + bars.left, dp(14), dp(16) + bars.right, dp(42) + bars.bottom)
                insets
            }
        } else {
            root.fitsSystemWindows = true
        }

        // 1. Live Preview Card
        val previewStage = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = roundBg(Color.parseColor("#1B2438"), 18, Color.parseColor("#26FFFFFF"), 1)
            setPadding(dp(14), dp(14), dp(14), dp(14))
        }
        val previewCaption = TextView(this).apply {
            text = "实时预览（所见即所得）"
            setTextColor(Color.parseColor("#9BA8C2"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
            setPadding(0, 0, 0, dp(8))
        }
        previewStage.addView(previewCaption)

        previewCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(dp(14), dp(11), dp(14), dp(12))
        }
        val previewHeaderRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        previewHeader = TextView(this).apply {
            text = "今天 · 3 ⌄"
            typeface = Typeface.DEFAULT_BOLD
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        }
        previewCalIcon = ImageView(this).apply {
            setImageResource(R.drawable.ic_widget_calendar)
            layoutParams = LinearLayout.LayoutParams(dp(20), dp(20)).apply { rightMargin = dp(10) }
        }
        previewAddIcon = ImageView(this).apply {
            setImageResource(R.drawable.ic_widget_add)
            layoutParams = LinearLayout.LayoutParams(dp(21), dp(21)).apply { rightMargin = dp(10) }
        }
        previewSetIcon = ImageView(this).apply {
            setImageResource(R.drawable.ic_widget_settings)
            layoutParams = LinearLayout.LayoutParams(dp(20), dp(20))
        }
        previewHeaderRow.addView(previewHeader)
        previewHeaderRow.addView(previewCalIcon)
        previewHeaderRow.addView(previewAddIcon)
        previewHeaderRow.addView(previewSetIcon)
        previewCard.addView(previewHeaderRow)

        previewStatusRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, dp(8), 0, dp(8))
        }
        listOf(
            "全部" to 1.0f,
            "待派发" to 1.32f,
            "执行中" to 1.32f,
            "待验收" to 1.32f,
            "其他" to 1.0f,
        ).forEachIndexed { idx, (lbl, wt) ->
            val p = TextView(this).apply {
                text = lbl
                gravity = Gravity.CENTER
                isSingleLine = true
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
                setTextColor(if (idx == 0) Color.parseColor("#7BB4FF") else Color.parseColor("#A7B0C0"))
                background = roundBg(if (idx == 0) Color.parseColor("#334C8DFF") else Color.parseColor("#18FFFFFF"), 13)
                setPadding(dp(4), dp(5), dp(4), dp(5))
                layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, wt).apply {
                    if (idx < 4) rightMargin = dp(5)
                }
            }
            previewStatusPills.add(p)
            previewStatusRow.addView(p)
        }
        previewCard.addView(previewStatusRow)

        val row1 = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, dp(5), 0, dp(5))
        }
        val cb1 = View(this).apply {
            background = roundBg(Color.TRANSPARENT, 4, Color.parseColor("#E5534B"), 2)
            layoutParams = LinearLayout.LayoutParams(dp(15), dp(15)).apply { rightMargin = dp(9) }
        }
        previewTask1 = TextView(this).apply {
            text = "紧急排查截图中的异常"
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
            isSingleLine = true
        }
        previewDue1 = TextView(this).apply {
            text = "今天"
            setTextColor(Color.parseColor("#4C8DFF"))
        }
        row1.addView(cb1)
        row1.addView(previewTask1)
        row1.addView(previewDue1)
        previewCard.addView(row1)

        val row2 = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, dp(5), 0, dp(2))
        }
        val cb2 = View(this).apply {
            background = roundBg(Color.TRANSPARENT, 4, Color.parseColor("#E3A018"), 2)
            layoutParams = LinearLayout.LayoutParams(dp(15), dp(15)).apply { rightMargin = dp(9) }
        }
        previewTask2 = TextView(this).apply {
            text = "撰写本周工作周报"
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
            isSingleLine = true
        }
        previewDue2 = TextView(this).apply {
            text = "18:00"
            setTextColor(Color.parseColor("#8C92A0"))
        }
        row2.addView(cb2)
        row2.addView(previewTask2)
        row2.addView(previewDue2)
        previewCard.addView(row2)

        previewStage.addView(previewCard)
        body.addView(previewStage)

        // 2. Theme Selector
        body.addView(makeSectionTitle("主题风格"))
        body.addView(makeChipRow(
            listOf("dark" to "深色毛玻璃", "amoled" to "深邃纯黑", "light" to "浅色毛玻璃"),
            themeBtns
        ) { key ->
            draft = draft.copy(theme = key)
            refreshUI()
        })

        // 3. Background Opacity Slider
        val opHead = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, dp(16), 0, dp(6))
        }
        val opLbl = TextView(this).apply {
            text = "背景不透明度"
            setTextColor(Color.parseColor("#CFD6E4"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13.5f)
            typeface = Typeface.DEFAULT_BOLD
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        }
        opacityValText = TextView(this).apply {
            text = "\${draft.opacity}%"
            setTextColor(Color.parseColor("#7BB4FF"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13.5f)
            typeface = Typeface.DEFAULT_BOLD
        }
        opHead.addView(opLbl)
        opHead.addView(opacityValText)
        body.addView(opHead)

        val opCard = LinearLayout(this).apply {
            background = roundBg(Color.parseColor("#171C28"), 14, Color.parseColor("#18FFFFFF"), 1)
            setPadding(dp(12), dp(10), dp(12), dp(10))
        }
        val seekBar = SeekBar(this).apply {
            max = 100
            progress = draft.opacity
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            )
            setOnSeekBarChangeListener(object : SeekBar.OnSeekBarChangeListener {
                override fun onProgressChanged(sb: SeekBar?, progress: Int, fromUser: Boolean) {
                    draft = draft.copy(opacity = progress.coerceIn(0, 100))
                    opacityValText.text = "\${draft.opacity}%"
                    refreshPreview()
                }
                override fun onStartTrackingTouch(sb: SeekBar?) {}
                override fun onStopTrackingTouch(sb: SeekBar?) {}
            })
        }
        opCard.addView(seekBar)
        body.addView(opCard)

        // 4. Font Size Selector
        body.addView(makeSectionTitle("字号大小"))
        body.addView(makeChipRow(
            listOf("small" to "小", "medium" to "标准", "large" to "大", "xlarge" to "特大"),
            fontBtns
        ) { key ->
            draft = draft.copy(fontSize = key)
            refreshUI()
        })

        // 5. Default Time View
        body.addView(makeSectionTitle("默认显示范围"))
        body.addView(makeChipRow(
            listOf("today" to "今天", "tomorrow" to "明天", "week" to "最近7天", "all" to "所有"),
            viewBtns
        ) { key ->
            draft = draft.copy(defaultView = key)
            refreshUI()
        })

        // 6. Display Switches
        body.addView(makeSectionTitle("显示细节"))
        val toggleCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = roundBg(Color.parseColor("#171C28"), 14, Color.parseColor("#18FFFFFF"), 1)
            setPadding(dp(14), dp(4), dp(14), dp(4))
        }
        toggleCard.addView(makeToggleRow("显示状态筛选栏", draft.showStatusBar) { checked ->
            draft = draft.copy(showStatusBar = checked)
            refreshPreview()
        })
        toggleCard.addView(makeDivider())
        toggleCard.addView(makeToggleRow("显示右侧截止时间", draft.showDueDate) { checked ->
            draft = draft.copy(showDueDate = checked)
            refreshPreview()
        })
        toggleCard.addView(makeDivider())
        toggleCard.addView(makeToggleRow("在「今天」视图显示已逾期任务", draft.showOverdue) { checked ->
            draft = draft.copy(showOverdue = checked)
        })
        body.addView(toggleCard)

        // 7. Optional button to open StarHelm App
        val openAppBtn = TextView(this).apply {
            text = "打开星舵主程序 ↗"
            setTextColor(Color.parseColor("#7BB4FF"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13.5f)
            typeface = Typeface.DEFAULT_BOLD
            gravity = Gravity.CENTER
            background = roundBg(Color.parseColor("#1A4C8DFF"), 14, Color.parseColor("#444C8DFF"), 1)
            setPadding(dp(14), dp(12), dp(14), dp(12))
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { topMargin = dp(20) }
            setOnClickListener {
                val i = StarHelmWidgetProvider.mainActivityIntent(this@StarHelmWidgetConfigActivity, "starhelm://tasks")
                try { startActivity(i) } catch (_: Exception) {}
                finish()
            }
        }
        body.addView(openAppBtn)

        scroll.addView(body)
        root.addView(scroll)
        setContentView(root)
        refreshUI()
    }

    private fun makeSectionTitle(title: String): TextView = TextView(this).apply {
        text = title
        setTextColor(Color.parseColor("#CFD6E4"))
        setTextSize(TypedValue.COMPLEX_UNIT_SP, 13.5f)
        typeface = Typeface.DEFAULT_BOLD
        setPadding(0, dp(16), 0, dp(8))
    }

    private fun makeDivider(): View = View(this).apply {
        setBackgroundColor(Color.parseColor("#14FFFFFF"))
        layoutParams = LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, 1)
    }

    private fun makeChipRow(
        items: List<Pair<String, String>>,
        store: LinkedHashMap<String, TextView>,
        onPick: (String) -> Unit,
    ): LinearLayout {
        val row = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
        }
        items.forEachIndexed { idx, (key, label) ->
            val tv = TextView(this).apply {
                text = label
                gravity = Gravity.CENTER
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
                setPadding(dp(10), dp(10), dp(10), dp(10))
                layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply {
                    if (idx < items.size - 1) rightMargin = dp(8)
                }
                setOnClickListener { onPick(key) }
            }
            store[key] = tv
            row.addView(tv)
        }
        return row
    }

    private fun makeToggleRow(label: String, initial: Boolean, onChange: (Boolean) -> Unit): LinearLayout {
        var checked = initial
        val row = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, dp(13), 0, dp(13))
        }
        val tv = TextView(this).apply {
            text = label
            setTextColor(Color.parseColor("#ECEFF5"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 14f)
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        }
        // Custom high-contrast pill toggle (immune to Samsung One UI dark-on-dark Switch overrides)
        val track = FrameLayout(this).apply {
            layoutParams = LinearLayout.LayoutParams(dp(48), dp(28))
            setPadding(dp(3), dp(3), dp(3), dp(3))
        }
        val thumb = View(this)
        fun renderToggle() {
            track.background = roundBg(
                if (checked) Color.parseColor("#3B82F6") else Color.parseColor("#334155"),
                14
            )
            thumb.background = roundBg(
                if (checked) Color.WHITE else Color.parseColor("#CBD5E1"),
                11
            )
            thumb.layoutParams = FrameLayout.LayoutParams(
                dp(22),
                dp(22),
                Gravity.CENTER_VERTICAL or if (checked) Gravity.END else Gravity.START
            )
        }
        track.addView(thumb)
        renderToggle()
        val toggleClick = View.OnClickListener {
            checked = !checked
            renderToggle()
            onChange(checked)
        }
        track.setOnClickListener(toggleClick)
        row.setOnClickListener(toggleClick)
        row.addView(tv)
        row.addView(track)
        return row
    }

    private fun refreshUI() {
        updateChipStyles(themeBtns, draft.theme)
        updateChipStyles(fontBtns, draft.fontSize)
        updateChipStyles(viewBtns, draft.defaultView)
        refreshPreview()
    }

    private fun updateChipStyles(map: Map<String, TextView>, activeKey: String) {
        for ((k, tv) in map) {
            val active = k == activeKey
            tv.background = roundBg(
                if (active) Color.parseColor("#2B4C8DFF") else Color.parseColor("#171C28"),
                12,
                if (active) Color.parseColor("#994C8DFF") else Color.parseColor("#18FFFFFF"),
                1
            )
            tv.setTextColor(if (active) Color.parseColor("#7BB4FF") else Color.parseColor("#B6BFCE"))
            tv.typeface = if (active) Typeface.DEFAULT_BOLD else Typeface.DEFAULT
        }
    }

    private fun refreshPreview() {
        val alpha = ((draft.opacity.coerceIn(0, 100) * 255) / 100)
        val baseRgb = when (draft.theme) {
            "light" -> Color.argb(alpha, 246, 248, 252)
            "amoled" -> Color.argb(alpha, 8, 10, 14)
            else -> Color.argb(alpha, 28, 32, 41)
        }
        val isLight = draft.theme == "light"
        val primaryTxt = if (isLight) Color.parseColor("#161B26") else Color.parseColor("#F5F7FA")
        previewCard.background = roundBg(baseRgb, 18)
        previewHeader.setTextColor(primaryTxt)
        previewHeader.text = "\${StarHelmWidgetStore.viewDisplayLabel(draft.defaultView)} · 3 ⌄"
        previewHeader.setTextSize(TypedValue.COMPLEX_UNIT_SP, draft.headerSp())
        previewCalIcon.setImageResource(draft.iconCalendar())
        previewAddIcon.setImageResource(draft.iconAdd())
        previewSetIcon.setImageResource(draft.iconSettings())

        previewStatusRow.visibility = if (draft.showStatusBar) View.VISIBLE else View.GONE
        val pillSp = draft.pillSp()
        previewStatusPills.forEachIndexed { idx, pill ->
            pill.setTextSize(TypedValue.COMPLEX_UNIT_SP, pillSp)
            if (idx == 0) {
                pill.background = roundBg(Color.parseColor("#334C8DFF"), 13)
                pill.setTextColor(if (isLight) Color.parseColor("#2563EB") else Color.parseColor("#7BB4FF"))
                pill.typeface = Typeface.DEFAULT_BOLD
            } else {
                pill.background = roundBg(if (isLight) Color.parseColor("#14161B26") else Color.parseColor("#18FFFFFF"), 13)
                pill.setTextColor(if (isLight) Color.parseColor("#475569") else Color.parseColor("#C2CAD8"))
                pill.typeface = Typeface.DEFAULT
            }
        }

        val titleSp = draft.titleSp()
        val dueSp = draft.dueSp()
        previewTask1.setTextColor(primaryTxt)
        previewTask2.setTextColor(primaryTxt)
        previewTask1.setTextSize(TypedValue.COMPLEX_UNIT_SP, titleSp)
        previewTask2.setTextSize(TypedValue.COMPLEX_UNIT_SP, titleSp)
        previewDue1.setTextSize(TypedValue.COMPLEX_UNIT_SP, dueSp)
        previewDue2.setTextSize(TypedValue.COMPLEX_UNIT_SP, dueSp)
        previewDue1.visibility = if (draft.showDueDate) View.VISIBLE else View.GONE
        previewDue2.visibility = if (draft.showDueDate) View.VISIBLE else View.GONE
    }

    private fun saveAndExit() {
        StarHelmWidgetStore.saveConfig(this, draft)
        StarHelmWidgetStore.setCurrentView(this, draft.defaultView)
        StarHelmWidgetStore.updateAllWidgetTypes(this)
        if (appWidgetId != AppWidgetManager.INVALID_APPWIDGET_ID) {
            val res = Intent().putExtra(AppWidgetManager.EXTRA_APPWIDGET_ID, appWidgetId)
            setResult(RESULT_OK, res)
        }
        Toast.makeText(this, "小组件设置已生效", Toast.LENGTH_SHORT).show()
        finish()
    }
}
`;

const WIDGET_QUICKADD_ACTIVITY_KT = `package dev.starhelm.mobile.widget

import android.app.Activity
import android.app.DatePickerDialog
import android.app.TimePickerDialog
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.os.Build
import android.os.Bundle
import android.text.InputType
import android.util.TypedValue
import android.view.Gravity
import android.view.View
import android.view.WindowInsets
import android.view.WindowManager
import android.view.inputmethod.InputMethodManager
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.HorizontalScrollView
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import java.util.Calendar
import java.util.Locale

/**
 * TickTick-aligned Translucent Floating Quick-Add Overlay right over the Android Home Screen!
 * Supports local natural-language parsing (!!/紧急/!高/明天 15:00), optional Start Date + Time picker,
 * and 1-tap 「保存并派发」 directly to a ready AI station!
 */
class StarHelmWidgetQuickAddActivity : Activity() {

    companion object {
        const val EXTRA_PRESET_DUE = "preset_due"
        private val URGENT_PRIO_RE = Regex("!!|！{2}|紧急")
        private val URGENT_PRIO_STRIP_RE = Regex("!!|！{2}")
        private val HIGH_PRIO_RE = Regex("!高|！高|高优")
        private val HIGH_PRIO_STRIP_RE = Regex("!高|！高")
        private val BANG_PREFIX_RE = Regex("^!+")
        private val TIME_TOKEN_RE = Regex("(今天|今日|明天|明日|后天)?\\\\s*(\\\\d{1,2}):(\\\\d{2})")
        private val MULTI_WS_RE = Regex("\\\\s+")
        private val YMD_EXACT_RE = Regex("^\\\\d{4}-\\\\d{2}-\\\\d{2}$")
    }

    private var selectedStartYmd: String = ""
    private var selectedDueYmd: String = ""
    private var selectedDueTime: String = ""
    private var selectedPriority: Int = 0
    private var userPickedDate: Boolean = false
    private var userPickedPriority: Boolean = false
    private var isSaving = false
    private var readyStations: List<WidgetStationItem> = emptyList()
    private var selectedStationIdx: Int = 0
    private var onlinePeers: List<WidgetPeerItem> = emptyList()
    private var selectedPeerIdx: Int = 0

    private val dateBtns = LinkedHashMap<String, TextView>()
    private val prioBtns = LinkedHashMap<Int, TextView>()
    private lateinit var customDateBtn: TextView
    private lateinit var startChipBtn: TextView
    private lateinit var timeChipBtn: TextView
    private var stationChipBtn: TextView? = null
    private var hostChipBtn: TextView? = null

    private fun dp(v: Int): Int = TypedValue.applyDimension(
        TypedValue.COMPLEX_UNIT_DIP, v.toFloat(), resources.displayMetrics
    ).toInt()

    private fun roundBg(fillColor: Int, radiusDp: Int, strokeColor: Int = 0, strokeDp: Int = 0): GradientDrawable {
        return GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = dp(radiusDp).toFloat()
            setColor(fillColor)
            if (strokeDp > 0 && strokeColor != 0) {
                setStroke(dp(strokeDp), strokeColor)
            }
        }
    }

    private data class QuickParseOut(
        val title: String,
        val dueRaw: String,
        val priority: Int,
    )

    private fun parseLocalQuickInput(rawTitle: String): QuickParseOut {
        var title = rawTitle.trim()
        var prio = selectedPriority
        var dueYmd = selectedDueYmd
        var dueTime = selectedDueTime

        if (!userPickedPriority) {
            when {
                URGENT_PRIO_RE.containsMatchIn(title) -> {
                    prio = maxOf(prio, 5)
                    title = title.replace(URGENT_PRIO_STRIP_RE, "").trim()
                }
                HIGH_PRIO_RE.containsMatchIn(title) -> {
                    prio = maxOf(prio, 4)
                    title = title.replace(HIGH_PRIO_STRIP_RE, "").trim()
                }
                BANG_PREFIX_RE.containsMatchIn(title) -> {
                    prio = maxOf(prio, 3)
                    title = title.replaceFirst(BANG_PREFIX_RE, "").trim()
                }
            }
        }

        val now = Calendar.getInstance()
        val todayYmd = StarHelmWidgetStore.formatYmd(now.get(Calendar.YEAR), now.get(Calendar.MONTH), now.get(Calendar.DAY_OF_MONTH))
        val tomCal = Calendar.getInstance().apply { add(Calendar.DAY_OF_MONTH, 1) }
        val tomYmd = StarHelmWidgetStore.formatYmd(tomCal.get(Calendar.YEAR), tomCal.get(Calendar.MONTH), tomCal.get(Calendar.DAY_OF_MONTH))
        val afterCal = Calendar.getInstance().apply { add(Calendar.DAY_OF_MONTH, 2) }
        val afterYmd = StarHelmWidgetStore.formatYmd(afterCal.get(Calendar.YEAR), afterCal.get(Calendar.MONTH), afterCal.get(Calendar.DAY_OF_MONTH))

        val tmMatch = TIME_TOKEN_RE.find(title)
        if (tmMatch != null && dueTime.isBlank()) {
            val hh = tmMatch.groupValues[2].toIntOrNull() ?: -1
            val mm = tmMatch.groupValues[3].toIntOrNull() ?: -1
            if (hh in 0..23 && mm in 0..59) {
                dueTime = String.format(Locale.US, "%02d:%02d", hh, mm)
                val relWord = tmMatch.groupValues[1]
                if (!userPickedDate) {
                    dueYmd = when {
                        relWord == "后天" -> afterYmd
                        relWord.contains("明") -> tomYmd
                        relWord.contains("今") -> todayYmd
                        dueYmd.isBlank() -> todayYmd
                        else -> dueYmd
                    }
                }
                title = title.replace(tmMatch.value, " ").replace(MULTI_WS_RE, " ").trim()
            }
        } else if (!userPickedDate) {
            when {
                title.contains("后天") -> dueYmd = afterYmd
                title.contains("明天") || title.contains("明日") -> dueYmd = tomYmd
                title.contains("今天") || title.contains("今日") -> dueYmd = todayYmd
            }
        }

        val dueRaw = when {
            dueYmd.isNotBlank() && dueTime.isNotBlank() -> "\$dueYmd \$dueTime"
            dueYmd.isNotBlank() -> dueYmd
            dueTime.isNotBlank() -> "\$todayYmd \$dueTime"
            else -> ""
        }
        return QuickParseOut(title.ifBlank { rawTitle.trim() }, dueRaw, prio)
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        window.setSoftInputMode(
            WindowManager.LayoutParams.SOFT_INPUT_ADJUST_RESIZE or
                WindowManager.LayoutParams.SOFT_INPUT_STATE_VISIBLE
        )

        val glass = StarHelmWidgetGlass.applyGlassWindow(
            this,
            blurRadiusDp = 24,
            dimAmount = 0.28f,
            lightTheme = false,
        )

        val now = Calendar.getInstance()
        val todayYmd = StarHelmWidgetStore.formatYmd(now.get(Calendar.YEAR), now.get(Calendar.MONTH), now.get(Calendar.DAY_OF_MONTH))
        val preset = intent?.getStringExtra(EXTRA_PRESET_DUE)?.trim().orEmpty()
        if (YMD_EXACT_RE.matches(preset)) {
            selectedDueYmd = preset
            userPickedDate = true
        } else {
            selectedDueYmd = todayYmd
        }
        readyStations = StarHelmWidgetStore.loadStations(this).filter { it.ready }
        onlinePeers = StarHelmWidgetStore.loadPeers(this).filter { it.online }.sortedBy { it.activeRuns }

        val scrim = FrameLayout(this).apply {
            setBackgroundColor(glass.scrimColor)
            setOnClickListener { finish() }
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                setOnApplyWindowInsetsListener { v, insets ->
                    val bars = insets.getInsets(WindowInsets.Type.systemBars() or WindowInsets.Type.ime())
                    v.setPadding(bars.left, bars.top, bars.right, bars.bottom)
                    insets
                }
            }
        }

        val card = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = StarHelmWidgetGlass.buildGlassCardBackground(
                this@StarHelmWidgetQuickAddActivity,
                glass.blurActive,
                isLight = false,
                cornerRadiusDp = 24,
            )
            elevation = dp(20).toFloat()
            setPadding(dp(18), dp(12), dp(18), dp(16))
            isClickable = true
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT,
                FrameLayout.LayoutParams.WRAP_CONTENT,
                Gravity.BOTTOM
            ).apply {
                leftMargin = dp(10)
                rightMargin = dp(10)
                bottomMargin = dp(12)
            }
        }

        // Subtle centered top grab handle matching Task Detail frosted sheet
        card.addView(View(this).apply {
            background = roundBg(Color.parseColor("#38FFFFFF"), 3)
            layoutParams = LinearLayout.LayoutParams(dp(36), dp(4)).apply {
                gravity = Gravity.CENTER_HORIZONTAL
                bottomMargin = dp(10)
            }
        })

        // Header
        val head = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, dp(8))
        }
        val headTitle = TextView(this).apply {
            text = "快速添加待办"
            setTextColor(Color.parseColor("#F5F7FA"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 15.5f)
            typeface = Typeface.DEFAULT_BOLD
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        }
        val closeTv = TextView(this).apply {
            text = "✕"
            setTextColor(Color.parseColor("#CBD5E1"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13.5f)
            gravity = Gravity.CENTER
            background = roundBg(Color.parseColor("#16FFFFFF"), 14, Color.parseColor("#24FFFFFF"), 1)
            layoutParams = LinearLayout.LayoutParams(dp(28), dp(28))
            setOnClickListener { finish() }
        }
        head.addView(headTitle)
        head.addView(closeTv)
        card.addView(head)

        // Title EditText
        val titleInput = EditText(this).apply {
            hint = "准备做什么？（支持换行输入多行内容）"
            setHintTextColor(Color.parseColor("#7D8BA6"))
            setTextColor(Color.parseColor("#F8FAFC"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 15.5f)
            background = roundBg(Color.parseColor("#12FFFFFF"), 13, Color.parseColor("#22FFFFFF"), 1)
            setPadding(dp(14), dp(11), dp(14), dp(11))
            isSingleLine = false
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_MULTI_LINE or InputType.TYPE_TEXT_FLAG_CAP_SENTENCES
            minLines = 2
            maxLines = 4
            minHeight = dp(68)
            gravity = Gravity.TOP or Gravity.START
            isVerticalScrollBarEnabled = true
        }
        card.addView(titleInput)

        // Local NL Quick-Input Hint
        card.addView(TextView(this).apply {
            text = "支持快捷语法：!! 紧急 · !高 · 明天 15:00"
            setTextColor(Color.parseColor("#8A96B0"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 11f)
            setPadding(dp(4), dp(5), dp(4), dp(2))
        })

        // Description EditText
        val descInput = EditText(this).apply {
            hint = "补充说明 / 详细背景 / 验收标准（可选）"
            setHintTextColor(Color.parseColor("#6E7B94"))
            setTextColor(Color.parseColor("#E2E8F0"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 14f)
            background = roundBg(Color.parseColor("#10FFFFFF"), 13, Color.parseColor("#1AFFFFFF"), 1)
            setPadding(dp(14), dp(10), dp(14), dp(10))
            isSingleLine = false
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_MULTI_LINE
            minLines = 2
            maxLines = 6
            minHeight = dp(82)
            gravity = Gravity.TOP or Gravity.START
            isVerticalScrollBarEnabled = true
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { topMargin = dp(6) }
        }
        card.addView(descInput)

        // Due Date Chips Row
        val tomCal = Calendar.getInstance().apply { add(Calendar.DAY_OF_MONTH, 1) }
        val tomYmd = StarHelmWidgetStore.formatYmd(tomCal.get(Calendar.YEAR), tomCal.get(Calendar.MONTH), tomCal.get(Calendar.DAY_OF_MONTH))
        val afterCal = Calendar.getInstance().apply { add(Calendar.DAY_OF_MONTH, 2) }
        val afterYmd = StarHelmWidgetStore.formatYmd(afterCal.get(Calendar.YEAR), afterCal.get(Calendar.MONTH), afterCal.get(Calendar.DAY_OF_MONTH))

        val dateRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { topMargin = dp(10) }
        }
        dateRow.addView(TextView(this).apply {
            text = "截止"
            setTextColor(Color.parseColor("#8C95A8"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            layoutParams = LinearLayout.LayoutParams(dp(34), LinearLayout.LayoutParams.WRAP_CONTENT)
        })

        listOf(todayYmd to "今天", tomYmd to "明天", afterYmd to "后天", "" to "无").forEach { (ymd, lbl) ->
            val chip = TextView(this).apply {
                text = lbl
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
                setPadding(dp(9), dp(6), dp(9), dp(6))
                layoutParams = LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
                ).apply { rightMargin = dp(5) }
                setOnClickListener {
                    selectedDueYmd = ymd
                    userPickedDate = true
                    if (ymd.isBlank()) selectedDueTime = ""
                    refreshChips(todayYmd, tomYmd, afterYmd)
                }
            }
            dateBtns[ymd] = chip
            dateRow.addView(chip)
        }
        customDateBtn = TextView(this).apply {
            text = "选日期"
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            setPadding(dp(9), dp(6), dp(9), dp(6))
            setOnClickListener {
                val base = Calendar.getInstance()
                val parts = selectedDueYmd.split("-")
                if (parts.size == 3) {
                    val y = parts[0].toIntOrNull()
                    val m = parts[1].toIntOrNull()
                    val d = parts[2].toIntOrNull()
                    if (y != null && m != null && d != null) base.set(y, m - 1, d)
                }
                DatePickerDialog(
                    this@StarHelmWidgetQuickAddActivity,
                    { _, y, m, d ->
                        selectedDueYmd = StarHelmWidgetStore.formatYmd(y, m, d)
                        userPickedDate = true
                        refreshChips(todayYmd, tomYmd, afterYmd)
                    },
                    base.get(Calendar.YEAR),
                    base.get(Calendar.MONTH),
                    base.get(Calendar.DAY_OF_MONTH)
                ).show()
            }
        }
        dateRow.addView(customDateBtn)
        card.addView(dateRow)

        // Start Date + Time Picker Row (for Multi-day & Timed Tasks!)
        val schedRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { topMargin = dp(8) }
        }
        schedRow.addView(TextView(this).apply {
            text = "排期"
            setTextColor(Color.parseColor("#8C95A8"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            layoutParams = LinearLayout.LayoutParams(dp(34), LinearLayout.LayoutParams.WRAP_CONTENT)
        })
        startChipBtn = TextView(this).apply {
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            setPadding(dp(10), dp(6), dp(10), dp(6))
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { rightMargin = dp(6) }
            setOnClickListener {
                val base = Calendar.getInstance()
                val parts = selectedStartYmd.ifBlank { selectedDueYmd }.split("-")
                if (parts.size == 3) {
                    val y = parts[0].toIntOrNull()
                    val m = parts[1].toIntOrNull()
                    val d = parts[2].toIntOrNull()
                    if (y != null && m != null && d != null) base.set(y, m - 1, d)
                }
                DatePickerDialog(
                    this@StarHelmWidgetQuickAddActivity,
                    { _, y, m, d ->
                        selectedStartYmd = StarHelmWidgetStore.formatYmd(y, m, d)
                        if (selectedDueYmd.isNotBlank() && selectedStartYmd > selectedDueYmd) {
                            selectedDueYmd = selectedStartYmd
                        }
                        refreshChips(todayYmd, tomYmd, afterYmd)
                    },
                    base.get(Calendar.YEAR),
                    base.get(Calendar.MONTH),
                    base.get(Calendar.DAY_OF_MONTH)
                ).show()
            }
            setOnLongClickListener {
                selectedStartYmd = ""
                refreshChips(todayYmd, tomYmd, afterYmd)
                Toast.makeText(this@StarHelmWidgetQuickAddActivity, "已清除开始日期", Toast.LENGTH_SHORT).show()
                true
            }
        }
        timeChipBtn = TextView(this).apply {
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            setPadding(dp(10), dp(6), dp(10), dp(6))
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { rightMargin = dp(6) }
            setOnClickListener {
                val base = Calendar.getInstance()
                val tp = selectedDueTime.split(":")
                val initH = tp.getOrNull(0)?.toIntOrNull() ?: base.get(Calendar.HOUR_OF_DAY)
                val initM = tp.getOrNull(1)?.toIntOrNull() ?: 0
                TimePickerDialog(
                    this@StarHelmWidgetQuickAddActivity,
                    { _, h, m ->
                        selectedDueTime = String.format(Locale.US, "%02d:%02d", h, m)
                        if (selectedDueYmd.isBlank()) {
                            selectedDueYmd = todayYmd
                            userPickedDate = true
                        }
                        refreshChips(todayYmd, tomYmd, afterYmd)
                    },
                    initH,
                    initM,
                    true
                ).show()
            }
            setOnLongClickListener {
                selectedDueTime = ""
                refreshChips(todayYmd, tomYmd, afterYmd)
                Toast.makeText(this@StarHelmWidgetQuickAddActivity, "已设为全天", Toast.LENGTH_SHORT).show()
                true
            }
        }
        val schedScroll = HorizontalScrollView(this).apply {
            isHorizontalScrollBarEnabled = false
            isHorizontalFadingEdgeEnabled = true
            setFadingEdgeLength(dp(20))
            clipToPadding = false
            setPadding(0, 0, dp(12), 0)
            overScrollMode = View.OVER_SCROLL_NEVER
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        }
        val schedInner = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        schedInner.addView(startChipBtn)
        schedInner.addView(timeChipBtn)
        if (readyStations.size > 1) {
            val stBtn = TextView(this).apply {
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
                setPadding(dp(9), dp(6), dp(9), dp(6))
                layoutParams = LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
                ).apply { rightMargin = dp(6) }
                setOnClickListener {
                    selectedStationIdx = (selectedStationIdx + 1) % readyStations.size
                    refreshChips(todayYmd, tomYmd, afterYmd)
                }
            }
            stationChipBtn = stBtn
            schedInner.addView(stBtn)
        }
        if (onlinePeers.size > 1) {
            val hBtn = TextView(this).apply {
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
                setPadding(dp(9), dp(6), dp(9), dp(6))
                setOnClickListener {
                    selectedPeerIdx = (selectedPeerIdx + 1) % onlinePeers.size
                    refreshChips(todayYmd, tomYmd, afterYmd)
                }
            }
            hostChipBtn = hBtn
            schedInner.addView(hBtn)
        }
        schedScroll.addView(schedInner)
        schedRow.addView(schedScroll)
        card.addView(schedRow)

        // Priority Chips Row
        val prioRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { topMargin = dp(8) }
        }
        prioRow.addView(TextView(this).apply {
            text = "优先"
            setTextColor(Color.parseColor("#8C95A8"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            layoutParams = LinearLayout.LayoutParams(dp(34), LinearLayout.LayoutParams.WRAP_CONTENT)
        })
        val prioScroll = HorizontalScrollView(this).apply {
            isHorizontalScrollBarEnabled = false
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        }
        val prioInner = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }
        listOf(0 to "无", 1 to "● 低", 3 to "● 中", 4 to "● 高", 5 to "● 紧急").forEach { (valP, lbl) ->
            val chip = TextView(this).apply {
                text = lbl
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
                setPadding(dp(9), dp(6), dp(9), dp(6))
                layoutParams = LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
                ).apply { rightMargin = dp(5) }
                setOnClickListener {
                    selectedPriority = valP
                    userPickedPriority = true
                    refreshChips(todayYmd, tomYmd, afterYmd)
                }
            }
            prioBtns[valP] = chip
            prioInner.addView(chip)
        }
        prioScroll.addView(prioInner)
        prioRow.addView(prioScroll)
        card.addView(prioRow)

        // Footer Buttons
        val foot = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.END or Gravity.CENTER_VERTICAL
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { topMargin = dp(14) }
        }
        val cancelBtn = TextView(this).apply {
            text = "取消"
            setTextColor(Color.parseColor("#9AA4B7"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13.5f)
            setPadding(dp(12), dp(10), dp(12), dp(10))
            setOnClickListener { finish() }
        }
        var dispatchBtn: TextView? = null
        if (readyStations.isNotEmpty()) {
            dispatchBtn = TextView(this).apply {
                text = "保存并派发"
                setTextColor(Color.parseColor("#C7D2FE"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 13.5f)
                typeface = Typeface.DEFAULT_BOLD
                background = roundBg(Color.parseColor("#286366F1"), 13, Color.parseColor("#55818CF8"), 1)
                setPadding(dp(14), dp(10), dp(14), dp(10))
                layoutParams = LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
                ).apply { rightMargin = dp(8) }
            }
        }
        val saveBtn = TextView(this).apply {
            text = "保存任务"
            setTextColor(Color.WHITE)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 14f)
            typeface = Typeface.DEFAULT_BOLD
            background = GradientDrawable(
                GradientDrawable.Orientation.TOP_BOTTOM,
                intArrayOf(Color.parseColor("#D96366F1"), Color.parseColor("#D94F46E5"))
            ).apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = dp(13).toFloat()
                setStroke(dp(1), Color.parseColor("#38FFFFFF"))
            }
            setPadding(dp(18), dp(10), dp(18), dp(10))
        }
        fun doSaveTask(dispatchAfter: Boolean) {
            if (isSaving) return
            val raw = titleInput.text.toString().trim()
            if (raw.isEmpty()) {
                Toast.makeText(this@StarHelmWidgetQuickAddActivity, "请先输入待办内容", Toast.LENGTH_SHORT).show()
                return
            }
            isSaving = true
            saveBtn.isEnabled = false
            dispatchBtn?.isEnabled = false
            val parsed = parseLocalQuickInput(raw)
            val stationId = if (dispatchAfter) readyStations.getOrNull(selectedStationIdx)?.id.orEmpty() else ""
            val targetPeer = if (dispatchAfter) onlinePeers.getOrNull(selectedPeerIdx) else null
            val targetHostId = targetPeer?.hostId.orEmpty()
            StarHelmWidgetStore.addTaskOffline(
                this@StarHelmWidgetQuickAddActivity,
                parsed.title,
                descInput.text.toString().trim(),
                parsed.dueRaw,
                parsed.priority,
                selectedStartYmd,
                dispatchAfter,
                stationId,
                targetHostId,
            )
            StarHelmWidgetStore.updateAllWidgetTypes(this@StarHelmWidgetQuickAddActivity)
            StarHelmWidgetSyncScheduler.triggerImmediate(
                this@StarHelmWidgetQuickAddActivity,
                if (dispatchAfter) "widget_quick_add_dispatch" else "widget_quick_add",
                force = true
            )
            val stName = readyStations.getOrNull(selectedStationIdx)?.name.orEmpty()
            val peerName = targetPeer?.hostName.orEmpty()
            val msg = if (dispatchAfter) {
                when {
                    peerName.isNotBlank() && stName.isNotBlank() -> "已保存并派发至 \$peerName · \$stName"
                    peerName.isNotBlank() -> "已保存并派发至 \$peerName"
                    stName.isNotBlank() -> "已保存并派发至 \$stName"
                    else -> "已保存并排队派发给 AI"
                }
            } else {
                "已添加到星舵待办"
            }
            Toast.makeText(this@StarHelmWidgetQuickAddActivity, msg, Toast.LENGTH_SHORT).show()
            finish()
        }
        dispatchBtn?.setOnClickListener { doSaveTask(true) }
        saveBtn.setOnClickListener { doSaveTask(false) }
        foot.addView(cancelBtn)
        dispatchBtn?.let { foot.addView(it) }
        foot.addView(saveBtn)
        card.addView(foot)

        scrim.addView(card)
        setContentView(scrim)
        refreshChips(todayYmd, tomYmd, afterYmd)

        titleInput.requestFocus()
        titleInput.postDelayed({
            try {
                val imm = getSystemService(INPUT_METHOD_SERVICE) as? InputMethodManager
                imm?.showSoftInput(titleInput, InputMethodManager.SHOW_IMPLICIT)
            } catch (_: Exception) {}
        }, 120)
    }

    private fun refreshChips(todayYmd: String, tomYmd: String, afterYmd: String) {
        val isCustom = selectedDueYmd.isNotEmpty() && selectedDueYmd != todayYmd && selectedDueYmd != tomYmd && selectedDueYmd != afterYmd
        for ((ymd, tv) in dateBtns) {
            val active = !isCustom && selectedDueYmd == ymd
            tv.background = roundBg(
                if (active) Color.parseColor("#2E6366F1") else Color.parseColor("#12FFFFFF"),
                9,
                if (active) Color.parseColor("#66818CF8") else Color.parseColor("#1AFFFFFF"),
                1
            )
            tv.setTextColor(if (active) Color.parseColor("#E0E7FF") else Color.parseColor("#B6BFCE"))
            tv.typeface = if (active) Typeface.DEFAULT_BOLD else Typeface.DEFAULT
        }
        customDateBtn.text = if (isCustom) selectedDueYmd.substring(5) else "选日期"
        customDateBtn.background = roundBg(
            if (isCustom) Color.parseColor("#2E6366F1") else Color.parseColor("#12FFFFFF"),
            9,
            if (isCustom) Color.parseColor("#66818CF8") else Color.parseColor("#1AFFFFFF"),
            1
        )
        customDateBtn.setTextColor(if (isCustom) Color.parseColor("#E0E7FF") else Color.parseColor("#B6BFCE"))

        val hasStart = selectedStartYmd.isNotBlank()
        startChipBtn.text = if (hasStart) "开始 \${selectedStartYmd.substring(5)}" else "开始日期"
        startChipBtn.background = roundBg(
            if (hasStart) Color.parseColor("#2E6366F1") else Color.parseColor("#12FFFFFF"),
            9,
            if (hasStart) Color.parseColor("#66818CF8") else Color.parseColor("#1AFFFFFF"),
            1
        )
        startChipBtn.setTextColor(if (hasStart) Color.parseColor("#E0E7FF") else Color.parseColor("#B6BFCE"))

        val hasTime = selectedDueTime.isNotBlank()
        timeChipBtn.text = if (hasTime) "⏰ \$selectedDueTime" else "时间: 全天"
        timeChipBtn.background = roundBg(
            if (hasTime) Color.parseColor("#2E6366F1") else Color.parseColor("#12FFFFFF"),
            9,
            if (hasTime) Color.parseColor("#66818CF8") else Color.parseColor("#1AFFFFFF"),
            1
        )
        timeChipBtn.setTextColor(if (hasTime) Color.parseColor("#E0E7FF") else Color.parseColor("#B6BFCE"))

        stationChipBtn?.let { stBtn ->
            val st = readyStations.getOrNull(selectedStationIdx)
            stBtn.text = "● \${st?.name?.take(12) ?: "默认"}"
            stBtn.background = roundBg(Color.parseColor("#14FFFFFF"), 9, Color.parseColor("#24FFFFFF"), 1)
            stBtn.setTextColor(Color.parseColor("#CBD5E1"))
        }

        hostChipBtn?.let { hBtn ->
            val peer = onlinePeers.getOrNull(selectedPeerIdx)
            hBtn.text = "🖥 \${peer?.hostName?.take(14) ?: "默认"} ▾"
            hBtn.background = roundBg(Color.parseColor("#1F6366F1"), 9, Color.parseColor("#45818CF8"), 1)
            hBtn.setTextColor(Color.parseColor("#E0E7FF"))
        }

        for ((p, tv) in prioBtns) {
            val active = selectedPriority == p
            val c = when (p) {
                5 -> Color.parseColor("#F87171")
                4 -> Color.parseColor("#FB923C")
                3 -> Color.parseColor("#FBBF24")
                1 -> Color.parseColor("#60A5FA")
                else -> Color.parseColor("#9AA4B7")
            }
            val bg = if (active) Color.argb(46, Color.red(c), Color.green(c), Color.blue(c)) else Color.parseColor("#14FFFFFF")
            tv.background = roundBg(bg, 9, if (active) c else 0, if (active) 1 else 0)
            tv.setTextColor(if (active || p > 0) c else Color.parseColor("#B6BFCE"))
            tv.typeface = if (active) Typeface.DEFAULT_BOLD else Typeface.DEFAULT
        }
    }
}
`;

const WIDGET_CALENDAR_POPUP_ACTIVITY_KT = `package dev.starhelm.mobile.widget

import android.app.Activity
import android.content.Intent
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.util.TypedValue
import android.view.GestureDetector
import android.view.Gravity
import android.view.MotionEvent
import android.view.View
import android.view.WindowInsets
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast
import java.util.Calendar

/**
 * Commercial-Grade Translucent Floating Monthly Calendar Overlay right over the Android Home Screen!
 * - Chinese Lunar + 24 Solar Terms + 2025-2026 State Council 休/班 badges
 * - Double-tap any date cell -> instant Quick-Add preset for that date
 * - Collapse/Expand 1-Week Strip (persisted)
 * - Multi-day task spans (startYmd..dueYmd) with span bars & range badges
 * - Custom frosted Inline Year/Month 12-Grid Picker (zero jarring stock DatePickerDialog)
 * - Completion Undo Snackbar + Long-Press Agenda Quick Reschedule & AI Dispatch menu
 */
class StarHelmWidgetCalendarPopupActivity : Activity() {

    private var calYear = 2026
    private var calMonth = 11
    private var selectedYmd = ""
    private var weekCollapsed = false
    private var showYmPicker = false
    private var ymPickerYear = 2026

    private var lastTapYmd = ""
    private var lastTapMs = 0L
    private var didInitialRender = false
    private var skipNextOnResumeRender = false
    private var lastRenderedCalKey = ""
    private val cellViewsByYmd = HashMap<String, Triple<FrameLayout, TextView, Boolean>>()
    private var cachedTasksByDate: Map<String, List<WidgetTaskItem>> = emptyMap()
    private var cachedTodayYmd: String = ""

    private val mainHandler = Handler(Looper.getMainLooper())
    private var pendingUndoTaskId = ""
    private var pendingUndoRestoreStatus = "inbox"
    private var undoHideRunnable: Runnable? = null
    private var syncDelayRunnable: Runnable? = null

    private lateinit var scrim: FrameLayout
    private lateinit var monthTitleTv: TextView
    private lateinit var weekToggleBtn: TextView
    private lateinit var ymPickerBox: LinearLayout
    private lateinit var gridBox: LinearLayout
    private lateinit var agendaTitleTv: TextView
    private lateinit var agendaHintTv: TextView
    private lateinit var agendaScroll: ScrollView
    private lateinit var agendaListBox: LinearLayout
    private lateinit var undoBar: LinearLayout
    private lateinit var undoMsgTv: TextView
    private lateinit var confettiOverlay: StarHelmConfettiOverlayView
    private var quickMenuOverlay: FrameLayout? = null
    private val completingTaskIds = HashSet<String>()
    private val pendingRowRemoveRunnables = ArrayList<Runnable>()

    private var isLightTheme = false
    private var glassBlurActive = false
    private val weekdays = arrayOf("一", "二", "三", "四", "五", "六", "日")
    private val wkFull = arrayOf("周日", "周一", "周二", "周三", "周四", "周五", "周六")

    private fun dp(v: Int): Int = TypedValue.applyDimension(
        TypedValue.COMPLEX_UNIT_DIP, v.toFloat(), resources.displayMetrics
    ).toInt()

    private fun roundBg(fillColor: Int, radiusDp: Int, strokeColor: Int = 0, strokeDp: Int = 0): GradientDrawable {
        return GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = dp(radiusDp).toFloat()
            setColor(fillColor)
            if (strokeDp > 0 && strokeColor != 0) setStroke(dp(strokeDp), strokeColor)
        }
    }

    private fun openQuickAddFor(ymd: String) {
        val i = Intent(this, StarHelmWidgetQuickAddActivity::class.java).apply {
            putExtra(StarHelmWidgetQuickAddActivity.EXTRA_PRESET_DUE, ymd)
        }
        startActivity(i)
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        StarHelmLunar.ensureHolidaysLoaded(this)
        val cfg = StarHelmWidgetStore.getConfig(this)
        isLightTheme = cfg.isLight()
        val (y, m, sel) = StarHelmWidgetStore.getCalendarState(this)
        calYear = y
        calMonth = m
        ymPickerYear = y
        selectedYmd = sel
        weekCollapsed = StarHelmWidgetStore.isCalendarWeekCollapsed(this)

        val glass = StarHelmWidgetGlass.applyGlassWindow(
            this,
            blurRadiusDp = 24,
            dimAmount = 0.28f,
            lightTheme = isLightTheme,
        )
        glassBlurActive = glass.blurActive

        val primaryTxt = if (isLightTheme) Color.parseColor("#161B26") else Color.parseColor("#F5F7FA")
        val secondaryTxt = if (isLightTheme) Color.parseColor("#475569") else Color.parseColor("#CFD6E4")
        val mutedTxt = if (isLightTheme) Color.parseColor("#64748B") else Color.parseColor("#8A96B0")
        val pillBg = if (isLightTheme) Color.parseColor("#12161B26") else Color.parseColor("#14FFFFFF")
        val accentTxt = if (isLightTheme) Color.parseColor("#4F46E5") else Color.parseColor("#A5B4FC")
        val dividerCol = if (isLightTheme) Color.parseColor("#14161B26") else Color.parseColor("#14FFFFFF")

        scrim = FrameLayout(this).apply {
            setBackgroundColor(glass.scrimColor)
            setOnClickListener { finish() }
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                setOnApplyWindowInsetsListener { v, insets ->
                    val bars = insets.getInsets(WindowInsets.Type.systemBars())
                    v.setPadding(bars.left, bars.top, bars.right, bars.bottom)
                    insets
                }
            }
        }

        val card = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = StarHelmWidgetGlass.buildGlassCardBackground(
                this@StarHelmWidgetCalendarPopupActivity,
                glass.blurActive,
                isLight = isLightTheme,
                cornerRadiusDp = 24,
            )
            elevation = dp(20).toFloat()
            setPadding(dp(14), dp(14), dp(14), dp(14))
            isClickable = true
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT,
                FrameLayout.LayoutParams.WRAP_CONTENT,
                Gravity.CENTER
            ).apply {
                leftMargin = dp(12)
                rightMargin = dp(12)
            }
        }

        // Top Bar: 2026年12月 ⌄  [收起]  [ < 今天 > ]  [✕]
        val head = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, dp(8))
        }
        monthTitleTv = TextView(this).apply {
            setTextColor(primaryTxt)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 16f)
            typeface = Typeface.DEFAULT_BOLD
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
            setOnClickListener {
                showYmPicker = !showYmPicker
                if (showYmPicker) ymPickerYear = calYear
                renderYmPicker()
                renderCalendar()
            }
        }
        weekToggleBtn = TextView(this).apply {
            setTextColor(accentTxt)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
            typeface = Typeface.DEFAULT_BOLD
            background = roundBg(pillBg, 9)
            setPadding(dp(8), dp(4), dp(8), dp(4))
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { rightMargin = dp(6) }
            setOnClickListener {
                weekCollapsed = !weekCollapsed
                StarHelmWidgetStore.setCalendarWeekCollapsed(this@StarHelmWidgetCalendarPopupActivity, weekCollapsed)
                StarHelmCalendarWidgetProvider.updateAllWidgets(this@StarHelmWidgetCalendarPopupActivity)
                renderCalendar()
            }
        }
        val navPill = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            background = roundBg(pillBg, 10)
            setPadding(dp(3), dp(2), dp(3), dp(2))
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { rightMargin = dp(6) }
        }
        val prevBtn = TextView(this).apply {
            text = "‹"
            setTextColor(secondaryTxt)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 17f)
            setPadding(dp(7), dp(2), dp(7), dp(2))
            setOnClickListener { shiftMonth(-1) }
        }
        val todayBtn = TextView(this).apply {
            text = "今"
            setTextColor(accentTxt)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            typeface = Typeface.DEFAULT_BOLD
            setPadding(dp(6), dp(3), dp(6), dp(3))
            setOnClickListener {
                val now = Calendar.getInstance()
                calYear = now.get(Calendar.YEAR)
                calMonth = now.get(Calendar.MONTH)
                selectedYmd = StarHelmWidgetStore.formatYmd(calYear, calMonth, now.get(Calendar.DAY_OF_MONTH))
                StarHelmWidgetStore.selectCalendarDay(this@StarHelmWidgetCalendarPopupActivity, selectedYmd)
                StarHelmCalendarWidgetProvider.updateAllWidgets(this@StarHelmWidgetCalendarPopupActivity)
                renderCalendar()
            }
        }
        val nextBtn = TextView(this).apply {
            text = "›"
            setTextColor(secondaryTxt)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 17f)
            setPadding(dp(7), dp(2), dp(7), dp(2))
            setOnClickListener { shiftMonth(1) }
        }
        navPill.addView(prevBtn)
        navPill.addView(todayBtn)
        navPill.addView(nextBtn)

        val closeBtn = TextView(this).apply {
            text = "✕"
            setTextColor(mutedTxt)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 16f)
            setPadding(dp(5), dp(2), dp(3), dp(2))
            setOnClickListener { finish() }
        }
        head.addView(monthTitleTv)
        head.addView(weekToggleBtn)
        head.addView(navPill)
        head.addView(closeBtn)
        card.addView(head)

        // Inline Frosted Year/Month 12-Grid Picker (Hidden by default)
        ymPickerBox = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = StarHelmWidgetGlass.buildGlassSurface(
                this@StarHelmWidgetCalendarPopupActivity,
                cornerRadiusDp = 14,
                isLight = isLightTheme,
                indigoTinted = false,
            )
            setPadding(dp(10), dp(10), dp(10), dp(10))
            visibility = View.GONE
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { bottomMargin = dp(8) }
        }
        card.addView(ymPickerBox)

        // Weekdays row
        val wkRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, 0, 0, dp(4))
        }
        weekdays.forEach { w ->
            wkRow.addView(TextView(this).apply {
                text = w
                gravity = Gravity.CENTER
                setTextColor(mutedTxt)
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
                layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
            })
        }
        card.addView(wkRow)

        gridBox = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        card.addView(gridBox)

        // Divider + Selected Day Agenda Header
        card.addView(View(this).apply {
            setBackgroundColor(dividerCol)
            layoutParams = LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, 1).apply {
                topMargin = dp(6)
                bottomMargin = dp(7)
            }
        })

        val agHead = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, dp(2))
        }
        agendaTitleTv = TextView(this).apply {
            setTextColor(primaryTxt)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
            typeface = Typeface.DEFAULT_BOLD
            isSingleLine = true
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        }
        val addDayBtn = TextView(this).apply {
            text = "+ 添加"
            setTextColor(accentTxt)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            typeface = Typeface.DEFAULT_BOLD
            background = roundBg(Color.parseColor("#246366F1"), 10, Color.parseColor("#45818CF8"), 1)
            setPadding(dp(10), dp(4), dp(10), dp(4))
            setOnClickListener { openQuickAddFor(selectedYmd) }
        }
        agHead.addView(agendaTitleTv)
        agHead.addView(addDayBtn)
        card.addView(agHead)

        agendaHintTv = TextView(this).apply {
            text = "双击日期可新建 · 长按任务可改期/置顶/派发"
            setTextColor(mutedTxt)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 10.5f)
            setPadding(0, 0, 0, dp(6))
        }
        card.addView(agendaHintTv)

        agendaScroll = ScrollView(this).apply {
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT
            )
        }
        agendaListBox = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        agendaScroll.addView(agendaListBox)
        card.addView(agendaScroll)

        // Inline Completion Undo Snackbar
        undoBar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            background = roundBg(Color.parseColor("#E6131A2E"), 12, Color.parseColor("#55818CF8"), 1)
            setPadding(dp(12), dp(9), dp(12), dp(9))
            visibility = View.GONE
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { topMargin = dp(8) }
        }
        undoMsgTv = TextView(this).apply {
            setTextColor(Color.parseColor("#E2E8F0"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
            isSingleLine = true
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        }
        val undoActionBtn = TextView(this).apply {
            text = "撤销"
            setTextColor(Color.parseColor("#A5B4FC"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
            typeface = Typeface.DEFAULT_BOLD
            setPadding(dp(10), dp(2), dp(4), dp(2))
            setOnClickListener { undoLastCompletion() }
        }
        undoBar.addView(undoMsgTv)
        undoBar.addView(undoActionBtn)
        card.addView(undoBar)

        confettiOverlay = StarHelmConfettiOverlayView(this).apply {
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT,
                FrameLayout.LayoutParams.MATCH_PARENT
            )
        }
        scrim.addView(card)
        scrim.addView(confettiOverlay)
        setContentView(scrim)
        renderCalendar()
        didInitialRender = true
        skipNextOnResumeRender = true
    }

    override fun onResume() {
        super.onResume()
        if (skipNextOnResumeRender) {
            skipNextOnResumeRender = false
            return
        }
        renderCalendar()
    }

    override fun onDestroy() {
        undoHideRunnable?.let { mainHandler.removeCallbacks(it) }
        val pendingSync = syncDelayRunnable
        if (pendingSync != null) {
            mainHandler.removeCallbacks(pendingSync)
            syncDelayRunnable = null
            StarHelmWidgetSyncScheduler.triggerImmediate(applicationContext, "widget_cal_close_flush", force = true)
        }
        for (r in pendingRowRemoveRunnables) mainHandler.removeCallbacks(r)
        pendingRowRemoveRunnables.clear()
        completingTaskIds.clear()
        if (::confettiOverlay.isInitialized) confettiOverlay.clearAnimations()
        super.onDestroy()
    }

    private fun renderYmPicker() {
        ymPickerBox.removeAllViews()
        ymPickerBox.visibility = if (showYmPicker) View.VISIBLE else View.GONE
        if (!showYmPicker) return

        val primaryTxt = if (isLightTheme) Color.parseColor("#161B26") else Color.parseColor("#F5F7FA")
        val secondaryTxt = if (isLightTheme) Color.parseColor("#475569") else Color.parseColor("#C2CAD8")
        val cellBg = if (isLightTheme) Color.parseColor("#10161B26") else Color.parseColor("#14FFFFFF")

        val yearRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, dp(8))
        }
        yearRow.addView(TextView(this).apply {
            text = "‹"
            setTextColor(secondaryTxt)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 18f)
            gravity = Gravity.CENTER
            setPadding(dp(12), dp(2), dp(12), dp(2))
            setOnClickListener {
                ymPickerYear--
                renderYmPicker()
            }
        })
        yearRow.addView(TextView(this).apply {
            text = "\${ymPickerYear}年"
            setTextColor(primaryTxt)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 14.5f)
            typeface = Typeface.DEFAULT_BOLD
            gravity = Gravity.CENTER
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        })
        yearRow.addView(TextView(this).apply {
            text = "›"
            setTextColor(secondaryTxt)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 18f)
            gravity = Gravity.CENTER
            setPadding(dp(12), dp(2), dp(12), dp(2))
            setOnClickListener {
                ymPickerYear++
                renderYmPicker()
            }
        })
        ymPickerBox.addView(yearRow)

        for (rowIdx in 0 until 3) {
            val row = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                layoutParams = LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
                ).apply { if (rowIdx < 2) bottomMargin = dp(6) }
            }
            for (colIdx in 0 until 4) {
                val m0 = rowIdx * 4 + colIdx
                val active = (ymPickerYear == calYear && m0 == calMonth)
                val btn = TextView(this).apply {
                    text = "\${m0 + 1}月"
                    gravity = Gravity.CENTER
                    setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
                    typeface = if (active) Typeface.DEFAULT_BOLD else Typeface.DEFAULT
                    setTextColor(if (active) Color.WHITE else primaryTxt)
                    background = roundBg(if (active) Color.parseColor("#4C8DFF") else cellBg, 9)
                    setPadding(0, dp(8), 0, dp(8))
                    layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply {
                        if (colIdx < 3) rightMargin = dp(6)
                    }
                    setOnClickListener {
                        calYear = ymPickerYear
                        calMonth = m0
                        val now = Calendar.getInstance()
                        val day = if (calYear == now.get(Calendar.YEAR) && calMonth == now.get(Calendar.MONTH)) {
                            now.get(Calendar.DAY_OF_MONTH)
                        } else 1
                        selectedYmd = StarHelmWidgetStore.formatYmd(calYear, calMonth, day)
                        StarHelmWidgetStore.selectCalendarDay(this@StarHelmWidgetCalendarPopupActivity, selectedYmd)
                        StarHelmCalendarWidgetProvider.updateAllWidgets(this@StarHelmWidgetCalendarPopupActivity)
                        showYmPicker = false
                        renderYmPicker()
                        renderCalendar()
                    }
                }
                row.addView(btn)
            }
            ymPickerBox.addView(row)
        }
    }

    private fun shiftMonth(delta: Int) {
        val c = Calendar.getInstance().apply { set(calYear, calMonth, 1); add(Calendar.MONTH, delta) }
        calYear = c.get(Calendar.YEAR)
        calMonth = c.get(Calendar.MONTH)
        val now = Calendar.getInstance()
        selectedYmd = if (calYear == now.get(Calendar.YEAR) && calMonth == now.get(Calendar.MONTH)) {
            StarHelmWidgetStore.formatYmd(calYear, calMonth, now.get(Calendar.DAY_OF_MONTH))
        } else {
            StarHelmWidgetStore.formatYmd(calYear, calMonth, 1)
        }
        StarHelmWidgetStore.selectCalendarDay(this, selectedYmd)
        StarHelmCalendarWidgetProvider.updateAllWidgets(this)
        renderCalendar()
    }

    private fun triggerCompleteWithUndo(item: WidgetTaskItem, cbView: TextView? = null, rowView: View? = null) {
        if (!completingTaskIds.add(item.id)) return
        syncDelayRunnable?.let { mainHandler.removeCallbacks(it) }
        undoHideRunnable?.let { mainHandler.removeCallbacks(it) }

        StarHelmCelebrationFx.playSuccessFeedback(this, cbView)
        if (cbView != null && ::confettiOverlay.isInitialized) {
            val (cx, cy) = StarHelmCelebrationFx.viewCenterInOverlay(cbView, confettiOverlay)
            confettiOverlay.burst(cx, cy, showCheckRipple = true)
        }

        pendingUndoTaskId = item.id
        pendingUndoRestoreStatus = item.status.ifBlank { "inbox" }
        StarHelmWidgetStore.markTaskCompletedOffline(this, item.id)
        StarHelmWidgetStore.updateAllWidgetTypes(this)

        val shortTtl = if (item.title.length > 14) item.title.take(14) + "…" else item.title
        undoMsgTv.text = "已完成「\$shortTtl」"
        undoBar.visibility = View.VISIBLE

        val hideRun = Runnable {
            undoBar.visibility = View.GONE
            pendingUndoTaskId = ""
        }
        undoHideRunnable = hideRun
        mainHandler.postDelayed(hideRun, 4000L)

        val syncRun = Runnable {
            syncDelayRunnable = null
            StarHelmWidgetSyncScheduler.triggerImmediate(applicationContext, "widget_cal_complete", force = true)
        }
        syncDelayRunnable = syncRun
        mainHandler.postDelayed(syncRun, 4200L)

        if (cbView != null && rowView != null) {
            cbView.isEnabled = false
            rowView.isEnabled = false
            cbView.text = "✓"
            cbView.background = roundBg(Color.parseColor("#22C55E"), 4, Color.parseColor("#34D399"), 1)
            cbView.animate().cancel()
            cbView.scaleX = 0.78f
            cbView.scaleY = 0.78f
            cbView.animate()
                .scaleX(1.22f)
                .scaleY(1.22f)
                .setDuration(90L)
                .withEndAction {
                    cbView.animate().scaleX(1f).scaleY(1f).setDuration(90L).start()
                }
                .start()

            rowView.animate().cancel()
            rowView.animate()
                .alpha(0f)
                .translationX(dp(36).toFloat())
                .setDuration(200L)
                .start()

            val refreshRun = Runnable {
                completingTaskIds.remove(item.id)
                if (!isFinishing && !isDestroyed) renderCalendar()
            }
            pendingRowRemoveRunnables.add(refreshRun)
            mainHandler.postDelayed(refreshRun, 210L)
        } else {
            completingTaskIds.remove(item.id)
            renderCalendar()
        }
    }

    private fun undoLastCompletion() {
        val tid = pendingUndoTaskId
        if (tid.isBlank()) return
        undoHideRunnable?.let { mainHandler.removeCallbacks(it) }
        syncDelayRunnable?.let { mainHandler.removeCallbacks(it) }
        for (r in pendingRowRemoveRunnables) mainHandler.removeCallbacks(r)
        pendingRowRemoveRunnables.clear()
        completingTaskIds.clear()
        pendingUndoTaskId = ""
        undoBar.visibility = View.GONE
        StarHelmWidgetStore.undoOrReopenTaskOffline(this, tid, pendingUndoRestoreStatus)
        StarHelmWidgetStore.updateAllWidgetTypes(this)
        StarHelmWidgetSyncScheduler.triggerImmediate(applicationContext, "widget_cal_undo", force = true)
        Toast.makeText(this, "已撤销完成", Toast.LENGTH_SHORT).show()
        renderCalendar()
    }

    private fun dismissQuickMenu() {
        quickMenuOverlay?.let { scrim.removeView(it) }
        quickMenuOverlay = null
    }

    private fun showAgendaQuickMenu(item: WidgetTaskItem) {
        dismissQuickMenu()
        val now = Calendar.getInstance()
        val todayYmd = StarHelmWidgetStore.formatYmd(now.get(Calendar.YEAR), now.get(Calendar.MONTH), now.get(Calendar.DAY_OF_MONTH))
        val tomCal = Calendar.getInstance().apply { add(Calendar.DAY_OF_MONTH, 1) }
        val tomYmd = StarHelmWidgetStore.formatYmd(tomCal.get(Calendar.YEAR), tomCal.get(Calendar.MONTH), tomCal.get(Calendar.DAY_OF_MONTH))
        val wkCal = Calendar.getInstance().apply { add(Calendar.DAY_OF_MONTH, 7) }
        val nextWeekYmd = StarHelmWidgetStore.formatYmd(wkCal.get(Calendar.YEAR), wkCal.get(Calendar.MONTH), wkCal.get(Calendar.DAY_OF_MONTH))
        val readyStations = StarHelmWidgetStore.loadStations(this).filter { it.ready }

        val overlay = FrameLayout(this).apply {
            setBackgroundColor(Color.parseColor("#6605070E"))
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT, FrameLayout.LayoutParams.MATCH_PARENT
            )
            setOnClickListener { dismissQuickMenu() }
        }
        val primaryTxt = if (isLightTheme) Color.parseColor("#161B26") else Color.parseColor("#F5F7FA")
        val mutedTxt = if (isLightTheme) Color.parseColor("#64748B") else Color.parseColor("#94A3B8")
        val divCol = if (isLightTheme) Color.parseColor("#14161B26") else Color.parseColor("#14FFFFFF")

        val sheet = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = StarHelmWidgetGlass.buildGlassCardBackground(
                this@StarHelmWidgetCalendarPopupActivity,
                glassBlurActive,
                isLight = isLightTheme,
                cornerRadiusDp = 20,
            )
            elevation = dp(18).toFloat()
            setPadding(dp(14), dp(12), dp(14), dp(12))
            isClickable = true
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT,
                FrameLayout.LayoutParams.WRAP_CONTENT,
                Gravity.BOTTOM
            ).apply {
                leftMargin = dp(16)
                rightMargin = dp(16)
                bottomMargin = dp(24)
            }
        }
        sheet.addView(TextView(this).apply {
            text = item.title
            setTextColor(mutedTxt)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
            typeface = Typeface.DEFAULT_BOLD
            isSingleLine = true
            setPadding(dp(6), dp(2), dp(6), dp(8))
        })

        fun addMenuRow(label: String, color: Int = primaryTxt, onClick: () -> Unit) {
            sheet.addView(View(this).apply {
                setBackgroundColor(divCol)
                layoutParams = LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, 1)
            })
            sheet.addView(TextView(this).apply {
                text = label
                setTextColor(color)
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 14.5f)
                setPadding(dp(8), dp(11), dp(8), dp(11))
                setOnClickListener {
                    dismissQuickMenu()
                    onClick()
                }
            })
        }

        fun rescheduleTo(targetYmd: String, label: String) {
            val clock = StarHelmWidgetStore.extractClockTime(item.dueAt)
            val nextDue = if (clock.isNotBlank()) "\$targetYmd \$clock" else targetYmd
            StarHelmWidgetStore.editTaskOffline(this, item.id, due = nextDue)
            StarHelmWidgetStore.updateAllWidgetTypes(this)
            StarHelmWidgetSyncScheduler.triggerImmediate(applicationContext, "widget_cal_reschedule", force = true)
            Toast.makeText(this, "已改期至\$label", Toast.LENGTH_SHORT).show()
            renderCalendar()
        }

        addMenuRow("改到今天") { rescheduleTo(todayYmd, "今天") }
        addMenuRow("改到明天") { rescheduleTo(tomYmd, "明天") }
        addMenuRow("改到下周 (\$nextWeekYmd)") { rescheduleTo(nextWeekYmd, "下周") }
        addMenuRow(if (item.pinned) "取消置顶" else "★ 置顶任务", Color.parseColor("#FBBF24")) {
            val pinned = StarHelmWidgetStore.togglePinTaskOffline(this, item.id)
            StarHelmWidgetStore.updateAllWidgetTypes(this)
            StarHelmWidgetSyncScheduler.triggerImmediate(applicationContext, "widget_cal_pin", force = true)
            Toast.makeText(this, if (pinned) "已置顶" else "已取消置顶", Toast.LENGTH_SHORT).show()
            renderCalendar()
        }
        val dispatchLbl = if (readyStations.size == 1) "⚡ 派给 AI (\${readyStations[0].name})" else "⚡ 派给 AI"
        addMenuRow(dispatchLbl, Color.parseColor("#60A5FA")) {
            val stId = readyStations.firstOrNull()?.id.orEmpty()
            StarHelmWidgetStore.dispatchTaskOffline(this, item.id, stId)
            StarHelmWidgetStore.updateAllWidgetTypes(this)
            StarHelmWidgetSyncScheduler.triggerImmediate(applicationContext, "widget_cal_dispatch", force = true)
            Toast.makeText(this, "已排队派发给 AI", Toast.LENGTH_SHORT).show()
            renderCalendar()
        }
        addMenuRow("查看详情", Color.parseColor("#93C5FD")) {
            val i = Intent(this, StarHelmWidgetTaskDetailActivity::class.java).apply {
                putExtra(StarHelmWidgetProvider.EXTRA_TASK_ID, item.id)
                putExtra(StarHelmWidgetProvider.EXTRA_LIST_SOURCE, "calendar")
            }
            startActivity(i)
        }

        overlay.addView(sheet)
        scrim.addView(overlay)
        quickMenuOverlay = overlay
    }

    private fun updateSelectedDayInPlace(prevYmd: String, nextYmd: String): Boolean {
        if (weekCollapsed) return false
        val nextCell = cellViewsByYmd[nextYmd] ?: return false
        cellViewsByYmd[prevYmd]?.let { (oldFrame, oldNumTv, oldIsToday) ->
            oldFrame.background = null
            oldNumTv.typeface = if (oldIsToday) Typeface.DEFAULT_BOLD else Typeface.DEFAULT
        }
        nextCell.first.background = roundBg(Color.parseColor("#264C8DFF"), 8, Color.parseColor("#994C8DFF"), 1)
        nextCell.second.typeface = Typeface.DEFAULT_BOLD
        renderAgendaOnly()
        return true
    }

    private fun renderCalendar() {
        val primaryTxt = if (isLightTheme) Color.parseColor("#161B26") else Color.parseColor("#ECEFF5")
        val mutedTxt = if (isLightTheme) Color.parseColor("#64748B") else Color.parseColor("#8891A3")
        val dimTxt = if (isLightTheme) Color.parseColor("#9DA5B4") else Color.parseColor("#565E70")

        monthTitleTv.text = "\${calYear}年\${calMonth + 1}月 \${if (showYmPicker) "▴" else "▾"}"
        weekToggleBtn.text = if (weekCollapsed) "展开月历" else "收起月历"
        gridBox.removeAllViews()
        cellViewsByYmd.clear()

        val now = Calendar.getInstance()
        val todayYmd = StarHelmWidgetStore.formatYmd(now.get(Calendar.YEAR), now.get(Calendar.MONTH), now.get(Calendar.DAY_OF_MONTH))
        cachedTodayYmd = todayYmd
        lastRenderedCalKey = "\$calYear-\$calMonth-\$weekCollapsed-\$todayYmd"
        val allTasks = StarHelmWidgetStore.loadAllActiveItems(this)

        val first = Calendar.getInstance().apply { set(calYear, calMonth, 1) }
        val startWd = (first.get(Calendar.DAY_OF_WEEK) + 5) % 7
        val daysInMonth = first.getActualMaximum(Calendar.DAY_OF_MONTH)
        val totalRows = if (startWd + daysInMonth > 35) 6 else 5
        val cursor = Calendar.getInstance().apply { set(calYear, calMonth, 1); add(Calendar.DAY_OF_MONTH, -startWd) }

        // Pre-compute cells so we know which row holds selectedYmd when collapsed!
        data class CellData(val y: Int, val m0: Int, val d: Int, val ymd: String)
        val gridCells = ArrayList<CellData>(totalRows * 7)
        val visibleYmdSet = HashSet<String>(totalRows * 7 + 2)
        var selectedRowIdx = 0
        for (idx in 0 until totalRows * 7) {
            val cy = cursor.get(Calendar.YEAR)
            val cm = cursor.get(Calendar.MONTH)
            val cd = cursor.get(Calendar.DAY_OF_MONTH)
            val ymd = StarHelmWidgetStore.formatYmd(cy, cm, cd)
            if (ymd == selectedYmd) selectedRowIdx = idx / 7
            visibleYmdSet.add(ymd)
            gridCells.add(CellData(cy, cm, cd, ymd))
            cursor.add(Calendar.DAY_OF_MONTH, 1)
        }
        visibleYmdSet.add(selectedYmd)

        // Pre-bucket calendar tasks by date ONCE instead of 42x allTasks.filter(...)
        val tasksByDate = HashMap<String, MutableList<WidgetTaskItem>>()
        for (task in allTasks) {
            if (task.startYmd.isNotBlank() && task.dueYmd.isNotBlank() && task.startYmd < task.dueYmd) {
                for (ymd in visibleYmdSet) {
                    if (ymd >= task.startYmd && ymd <= task.dueYmd) {
                        tasksByDate.getOrPut(ymd) { ArrayList() }.add(task)
                    }
                }
            } else {
                val singleYmd = task.dueYmd.ifBlank { task.startYmd }
                if (singleYmd.isNotBlank() && visibleYmdSet.contains(singleYmd)) {
                    tasksByDate.getOrPut(singleYmd) { ArrayList() }.add(task)
                }
            }
        }
        cachedTasksByDate = tasksByDate

        for (r in 0 until totalRows) {
            if (weekCollapsed && r != selectedRowIdx) continue
            val rowView = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                layoutParams = LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
                ).apply { bottomMargin = dp(3) }
            }
            for (c in 0 until 7) {
                val cellData = gridCells[r * 7 + c]
                val ymd = cellData.ymd
                val inMonth = cellData.m0 == calMonth
                val isToday = ymd == todayYmd
                val isSel = ymd == selectedYmd
                val dayItems = tasksByDate[ymd] ?: emptyList()
                val hasSpan = dayItems.any { it.spanLabel.isNotBlank() }
                val lInfo = StarHelmLunar.getDayInfo(cellData.y, cellData.m0 + 1, cellData.d)

                val cellFrame = FrameLayout(this).apply {
                    background = if (isSel) roundBg(Color.parseColor("#264C8DFF"), 8, Color.parseColor("#994C8DFF"), 1) else null
                    layoutParams = LinearLayout.LayoutParams(0, dp(52), 1f)
                }

                val cellInner = LinearLayout(this).apply {
                    orientation = LinearLayout.VERTICAL
                    gravity = Gravity.CENTER_HORIZONTAL
                    setPadding(dp(2), dp(3), dp(2), dp(2))
                    layoutParams = FrameLayout.LayoutParams(
                        FrameLayout.LayoutParams.MATCH_PARENT, FrameLayout.LayoutParams.MATCH_PARENT
                    )
                }

                val numTv = TextView(this).apply {
                    text = cellData.d.toString()
                    gravity = Gravity.CENTER
                    setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
                    typeface = if (isToday || isSel) Typeface.DEFAULT_BOLD else Typeface.DEFAULT
                    setTextColor(when {
                        isToday -> Color.WHITE
                        inMonth -> primaryTxt
                        else -> dimTxt
                    })
                    if (isToday) background = roundBg(Color.parseColor("#4C8DFF"), 11)
                    layoutParams = LinearLayout.LayoutParams(dp(22), dp(22))
                }
                cellInner.addView(numTv)
                cellViewsByYmd[ymd] = Triple(cellFrame, numTv, isToday)

                // Lunar / Festival / Solar Term sub-label
                if (lInfo.subLabel.isNotBlank()) {
                    val subCol = when {
                        lInfo.isFestivalOrTerm -> if (isLightTheme) Color.parseColor("#2563EB") else Color.parseColor("#7BB4FF")
                        inMonth -> mutedTxt
                        else -> dimTxt
                    }
                    cellInner.addView(TextView(this).apply {
                        text = lInfo.subLabel.take(3)
                        gravity = Gravity.CENTER
                        isSingleLine = true
                        setTextSize(TypedValue.COMPLEX_UNIT_SP, 8.5f)
                        setTextColor(subCol)
                    })
                }

                // Task indicator: multi-day span bar or priority dot/count
                if (dayItems.isNotEmpty()) {
                    val top = dayItems[0]
                    val dotColor = when {
                        top.priority >= 5 -> Color.parseColor("#F87171")
                        top.priority >= 3 -> Color.parseColor("#FBBF24")
                        hasSpan -> Color.parseColor("#818CF8")
                        else -> Color.parseColor("#60A5FA")
                    }
                    if (hasSpan) {
                        cellInner.addView(View(this).apply {
                            background = roundBg(dotColor, 2)
                            layoutParams = LinearLayout.LayoutParams(
                                LinearLayout.LayoutParams.MATCH_PARENT, dp(3)
                            ).apply {
                                leftMargin = dp(2)
                                rightMargin = dp(2)
                                topMargin = dp(2)
                            }
                        })
                    } else {
                        cellInner.addView(TextView(this).apply {
                            text = if (dayItems.size > 1) "\${dayItems.size}项" else "•"
                            gravity = Gravity.CENTER
                            setTextSize(TypedValue.COMPLEX_UNIT_SP, 8.5f)
                            setTextColor(dotColor)
                            typeface = Typeface.DEFAULT_BOLD
                        })
                    }
                }
                cellFrame.addView(cellInner)

                // Top-right 休 / 班 statutory badge
                if (lInfo.statutory == "rest" || lInfo.statutory == "work") {
                    val isRest = lInfo.statutory == "rest"
                    cellFrame.addView(TextView(this).apply {
                        text = if (isRest) "休" else "班"
                        setTextSize(TypedValue.COMPLEX_UNIT_SP, 7.5f)
                        typeface = Typeface.DEFAULT_BOLD
                        setTextColor(if (isRest) Color.parseColor("#34D399") else Color.parseColor("#FB923C"))
                        layoutParams = FrameLayout.LayoutParams(
                            FrameLayout.LayoutParams.WRAP_CONTENT,
                            FrameLayout.LayoutParams.WRAP_CONTENT,
                            Gravity.TOP or Gravity.END
                        ).apply {
                            topMargin = dp(2)
                            rightMargin = dp(2)
                        }
                    })
                }

                // Double-tap cell -> QuickAdd for that date (GestureDetector + rapid 2-tap fallback < 420ms!)
                val detector = GestureDetector(this, object : GestureDetector.SimpleOnGestureListener() {
                    override fun onDown(e: MotionEvent): Boolean = true
                    override fun onDoubleTap(e: MotionEvent): Boolean {
                        selectedYmd = ymd
                        StarHelmWidgetStore.selectCalendarDay(this@StarHelmWidgetCalendarPopupActivity, ymd)
                        openQuickAddFor(ymd)
                        return true
                    }
                    override fun onSingleTapUp(e: MotionEvent): Boolean {
                        val nowMs = System.currentTimeMillis()
                        if (lastTapYmd == ymd && (nowMs - lastTapMs) in 0L..420L) {
                            lastTapYmd = ""
                            lastTapMs = 0L
                            selectedYmd = ymd
                            StarHelmWidgetStore.selectCalendarDay(this@StarHelmWidgetCalendarPopupActivity, ymd)
                            openQuickAddFor(ymd)
                            return true
                        }
                        lastTapYmd = ymd
                        lastTapMs = nowMs
                        val prevYmd = selectedYmd
                        selectedYmd = ymd
                        StarHelmWidgetStore.selectCalendarDay(this@StarHelmWidgetCalendarPopupActivity, ymd)
                        StarHelmCalendarWidgetProvider.updateAllWidgets(this@StarHelmWidgetCalendarPopupActivity)
                        if (!updateSelectedDayInPlace(prevYmd, ymd)) {
                            renderCalendar()
                        }
                        return true
                    }
                })
                cellFrame.setOnTouchListener { _, ev -> detector.onTouchEvent(ev) }

                rowView.addView(cellFrame)
            }
            gridBox.addView(rowView)
        }

        renderAgendaOnly()
    }

    private fun renderAgendaOnly() {
        val primaryTxt = if (isLightTheme) Color.parseColor("#161B26") else Color.parseColor("#ECEFF5")
        val mutedTxt = if (isLightTheme) Color.parseColor("#64748B") else Color.parseColor("#8891A3")
        val todayYmd = cachedTodayYmd.ifBlank {
            val now = Calendar.getInstance()
            StarHelmWidgetStore.formatYmd(now.get(Calendar.YEAR), now.get(Calendar.MONTH), now.get(Calendar.DAY_OF_MONTH))
        }
        // Render Day Agenda (multi-day span aware) from pre-bucketed map
        val selItems = cachedTasksByDate[selectedYmd]
            ?: StarHelmWidgetStore.loadItemsForDate(this, selectedYmd)
        val parts = selectedYmd.split("-")
        val headerTxt = if (parts.size == 3) {
            val y = parts[0].toIntOrNull() ?: calYear
            val m = parts[1].toIntOrNull() ?: (calMonth + 1)
            val d = parts[2].toIntOrNull() ?: 1
            val c = Calendar.getInstance().apply { set(y, m - 1, d) }
            val lInfo = StarHelmLunar.getDayInfo(y, m, d)
            val rel = if (selectedYmd == todayYmd) " · 今天" else ""
            val lunarPart = if (lInfo.lunarFull.isNotBlank()) " · 农历\${lInfo.lunarFull}" else ""
            val statPart = when (lInfo.statutory) {
                "rest" -> " [休]"
                "work" -> " [班]"
                else -> ""
            }
            "\${m}月\${d}日 \${wkFull[c.get(Calendar.DAY_OF_WEEK) - 1]}\${rel}\${lunarPart}\${statPart} (\${selItems.size})"
        } else "$selectedYmd (\${selItems.size})"
        agendaTitleTv.text = headerTxt

        agendaListBox.removeAllViews()
        val maxAgendaH = if (weekCollapsed) dp(340) else dp(200)
        val wrapThreshold = if (weekCollapsed) 7 else 4
        agendaScroll.layoutParams = LinearLayout.LayoutParams(
            LinearLayout.LayoutParams.MATCH_PARENT,
            if (selItems.size > wrapThreshold) maxAgendaH else LinearLayout.LayoutParams.WRAP_CONTENT
        )
        if (selItems.isEmpty()) {
            agendaListBox.addView(TextView(this).apply {
                text = "当日暂无待办 · 双击日期或点「+ 添加」快速记录"
                setTextColor(mutedTxt)
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
                gravity = Gravity.CENTER
                setPadding(dp(8), dp(18), dp(8), dp(18))
            })
        } else {
            for (item in selItems) {
                val r = LinearLayout(this).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    setPadding(dp(4), dp(8), dp(4), dp(8))
                    setOnLongClickListener {
                        showAgendaQuickMenu(item)
                        true
                    }
                }
                val cbColor = when {
                    item.priority >= 5 -> Color.parseColor("#E5534B")
                    item.priority >= 3 -> Color.parseColor("#E3A018")
                    item.priority >= 1 -> Color.parseColor("#4C8DFF")
                    else -> Color.parseColor("#7A808E")
                }
                val cb = TextView(this).apply {
                    text = ""
                    gravity = Gravity.CENTER
                    setTextColor(Color.WHITE)
                    setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
                    typeface = Typeface.DEFAULT_BOLD
                    includeFontPadding = false
                    background = roundBg(Color.TRANSPARENT, 4, cbColor, 2)
                    layoutParams = LinearLayout.LayoutParams(dp(18), dp(18)).apply { rightMargin = dp(10) }
                    setOnClickListener { triggerCompleteWithUndo(item, this, r) }
                }
                val ttl = TextView(this).apply {
                    text = if (item.pinned) "★ \${item.title}" else item.title
                    setTextColor(primaryTxt)
                    setTextSize(TypedValue.COMPLEX_UNIT_SP, 14f)
                    isSingleLine = true
                    layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
                    setOnClickListener {
                        val i = Intent(this@StarHelmWidgetCalendarPopupActivity, StarHelmWidgetTaskDetailActivity::class.java).apply {
                            putExtra(StarHelmWidgetProvider.EXTRA_TASK_ID, item.id)
                            putExtra(StarHelmWidgetProvider.EXTRA_LIST_SOURCE, "calendar")
                        }
                        startActivity(i)
                    }
                    setOnLongClickListener {
                        showAgendaQuickMenu(item)
                        true
                    }
                }
                r.addView(cb)
                r.addView(ttl)
                val hostBadgeLabel = when {
                    item.ownerHostName.isNotBlank() -> "🖥 \${item.ownerHostName.take(8)}"
                    item.targetHostName.isNotBlank() -> "⏰ → \${item.targetHostName.take(8)}"
                    else -> ""
                }
                if (hostBadgeLabel.isNotBlank()) {
                    r.addView(TextView(this).apply {
                        text = hostBadgeLabel
                        setTextColor(if (isLightTheme) Color.parseColor("#475569") else Color.parseColor("#94A3B8"))
                        setTextSize(TypedValue.COMPLEX_UNIT_SP, 10.5f)
                        isSingleLine = true
                        background = roundBg(
                            if (isLightTheme) Color.parseColor("#14161B26") else Color.parseColor("#1AFFFFFF"),
                            6
                        )
                        setPadding(dp(5), dp(2), dp(5), dp(2))
                        layoutParams = LinearLayout.LayoutParams(
                            LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
                        ).apply { leftMargin = dp(5) }
                    })
                }
                if (item.spanLabel.isNotBlank()) {
                    r.addView(TextView(this).apply {
                        text = item.spanLabel
                        setTextColor(Color.parseColor("#C7D2FE"))
                        setTextSize(TypedValue.COMPLEX_UNIT_SP, 10.5f)
                        background = roundBg(Color.parseColor("#336366F1"), 6)
                        setPadding(dp(6), dp(2), dp(6), dp(2))
                        layoutParams = LinearLayout.LayoutParams(
                            LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
                        ).apply { leftMargin = dp(6) }
                    })
                } else if (item.dueLabel.isNotBlank()) {
                    r.addView(TextView(this).apply {
                        text = item.dueLabel
                        setTextColor(if (item.overdue) Color.parseColor("#F87171") else Color.parseColor("#7BB4FF"))
                        setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
                        setPadding(dp(8), 0, 0, 0)
                    })
                }
                agendaListBox.addView(r)
            }
        }
    }
}
`;

const WIDGET_TASK_DETAIL_ACTIVITY_KT = `package dev.starhelm.mobile.widget

import android.app.Activity
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.os.Build
import android.os.Bundle
import android.text.SpannableStringBuilder
import android.text.Spanned
import android.text.style.ForegroundColorSpan
import android.text.style.RelativeSizeSpan
import android.text.style.StyleSpan
import android.text.util.Linkify
import android.util.TypedValue
import android.view.Gravity
import android.view.MotionEvent
import android.view.View
import android.view.WindowInsets
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast
import kotlin.math.abs

/**
 * Rich Translucent Floating Task Detail Card over the Home Screen!
 * - Shows full task metadata (status, priority, source, assignee, due time, tags, repo/station/model,
 *   split/release/checkpoint, updated time), formatted Markdown description, and AI progress summary
 *   so users rarely need to jump into StarHelm MainActivity.
 * - Supports vertical swipe UP/DOWN (and ▲ / ▼ buttons) to switch between tasks seamlessly!
 */
class StarHelmWidgetTaskDetailActivity : Activity() {
    companion object {
        private val MD_HEADING_PREFIX_RE = Regex("^#{1,3}\\\\s+")
    }

    private var taskList: MutableList<WidgetTaskItem> = mutableListOf()
    private var currentIdx: Int = 0
    private var listSource: String = "widget"

    private lateinit var cardContainer: LinearLayout
    private lateinit var bodyScroll: ScrollView
    private lateinit var bodyContent: LinearLayout
    private lateinit var badgeStrip: LinearLayout
    private lateinit var counterTv: TextView
    private lateinit var swipeHintTv: TextView
    private lateinit var prevBtn: TextView
    private lateinit var nextBtn: TextView
    private lateinit var doneBtn: TextView
    private lateinit var openFullBtn: TextView
    private lateinit var confettiOverlay: StarHelmConfettiOverlayView

    private var downX = 0f
    private var downY = 0f
    private var trackingSwipe = false

    private fun dp(v: Int): Int = TypedValue.applyDimension(
        TypedValue.COMPLEX_UNIT_DIP, v.toFloat(), resources.displayMetrics
    ).toInt()

    private fun roundBg(fillColor: Int, radiusDp: Int, strokeColor: Int = 0, strokeDp: Int = 0): GradientDrawable {
        return GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = dp(radiusDp).toFloat()
            setColor(fillColor)
            if (strokeDp > 0 && strokeColor != 0) setStroke(dp(strokeDp), strokeColor)
        }
    }

    private fun loadContextTasks(initialId: String): MutableList<WidgetTaskItem> {
        val loaded = when (listSource) {
            "calendar" -> {
                val (_, _, selYmd) = StarHelmWidgetStore.getCalendarState(this)
                StarHelmWidgetStore.loadItemsForDate(this, selYmd)
            }
            "today" -> StarHelmWidgetStore.loadFilteredItems(this, "today", "all", 100)
            else -> StarHelmWidgetStore.loadFilteredItems(
                this,
                StarHelmWidgetStore.getCurrentView(this),
                StarHelmWidgetStore.getStatusFilter(this),
                120
            )
        }
        val list = loaded.toMutableList()
        if (list.none { it.id == initialId }) {
            val fallback = StarHelmWidgetStore.loadAllActiveItems(this)
            if (fallback.any { it.id == initialId }) return fallback.toMutableList()
        }
        return list
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val taskId = intent?.getStringExtra(StarHelmWidgetProvider.EXTRA_TASK_ID).orEmpty()
        listSource = intent?.getStringExtra(StarHelmWidgetProvider.EXTRA_LIST_SOURCE) ?: "widget"
        taskList = loadContextTasks(taskId)
        currentIdx = taskList.indexOfFirst { it.id == taskId }.coerceAtLeast(0)
        if (taskList.isEmpty()) {
            finish()
            return
        }

        val dm = resources.displayMetrics
        val maxBodyH = (dm.heightPixels * 0.56f).toInt().coerceAtLeast(dp(260))

        val scrim = FrameLayout(this).apply {
            setBackgroundColor(Color.parseColor("#90000000"))
            setOnClickListener { finish() }
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                setOnApplyWindowInsetsListener { v, insets ->
                    val bars = insets.getInsets(WindowInsets.Type.systemBars())
                    v.setPadding(bars.left, bars.top, bars.right, bars.bottom)
                    insets
                }
            }
        }

        cardContainer = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = roundBg(Color.parseColor("#F71A1F2B"), 22, Color.parseColor("#28FFFFFF"), 1)
            setPadding(dp(18), dp(14), dp(18), dp(16))
            isClickable = true
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT,
                FrameLayout.LayoutParams.WRAP_CONTENT,
                Gravity.CENTER
            ).apply {
                leftMargin = dp(14)
                rightMargin = dp(14)
                topMargin = dp(16)
                bottomMargin = dp(16)
            }
        }

        // Top Bar: Badges + Counter + Close
        val topRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, dp(8))
        }
        badgeStrip = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        }
        counterTv = TextView(this).apply {
            setTextColor(Color.parseColor("#9AA4B7"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
            typeface = Typeface.DEFAULT_BOLD
            setPadding(dp(6), 0, dp(8), 0)
        }
        val closeTv = TextView(this).apply {
            text = "✕"
            setTextColor(Color.parseColor("#9AA4B7"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 17f)
            setPadding(dp(6), dp(2), dp(2), dp(2))
            setOnClickListener { finish() }
        }
        topRow.addView(badgeStrip)
        topRow.addView(counterTv)
        topRow.addView(closeTv)
        cardContainer.addView(topRow)

        // Scrollable Rich Detail Body
        bodyScroll = ScrollView(this).apply {
            isVerticalScrollBarEnabled = true
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT
            )
        }
        bodyContent = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
        }
        bodyScroll.addView(bodyContent)
        // Enforce a comfortable max height via wrapper container
        val scrollFrame = object : FrameLayout(this) {
            override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
                val cappedH = MeasureSpec.makeMeasureSpec(maxBodyH, MeasureSpec.AT_MOST)
                super.onMeasure(widthMeasureSpec, cappedH)
            }
        }
        scrollFrame.addView(bodyScroll)
        cardContainer.addView(scrollFrame)

        // Subtle Swipe Hint Strip
        swipeHintTv = TextView(this).apply {
            text = "⇅ 上下滑动或点下方箭头切换任务"
            setTextColor(Color.parseColor("#7E8799"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
            gravity = Gravity.CENTER
            setPadding(0, dp(10), 0, dp(10))
        }
        cardContainer.addView(swipeHintTv)

        // Bottom Action Bar: [▲] [▼] [✓ 标记完成] [主程序详情 ↗]
        val btnRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        prevBtn = TextView(this).apply {
            text = "▲"
            setTextColor(Color.parseColor("#CFD6E4"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 14f)
            gravity = Gravity.CENTER
            background = roundBg(Color.parseColor("#18FFFFFF"), 11)
            setPadding(dp(12), dp(11), dp(12), dp(11))
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { rightMargin = dp(6) }
            setOnClickListener { navigateBy(-1) }
        }
        nextBtn = TextView(this).apply {
            text = "▼"
            setTextColor(Color.parseColor("#CFD6E4"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 14f)
            gravity = Gravity.CENTER
            background = roundBg(Color.parseColor("#18FFFFFF"), 11)
            setPadding(dp(12), dp(11), dp(12), dp(11))
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { rightMargin = dp(8) }
            setOnClickListener { navigateBy(1) }
        }
        doneBtn = TextView(this).apply {
            text = "✓ 完成"
            setTextColor(Color.WHITE)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 14f)
            typeface = Typeface.DEFAULT_BOLD
            gravity = Gravity.CENTER
            background = roundBg(Color.parseColor("#16A34A"), 12)
            setPadding(dp(12), dp(11), dp(12), dp(11))
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply {
                rightMargin = dp(8)
            }
            setOnClickListener { completeCurrentTask() }
        }
        openFullBtn = TextView(this).apply {
            text = "主程序详情 ↗"
            setTextColor(Color.parseColor("#7BB4FF"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13.5f)
            typeface = Typeface.DEFAULT_BOLD
            gravity = Gravity.CENTER
            background = roundBg(Color.parseColor("#244C8DFF"), 12, Color.parseColor("#554C8DFF"), 1)
            setPadding(dp(12), dp(11), dp(12), dp(11))
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1.15f)
            setOnClickListener {
                val cur = taskList.getOrNull(currentIdx) ?: return@setOnClickListener
                val i = StarHelmWidgetProvider.mainActivityIntent(
                    this@StarHelmWidgetTaskDetailActivity,
                    "starhelm://task/" + android.net.Uri.encode(cur.id)
                )
                try { startActivity(i) } catch (_: Exception) {}
                finish()
            }
        }
        btnRow.addView(prevBtn)
        btnRow.addView(nextBtn)
        btnRow.addView(doneBtn)
        btnRow.addView(openFullBtn)
        cardContainer.addView(btnRow)

        confettiOverlay = StarHelmConfettiOverlayView(this).apply {
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT,
                FrameLayout.LayoutParams.MATCH_PARENT
            )
        }
        scrim.addView(cardContainer)
        scrim.addView(confettiOverlay)
        setContentView(scrim)
        renderCurrentTask(0)
    }

    override fun onDestroy() {
        if (::confettiOverlay.isInitialized) confettiOverlay.clearAnimations()
        super.onDestroy()
    }

    override fun dispatchTouchEvent(ev: MotionEvent): Boolean {
        if (taskList.size > 1) {
            when (ev.actionMasked) {
                MotionEvent.ACTION_DOWN -> {
                    downX = ev.rawX
                    downY = ev.rawY
                    trackingSwipe = true
                }
                MotionEvent.ACTION_UP -> {
                    if (trackingSwipe) {
                        trackingSwipe = false
                        val dx = ev.rawX - downX
                        val dy = ev.rawY - downY
                        val threshold = dp(58)
                        if (abs(dy) > threshold && abs(dy) > abs(dx) * 1.25f) {
                            if (dy < 0 && !bodyScroll.canScrollVertically(1)) {
                                // Swipe UP -> Next task
                                navigateBy(1)
                                return true
                            } else if (dy > 0 && !bodyScroll.canScrollVertically(-1)) {
                                // Swipe DOWN -> Previous task
                                navigateBy(-1)
                                return true
                            }
                        }
                    }
                }
                MotionEvent.ACTION_CANCEL -> trackingSwipe = false
            }
        }
        return super.dispatchTouchEvent(ev)
    }

    private fun navigateBy(delta: Int) {
        if (taskList.size <= 1) return
        val next = currentIdx + delta
        if (next < 0) {
            Toast.makeText(this, "已经是第一条待办", Toast.LENGTH_SHORT).show()
            return
        }
        if (next >= taskList.size) {
            Toast.makeText(this, "已经是最后一条待办", Toast.LENGTH_SHORT).show()
            return
        }
        currentIdx = next
        renderCurrentTask(delta)
    }

    private fun completeCurrentTask() {
        val item = taskList.getOrNull(currentIdx) ?: return
        StarHelmCelebrationFx.playSuccessFeedback(this, doneBtn)
        StarHelmWidgetStore.markTaskCompletedOffline(this, item.id)
        StarHelmWidgetStore.updateAllWidgetTypes(this)
        StarHelmWidgetSyncScheduler.triggerImmediate(applicationContext, "widget_legacy_detail_complete", force = true)
        Toast.makeText(this, "已完成：\${item.title}", Toast.LENGTH_SHORT).show()
        taskList.removeAt(currentIdx)
        val emptyAfter = taskList.isEmpty()
        if (::confettiOverlay.isInitialized) {
            val (cx, cy) = StarHelmCelebrationFx.viewCenterInOverlay(doneBtn, confettiOverlay)
            if (emptyAfter) {
                doneBtn.isEnabled = false
                doneBtn.alpha = 0.45f
                confettiOverlay.burst(cx, cy, showCheckRipple = true) {
                    if (!isFinishing && !isDestroyed) finish()
                }
                return
            }
            confettiOverlay.burst(cx, cy, showCheckRipple = true)
        }
        if (emptyAfter) {
            finish()
            return
        }
        if (currentIdx >= taskList.size) currentIdx = taskList.size - 1
        renderCurrentTask(1)
    }

    private fun makeBadge(text: String, txtColor: Int, bgColor: Int): TextView = TextView(this).apply {
        this.text = text
        setTextColor(txtColor)
        setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
        typeface = Typeface.DEFAULT_BOLD
        background = roundBg(bgColor, 8)
        setPadding(dp(8), dp(4), dp(8), dp(4))
        isSingleLine = true
        layoutParams = LinearLayout.LayoutParams(
            LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
        ).apply { rightMargin = dp(6) }
    }

    private fun makeMetaRow(label: String, value: String, valColor: Int = Color.parseColor("#E2E8F0")): LinearLayout {
        val row = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.TOP
            setPadding(0, dp(4), 0, dp(4))
        }
        val lbl = TextView(this).apply {
            text = label
            setTextColor(Color.parseColor("#8C95A8"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
            layoutParams = LinearLayout.LayoutParams(dp(72), LinearLayout.LayoutParams.WRAP_CONTENT)
        }
        val vtv = TextView(this).apply {
            text = value
            setTextColor(valColor)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13.5f)
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        }
        row.addView(lbl)
        row.addView(vtv)
        return row
    }

    private fun formatMarkdownLight(raw: String): SpannableStringBuilder {
        val sb = SpannableStringBuilder()
        val lines = raw.replace("\\r\\n", "\\n").split("\\n")
        lines.forEachIndexed { idx, line ->
            val start = sb.length
            val trimmed = line.trimStart()
            when {
                trimmed.startsWith("### ") || trimmed.startsWith("## ") || trimmed.startsWith("# ") -> {
                    val clean = trimmed.replaceFirst(MD_HEADING_PREFIX_RE, "")
                    sb.append(clean)
                    sb.setSpan(StyleSpan(Typeface.BOLD), start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                    sb.setSpan(ForegroundColorSpan(Color.parseColor("#F5F7FA")), start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                    sb.setSpan(RelativeSizeSpan(1.06f), start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                }
                trimmed.startsWith("- ") || trimmed.startsWith("* ") -> {
                    sb.append("• ").append(trimmed.substring(2))
                }
                else -> {
                    sb.append(line.replace("**", ""))
                }
            }
            if (idx < lines.size - 1) sb.append("\\n")
        }
        return sb
    }

    private fun renderCurrentTask(animDir: Int) {
        val item = taskList.getOrNull(currentIdx) ?: return

        // Top badges
        badgeStrip.removeAllViews()
        val stLabel = when (item.status) {
            "running" -> "执行中"
            "review" -> "待验收"
            "queued" -> "排队中"
            "needs_me" -> "待拍板"
            "paused" -> "已暂停"
            "failed" -> "失败"
            else -> "待派发"
        }
        badgeStrip.addView(makeBadge(stLabel, Color.parseColor("#7BB4FF"), Color.parseColor("#284C8DFF")))

        val prioTxt = when {
            item.priority >= 5 -> "高优先级"
            item.priority >= 3 -> "中优先级"
            item.priority >= 1 -> "低优先级"
            else -> ""
        }
        if (prioTxt.isNotEmpty()) {
            val pCol = when {
                item.priority >= 5 -> Color.parseColor("#F87171")
                item.priority >= 3 -> Color.parseColor("#FBBF24")
                else -> Color.parseColor("#60A5FA")
            }
            val pBg = when {
                item.priority >= 5 -> Color.parseColor("#3B1F26")
                item.priority >= 3 -> Color.parseColor("#382C16")
                else -> Color.parseColor("#1D2E4D")
            }
            badgeStrip.addView(makeBadge(prioTxt, pCol, pBg))
        }
        val srcBadgeTxt = item.sourceLabel.ifBlank {
            when (item.source) {
                "dingtalk" -> "钉钉"
                "yunxiao" -> "云效"
                "dida365" -> "滴答"
                "local" -> "本地"
                else -> ""
            }
        }
        if (srcBadgeTxt.isNotBlank()) {
            badgeStrip.addView(makeBadge(srcBadgeTxt.take(10), Color.parseColor("#CBD5E1"), Color.parseColor("#18FFFFFF")))
        }

        val multi = taskList.size > 1
        counterTv.text = if (multi) "\${currentIdx + 1}/\${taskList.size}" else ""
        swipeHintTv.visibility = if (multi) View.VISIBLE else View.GONE
        prevBtn.visibility = if (multi) View.VISIBLE else View.GONE
        nextBtn.visibility = if (multi) View.VISIBLE else View.GONE
        prevBtn.alpha = if (currentIdx > 0) 1f else 0.35f
        nextBtn.alpha = if (currentIdx < taskList.size - 1) 1f else 0.35f

        // Body content
        bodyContent.removeAllViews()
        bodyScroll.scrollTo(0, 0)

        // 1. Full Multi-line Title
        bodyContent.addView(TextView(this).apply {
            text = item.title
            setTextColor(Color.parseColor("#F8FAFC"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 18.5f)
            typeface = Typeface.DEFAULT_BOLD
            setLineSpacing(dp(3).toFloat(), 1f)
            setPadding(0, dp(2), 0, dp(12))
        })

        // 2. Structured Metadata Card
        val metaCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = roundBg(Color.parseColor("#121722"), 14, Color.parseColor("#18FFFFFF"), 1)
            setPadding(dp(12), dp(9), dp(12), dp(9))
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { bottomMargin = dp(10) }
        }
        val dueDisplay = when {
            item.dueAt.isNotBlank() && item.dueLabel.isNotBlank() -> "\${item.dueAt}（\${item.dueLabel}）"
            item.dueYmd.isNotBlank() && item.dueLabel.isNotBlank() -> "\${item.dueYmd}（\${item.dueLabel}）"
            item.dueLabel.isNotBlank() -> item.dueLabel
            else -> "未设置"
        }
        val overdueTag = if (item.overdue) " · 已逾期" else ""
        metaCard.addView(makeMetaRow(
            "截止时间",
            dueDisplay + overdueTag,
            if (item.overdue) Color.parseColor("#F87171") else Color.parseColor("#93C5FD")
        ))
        val srcParts = listOf(item.sourceLabel, item.sourceStatus, item.sourceAssignee).filter { it.isNotBlank() }
        if (srcParts.isNotEmpty()) {
            metaCard.addView(makeMetaRow("来源信息", srcParts.joinToString(" · ")))
        }
        val devParts = listOf(item.repoName, item.stationId, item.model).filter { it.isNotBlank() }
        if (devParts.isNotEmpty()) {
            metaCard.addView(makeMetaRow("工程/工位", devParts.joinToString(" · ")))
        }
        val extraParts = ArrayList<String>()
        if (item.splitCount > 0) extraParts.add("已拆 \${item.splitCount} 项子单")
        if (item.releaseStage.isNotBlank()) extraParts.add("发布：\${item.releaseStage}")
        if (item.checkpointTitle.isNotBlank()) extraParts.add("待拍板：\${item.checkpointTitle}")
        if (extraParts.isNotEmpty()) {
            metaCard.addView(makeMetaRow("进度状态", extraParts.joinToString(" · "), Color.parseColor("#FBBF24")))
        }
        if (item.tags.isNotEmpty()) {
            metaCard.addView(makeMetaRow("标签", item.tags.joinToString("  ") { "#\$it" }, Color.parseColor("#A5B4FC")))
        }
        if (item.updatedLabel.isNotBlank()) {
            metaCard.addView(makeMetaRow("更新时间", item.updatedLabel, Color.parseColor("#9AA4B7")))
        }
        bodyContent.addView(metaCard)

        // 3. AI Progress / Latest Summary (if available)
        val imageCache = StarHelmWidgetStore.loadImageCache(this)
        if (item.latestSummary.isNotBlank()) {
            val aiCard = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
                background = roundBg(Color.parseColor("#1A2842"), 14, Color.parseColor("#444C8DFF"), 1)
                setPadding(dp(12), dp(10), dp(12), dp(10))
                layoutParams = LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
                ).apply { bottomMargin = dp(10) }
            }
            aiCard.addView(TextView(this).apply {
                text = "AI 进展摘要"
                setTextColor(Color.parseColor("#7BB4FF"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
                typeface = Typeface.DEFAULT_BOLD
                setPadding(0, 0, 0, dp(4))
            })
            StarHelmMarkdownRenderer.renderInto(this, aiCard, item.latestSummary, item.id, 14f, imageCache)
            bodyContent.addView(aiCard)
        }

        // 4. Full Task Description (Full Native Markdown + Cached Images)
        val descCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = roundBg(Color.parseColor("#121722"), 14, Color.parseColor("#18FFFFFF"), 1)
            setPadding(dp(12), dp(10), dp(12), dp(10))
        }
        descCard.addView(TextView(this).apply {
            text = "任务描述"
            setTextColor(Color.parseColor("#9AA4B7"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            typeface = Typeface.DEFAULT_BOLD
            setPadding(0, 0, 0, dp(5))
        })
        if (item.description.isNotBlank()) {
            StarHelmMarkdownRenderer.renderInto(this, descCard, item.description, item.id, 14f, imageCache)
        } else {
            descCard.addView(TextView(this).apply {
                text = "暂无更多文字描述 · 如需查看截图附件、终端日志或派给 AI，请点右下角「主程序详情」"
                setTextColor(Color.parseColor("#7D8698"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
                setLineSpacing(dp(2).toFloat(), 1f)
            })
        }
        bodyContent.addView(descCard)

        // Smooth directional slide animation on vertical task switch
        if (animDir != 0) {
            bodyContent.translationY = if (animDir > 0) dp(28).toFloat() else -dp(28).toFloat()
            bodyContent.alpha = 0.25f
            bodyContent.animate().translationY(0f).alpha(1f).setDuration(170).start()
        }
    }
}
`;

const WIDGET_VIEW_PICKER_ACTIVITY_KT = `package dev.starhelm.mobile.widget

import android.app.Activity
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.os.Bundle
import android.util.TypedValue
import android.view.Gravity
import android.view.View
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.TextView

/**
 * TickTick / Desktop-aligned Translucent Floating Time-Scope Dropdown Menu!
 * Anchored right below the tapped "今天 · N ▾" widget header using intent.sourceBounds,
 * allowing 1-tap jump to 今天 / 明天 / 最近7天 / 所有 with live task counts and active checkmark.
 */
class StarHelmWidgetViewPickerActivity : Activity() {

    private fun dp(v: Int): Int = TypedValue.applyDimension(
        TypedValue.COMPLEX_UNIT_DIP, v.toFloat(), resources.displayMetrics
    ).toInt()

    private fun roundBg(fillColor: Int, radiusDp: Int, strokeColor: Int = 0, strokeDp: Int = 0): GradientDrawable {
        return GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = dp(radiusDp).toFloat()
            setColor(fillColor)
            if (strokeDp > 0 && strokeColor != 0) setStroke(dp(strokeDp), strokeColor)
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val cfg = StarHelmWidgetStore.getConfig(this)
        val isLight = cfg.isLight()
        val curView = StarHelmWidgetStore.getCurrentView(this)
        val curStatus = StarHelmWidgetStore.getStatusFilter(this)

        val glass = StarHelmWidgetGlass.applyGlassWindow(
            this,
            blurRadiusDp = 20,
            dimAmount = 0.20f,
            lightTheme = isLight,
        )

        val dm = resources.displayMetrics
        val menuW = dp(210)
        val estMenuH = dp(224)

        val scrim = FrameLayout(this).apply {
            setBackgroundColor(if (glass.blurActive) Color.parseColor("#2405070E") else Color.parseColor("#4405070E"))
            setOnClickListener {
                finish()
                @Suppress("DEPRECATION")
                overridePendingTransition(0, 0)
            }
        }

        val txtPrimary = if (isLight) Color.parseColor("#161B26") else Color.parseColor("#F2F4F8")
        val txtMuted = if (isLight) Color.parseColor("#64748B") else Color.parseColor("#8A96B0")
        val activeColor = if (isLight) Color.parseColor("#4F46E5") else Color.parseColor("#A5B4FC")
        val activeRowBg = if (isLight) Color.parseColor("#1A4F46E5") else Color.parseColor("#286366F1")
        val dividerCol = if (isLight) Color.parseColor("#12161B26") else Color.parseColor("#14FFFFFF")

        val card = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = StarHelmWidgetGlass.buildGlassCardBackground(
                this@StarHelmWidgetViewPickerActivity,
                glass.blurActive,
                isLight = isLight,
                cornerRadiusDp = 18,
            )
            setPadding(dp(8), dp(8), dp(8), dp(8))
            elevation = dp(16).toFloat()
            isClickable = true
        }

        val options = listOf(
            "today" to "今天",
            "tomorrow" to "明天",
            "week" to "最近7天",
            "all" to "所有",
        )
        options.forEachIndexed { idx, (key, label) ->
            val cnt = StarHelmWidgetStore.loadFilteredItems(this, key, curStatus, 200).size
            val active = key == curView
            val row = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding(dp(12), dp(11), dp(12), dp(11))
                if (active) background = roundBg(activeRowBg, 10)
                setOnClickListener {
                    StarHelmWidgetStore.setCurrentView(this@StarHelmWidgetViewPickerActivity, key)
                    StarHelmWidgetStore.updateAllWidgetTypes(this@StarHelmWidgetViewPickerActivity)
                    finish()
                    @Suppress("DEPRECATION")
                    overridePendingTransition(0, 0)
                }
            }
            val lblTv = TextView(this).apply {
                text = label
                setTextColor(if (active) activeColor else txtPrimary)
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 15f)
                typeface = if (active) Typeface.DEFAULT_BOLD else Typeface.DEFAULT
                layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
            }
            val cntTv = TextView(this).apply {
                text = cnt.toString()
                setTextColor(if (active) activeColor else txtMuted)
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 13.5f)
                typeface = if (active) Typeface.DEFAULT_BOLD else Typeface.DEFAULT
                setPadding(dp(8), 0, dp(6), 0)
            }
            val checkTv = TextView(this).apply {
                text = if (active) "✓" else ""
                setTextColor(activeColor)
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 14f)
                typeface = Typeface.DEFAULT_BOLD
                gravity = Gravity.END
                layoutParams = LinearLayout.LayoutParams(dp(18), LinearLayout.LayoutParams.WRAP_CONTENT)
            }
            row.addView(lblTv)
            row.addView(cntTv)
            row.addView(checkTv)
            card.addView(row)
            if (idx < options.size - 1) {
                card.addView(View(this).apply {
                    setBackgroundColor(dividerCol)
                    layoutParams = LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, 1).apply {
                        leftMargin = dp(10)
                        rightMargin = dp(10)
                    }
                })
            }
        }

        // Anchor directly below the tapped widget header via intent.sourceBounds (clamped inside viewport)
        val anchor = intent?.sourceBounds
        val lp = if (anchor != null && anchor.width() > 0 && anchor.height() > 0) {
            val left = anchor.left.coerceIn(dp(14), (dm.widthPixels - menuW - dp(14)).coerceAtLeast(dp(14)))
            val belowY = anchor.bottom + dp(6)
            val top = if (belowY + estMenuH < dm.heightPixels - dp(40)) {
                belowY
            } else {
                (anchor.top - estMenuH - dp(6)).coerceAtLeast(dp(48))
            }
            FrameLayout.LayoutParams(menuW, FrameLayout.LayoutParams.WRAP_CONTENT, Gravity.TOP or Gravity.START).apply {
                leftMargin = left
                topMargin = top
            }
        } else {
            FrameLayout.LayoutParams(menuW, FrameLayout.LayoutParams.WRAP_CONTENT, Gravity.CENTER)
        }
        card.layoutParams = lp
        scrim.addView(card)
        setContentView(scrim)
    }

    override fun finish() {
        super.finish()
        @Suppress("DEPRECATION")
        overridePendingTransition(0, 0)
    }
}
`;

const WIDGET_SEARCH_ACTIVITY_KT = `package dev.starhelm.mobile.widget

import android.app.Activity
import android.content.Intent
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.text.Editable
import android.text.TextWatcher
import android.util.TypedValue
import android.view.Gravity
import android.view.View
import android.view.WindowInsets
import android.view.WindowManager
import android.view.inputmethod.InputMethodManager
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast

/**
 * Translucent Floating Quick-Search Overlay right over the Android Home Screen!
 * Filters cached tasks_json live by title, sourceLabel, tags, repo, or description,
 * supports 1-tap completion (with Undo snackbar) and tapping any result to open Rich Task Detail.
 */
class StarHelmWidgetSearchActivity : Activity() {

    private var queryText: String = ""
    private var includeShelved: Boolean = false
    private var isLightTheme: Boolean = false
    private var cachedTasks: List<WidgetTaskItem> = emptyList()
    private var cachedSearchHaystacks: List<String> = emptyList()
    private var searchDebounceRunnable: Runnable? = null

    private val mainHandler = Handler(Looper.getMainLooper())
    private var pendingUndoTaskId = ""
    private var pendingUndoRestoreStatus = "inbox"
    private var undoHideRunnable: Runnable? = null
    private var syncDelayRunnable: Runnable? = null

    private lateinit var countTv: TextView
    private lateinit var shelvedToggleTv: TextView
    private lateinit var resultsBox: LinearLayout
    private lateinit var undoBar: LinearLayout
    private lateinit var undoMsgTv: TextView
    private lateinit var confettiOverlay: StarHelmConfettiOverlayView
    private val completingTaskIds = HashSet<String>()
    private val pendingRowRemoveRunnables = ArrayList<Runnable>()

    private fun dp(v: Int): Int = TypedValue.applyDimension(
        TypedValue.COMPLEX_UNIT_DIP, v.toFloat(), resources.displayMetrics
    ).toInt()

    private fun roundBg(fillColor: Int, radiusDp: Int, strokeColor: Int = 0, strokeDp: Int = 0): GradientDrawable {
        return GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = dp(radiusDp).toFloat()
            setColor(fillColor)
            if (strokeDp > 0 && strokeColor != 0) setStroke(dp(strokeDp), strokeColor)
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        window.setSoftInputMode(
            WindowManager.LayoutParams.SOFT_INPUT_ADJUST_RESIZE or
                WindowManager.LayoutParams.SOFT_INPUT_STATE_VISIBLE
        )
        val cfg = StarHelmWidgetStore.getConfig(this)
        isLightTheme = cfg.isLight()
        val glass = StarHelmWidgetGlass.applyGlassWindow(
            this,
            blurRadiusDp = 24,
            dimAmount = 0.28f,
            lightTheme = isLightTheme,
        )

        val primaryTxt = if (isLightTheme) Color.parseColor("#161B26") else Color.parseColor("#F5F7FA")
        val mutedTxt = if (isLightTheme) Color.parseColor("#64748B") else Color.parseColor("#8A96B0")

        val dm = resources.displayMetrics
        val maxListH = (dm.heightPixels * 0.46f).toInt().coerceAtLeast(dp(220))

        val scrim = FrameLayout(this).apply {
            setBackgroundColor(glass.scrimColor)
            setOnClickListener { finish() }
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                setOnApplyWindowInsetsListener { v, insets ->
                    val bars = insets.getInsets(WindowInsets.Type.systemBars() or WindowInsets.Type.ime())
                    v.setPadding(bars.left, bars.top, bars.right, bars.bottom)
                    insets
                }
            }
        }

        val card = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = StarHelmWidgetGlass.buildGlassCardBackground(
                this@StarHelmWidgetSearchActivity,
                glass.blurActive,
                isLight = isLightTheme,
                cornerRadiusDp = 24,
            )
            elevation = dp(20).toFloat()
            setPadding(dp(16), dp(14), dp(16), dp(14))
            isClickable = true
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT,
                FrameLayout.LayoutParams.WRAP_CONTENT,
                Gravity.TOP
            ).apply {
                leftMargin = dp(12)
                rightMargin = dp(12)
                topMargin = dp(36)
            }
        }

        // Search Bar Row
        val searchRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            background = StarHelmWidgetGlass.buildGlassSurface(
                this@StarHelmWidgetSearchActivity,
                cornerRadiusDp = 14,
                isLight = isLightTheme,
                indigoTinted = false,
            )
            setPadding(dp(12), dp(4), dp(8), dp(4))
        }
        val input = EditText(this).apply {
            hint = "搜索待办标题、来源或 #标签…"
            setHintTextColor(mutedTxt)
            setTextColor(primaryTxt)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 15f)
            background = null
            isSingleLine = true
            setPadding(0, dp(8), dp(8), dp(8))
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
            addTextChangedListener(object : TextWatcher {
                override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) {}
                override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) {
                    queryText = s?.toString()?.trim().orEmpty()
                    searchDebounceRunnable?.let { mainHandler.removeCallbacks(it) }
                    val run = Runnable {
                        searchDebounceRunnable = null
                        if (!isFinishing && !isDestroyed) renderResults(reloadTasks = false)
                    }
                    searchDebounceRunnable = run
                    mainHandler.postDelayed(run, 80L)
                }
                override fun afterTextChanged(s: Editable?) {}
            })
        }
        val clearBtn = TextView(this).apply {
            text = "✕"
            setTextColor(mutedTxt)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 15.5f)
            setPadding(dp(8), dp(6), dp(6), dp(6))
            setOnClickListener {
                if (input.text.isNotEmpty()) {
                    input.setText("")
                } else {
                    finish()
                }
            }
        }
        searchRow.addView(input)
        searchRow.addView(clearBtn)
        card.addView(searchRow)

        // Meta Bar: count + include shelved toggle
        val metaRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(dp(2), dp(8), dp(2), dp(6))
        }
        countTv = TextView(this).apply {
            setTextColor(mutedTxt)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        }
        shelvedToggleTv = TextView(this).apply {
            text = "含已搁置"
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
            setPadding(dp(8), dp(3), dp(8), dp(3))
            setOnClickListener {
                includeShelved = !includeShelved
                renderResults()
            }
        }
        metaRow.addView(countTv)
        metaRow.addView(shelvedToggleTv)
        card.addView(metaRow)

        // Scrollable Results List
        val scroll = ScrollView(this).apply {
            isVerticalScrollBarEnabled = true
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            )
        }
        resultsBox = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        scroll.addView(resultsBox)
        val scrollFrame = object : FrameLayout(this) {
            override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
                super.onMeasure(widthMeasureSpec, MeasureSpec.makeMeasureSpec(maxListH, MeasureSpec.AT_MOST))
            }
        }
        scrollFrame.addView(scroll)
        card.addView(scrollFrame)

        // Inline Undo Bar
        undoBar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            background = roundBg(Color.parseColor("#E6131A2E"), 12, Color.parseColor("#55818CF8"), 1)
            setPadding(dp(12), dp(9), dp(12), dp(9))
            visibility = View.GONE
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { topMargin = dp(8) }
        }
        undoMsgTv = TextView(this).apply {
            setTextColor(Color.parseColor("#E2E8F0"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
            isSingleLine = true
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        }
        val undoBtn = TextView(this).apply {
            text = "撤销"
            setTextColor(Color.parseColor("#A5B4FC"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
            typeface = Typeface.DEFAULT_BOLD
            setPadding(dp(10), dp(2), dp(4), dp(2))
            setOnClickListener { undoLastCompletion() }
        }
        undoBar.addView(undoMsgTv)
        undoBar.addView(undoBtn)
        card.addView(undoBar)

        confettiOverlay = StarHelmConfettiOverlayView(this).apply {
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT,
                FrameLayout.LayoutParams.MATCH_PARENT
            )
        }
        scrim.addView(card)
        scrim.addView(confettiOverlay)
        setContentView(scrim)
        renderResults()

        input.requestFocus()
        input.postDelayed({
            try {
                val imm = getSystemService(INPUT_METHOD_SERVICE) as? InputMethodManager
                imm?.showSoftInput(input, InputMethodManager.SHOW_IMPLICIT)
            } catch (_: Exception) {}
        }, 120)
    }

    override fun onResume() {
        super.onResume()
        renderResults()
    }

    override fun onDestroy() {
        searchDebounceRunnable?.let { mainHandler.removeCallbacks(it) }
        searchDebounceRunnable = null
        undoHideRunnable?.let { mainHandler.removeCallbacks(it) }
        val pendingSync = syncDelayRunnable
        if (pendingSync != null) {
            mainHandler.removeCallbacks(pendingSync)
            syncDelayRunnable = null
            StarHelmWidgetSyncScheduler.triggerImmediate(applicationContext, "widget_search_close_flush", force = true)
        }
        for (r in pendingRowRemoveRunnables) mainHandler.removeCallbacks(r)
        pendingRowRemoveRunnables.clear()
        completingTaskIds.clear()
        if (::confettiOverlay.isInitialized) confettiOverlay.clearAnimations()
        super.onDestroy()
    }

    private fun completeWithUndo(item: WidgetTaskItem, cbView: TextView? = null, rowView: View? = null) {
        if (!completingTaskIds.add(item.id)) return
        syncDelayRunnable?.let { mainHandler.removeCallbacks(it) }
        undoHideRunnable?.let { mainHandler.removeCallbacks(it) }

        StarHelmCelebrationFx.playSuccessFeedback(this, cbView)
        if (cbView != null && ::confettiOverlay.isInitialized) {
            val (cx, cy) = StarHelmCelebrationFx.viewCenterInOverlay(cbView, confettiOverlay)
            confettiOverlay.burst(cx, cy, showCheckRipple = true)
        }

        pendingUndoTaskId = item.id
        pendingUndoRestoreStatus = item.status.ifBlank { "inbox" }
        StarHelmWidgetStore.markTaskCompletedOffline(this, item.id)
        StarHelmWidgetStore.updateAllWidgetTypes(this)

        val shortTtl = if (item.title.length > 14) item.title.take(14) + "…" else item.title
        undoMsgTv.text = "已完成「\$shortTtl」"
        undoBar.visibility = View.VISIBLE

        val hideRun = Runnable {
            undoBar.visibility = View.GONE
            pendingUndoTaskId = ""
        }
        undoHideRunnable = hideRun
        mainHandler.postDelayed(hideRun, 4000L)

        val syncRun = Runnable {
            syncDelayRunnable = null
            StarHelmWidgetSyncScheduler.triggerImmediate(applicationContext, "widget_search_complete", force = true)
        }
        syncDelayRunnable = syncRun
        mainHandler.postDelayed(syncRun, 4200L)

        if (cbView != null && rowView != null) {
            cbView.isEnabled = false
            rowView.isEnabled = false
            cbView.text = "✓"
            cbView.background = roundBg(Color.parseColor("#22C55E"), 4, Color.parseColor("#34D399"), 1)
            cbView.animate().cancel()
            cbView.scaleX = 0.78f
            cbView.scaleY = 0.78f
            cbView.animate()
                .scaleX(1.22f)
                .scaleY(1.22f)
                .setDuration(90L)
                .withEndAction {
                    cbView.animate().scaleX(1f).scaleY(1f).setDuration(90L).start()
                }
                .start()

            rowView.animate().cancel()
            rowView.animate()
                .alpha(0f)
                .translationX(dp(36).toFloat())
                .setDuration(200L)
                .start()

            val refreshRun = Runnable {
                completingTaskIds.remove(item.id)
                if (!isFinishing && !isDestroyed) renderResults()
            }
            pendingRowRemoveRunnables.add(refreshRun)
            mainHandler.postDelayed(refreshRun, 210L)
        } else {
            completingTaskIds.remove(item.id)
            renderResults()
        }
    }

    private fun undoLastCompletion() {
        val tid = pendingUndoTaskId
        if (tid.isBlank()) return
        undoHideRunnable?.let { mainHandler.removeCallbacks(it) }
        syncDelayRunnable?.let { mainHandler.removeCallbacks(it) }
        for (r in pendingRowRemoveRunnables) mainHandler.removeCallbacks(r)
        pendingRowRemoveRunnables.clear()
        completingTaskIds.clear()
        pendingUndoTaskId = ""
        undoBar.visibility = View.GONE
        StarHelmWidgetStore.undoOrReopenTaskOffline(this, tid, pendingUndoRestoreStatus)
        StarHelmWidgetStore.updateAllWidgetTypes(this)
        StarHelmWidgetSyncScheduler.triggerImmediate(applicationContext, "widget_search_undo", force = true)
        Toast.makeText(this, "已撤销完成", Toast.LENGTH_SHORT).show()
        renderResults()
    }

    private fun renderResults(reloadTasks: Boolean = true) {
        val primaryTxt = if (isLightTheme) Color.parseColor("#161B26") else Color.parseColor("#F2F4F8")
        val mutedTxt = if (isLightTheme) Color.parseColor("#64748B") else Color.parseColor("#8A96B0")
        val accentTxt = if (isLightTheme) Color.parseColor("#4F46E5") else Color.parseColor("#A5B4FC")
        val divCol = if (isLightTheme) Color.parseColor("#12161B26") else Color.parseColor("#14FFFFFF")

        shelvedToggleTv.background = roundBg(
            if (includeShelved) Color.parseColor("#286366F1") else Color.parseColor("#12FFFFFF"),
            8,
            if (includeShelved) Color.parseColor("#55818CF8") else Color.parseColor("#1AFFFFFF"),
            1
        )
        shelvedToggleTv.setTextColor(if (includeShelved) accentTxt else mutedTxt)

        if (reloadTasks || cachedTasks.isEmpty() || cachedSearchHaystacks.size != cachedTasks.size) {
            cachedTasks = StarHelmWidgetStore.loadAllCachedItems(this, includeShelved)
            cachedSearchHaystacks = cachedTasks.map { item ->
                buildString {
                    append(item.title)
                    append('\\n')
                    append(item.sourceLabel)
                    append('\\n')
                    append(item.repoName)
                    append('\\n')
                    for (t in item.tags) {
                        append('#')
                        append(t)
                        append(' ')
                        append(t)
                        append('\\n')
                    }
                    append(item.description)
                }.lowercase()
            }
        }
        val all = cachedTasks
        val haystacks = cachedSearchHaystacks
        val q = queryText.lowercase()
        val matched = if (q.isEmpty()) {
            all.take(30)
        } else {
            val out = ArrayList<WidgetTaskItem>(40)
            for (i in all.indices) {
                if (haystacks[i].contains(q)) {
                    out.add(all[i])
                    if (out.size >= 40) break
                }
            }
            out
        }
        countTv.text = if (q.isEmpty()) "共 \${all.size} 条待办（输入关键词实时筛选）" else "匹配 \${matched.size} 条待办"

        resultsBox.removeAllViews()
        if (matched.isEmpty()) {
            resultsBox.addView(TextView(this).apply {
                text = if (q.isEmpty()) "暂无缓存待办" else "未找到匹配「\$queryText」的待办"
                setTextColor(mutedTxt)
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
                gravity = Gravity.CENTER
                setPadding(dp(12), dp(24), dp(12), dp(24))
            })
            return
        }

        matched.forEachIndexed { idx, item ->
            val row = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding(dp(4), dp(10), dp(4), dp(10))
            }
            val cbColor = when {
                item.priority >= 5 -> Color.parseColor("#E5534B")
                item.priority >= 3 -> Color.parseColor("#E3A018")
                item.priority >= 1 -> Color.parseColor("#4C8DFF")
                else -> Color.parseColor("#7A808E")
            }
            val cb = TextView(this).apply {
                text = ""
                gravity = Gravity.CENTER
                setTextColor(Color.WHITE)
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
                typeface = Typeface.DEFAULT_BOLD
                includeFontPadding = false
                background = roundBg(Color.TRANSPARENT, 4, cbColor, 2)
                layoutParams = LinearLayout.LayoutParams(dp(18), dp(18)).apply { rightMargin = dp(10) }
                setOnClickListener { completeWithUndo(item, this, row) }
            }
            val textCol = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
                layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
                setOnClickListener {
                    val i = Intent(this@StarHelmWidgetSearchActivity, StarHelmWidgetTaskDetailActivity::class.java).apply {
                        putExtra(StarHelmWidgetProvider.EXTRA_TASK_ID, item.id)
                        putExtra(StarHelmWidgetProvider.EXTRA_LIST_SOURCE, "widget")
                    }
                    startActivity(i)
                }
            }
            textCol.addView(TextView(this).apply {
                text = if (item.pinned) "★ \${item.title}" else item.title
                setTextColor(primaryTxt)
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 14f)
                isSingleLine = true
            })
            val subParts = ArrayList<String>()
            if (item.status == "shelved") subParts.add("已搁置")
            if (item.sourceLabel.isNotBlank()) subParts.add(item.sourceLabel)
            if (item.tags.isNotEmpty()) subParts.add(item.tags.take(2).joinToString(" ") { "#\$it" })
            if (subParts.isNotEmpty()) {
                textCol.addView(TextView(this).apply {
                    text = subParts.joinToString(" · ")
                    setTextColor(mutedTxt)
                    setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
                    isSingleLine = true
                })
            }
            row.addView(cb)
            row.addView(textCol)
            val rightTxt = item.spanLabel.ifBlank { item.dueLabel }
            if (rightTxt.isNotBlank()) {
                row.addView(TextView(this).apply {
                    text = rightTxt
                    setTextColor(if (item.overdue) Color.parseColor("#F87171") else accentTxt)
                    setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
                    setPadding(dp(8), 0, 0, 0)
                })
            }
            resultsBox.addView(row)
            if (idx < matched.size - 1) {
                resultsBox.addView(View(this).apply {
                    setBackgroundColor(divCol)
                    layoutParams = LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, 1)
                })
            }
        }
    }
}
`;

module.exports = {
  WIDGET_CONFIG_ACTIVITY_KT,
  WIDGET_QUICKADD_ACTIVITY_KT,
  WIDGET_CALENDAR_POPUP_ACTIVITY_KT,
  WIDGET_TASK_DETAIL_ACTIVITY_KT,
  WIDGET_VIEW_PICKER_ACTIVITY_KT,
  WIDGET_SEARCH_ACTIVITY_KT,
};
