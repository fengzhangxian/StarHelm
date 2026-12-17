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
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.os.Build
import android.os.Bundle
import android.text.InputType
import android.util.TypedValue
import android.view.Gravity
import android.view.WindowInsets
import android.view.WindowManager
import android.view.inputmethod.InputMethodManager
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast
import java.util.Calendar

/**
 * TickTick-aligned Translucent Floating Quick-Add Overlay right over the Android Home Screen!
 * NEVER jumps into StarHelm MainActivity — saves immediately into local widget store, refreshes
 * all 4 home screen widgets instantaneously, and queues background sync to Desktop StarHelm.
 */
class StarHelmWidgetQuickAddActivity : Activity() {

    companion object {
        const val EXTRA_PRESET_DUE = "preset_due"
    }

    private var selectedDueYmd: String = ""
    private var selectedPriority: Int = 0
    private val dateBtns = LinkedHashMap<String, TextView>()
    private val prioBtns = LinkedHashMap<Int, TextView>()
    private lateinit var customDateBtn: TextView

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
        window.setSoftInputMode(
            WindowManager.LayoutParams.SOFT_INPUT_ADJUST_RESIZE or
                WindowManager.LayoutParams.SOFT_INPUT_STATE_VISIBLE
        )

        val now = Calendar.getInstance()
        val todayYmd = StarHelmWidgetStore.formatYmd(now.get(Calendar.YEAR), now.get(Calendar.MONTH), now.get(Calendar.DAY_OF_MONTH))
        val preset = intent?.getStringExtra(EXTRA_PRESET_DUE)?.trim().orEmpty()
        selectedDueYmd = if (preset.matches(Regex("^\\\\d{4}-\\\\d{2}-\\\\d{2}$"))) preset else todayYmd

        val scrim = FrameLayout(this).apply {
            setBackgroundColor(Color.parseColor("#88000000"))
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
            background = roundBg(Color.parseColor("#F51C2029"), 22, Color.parseColor("#24FFFFFF"), 1)
            setPadding(dp(18), dp(16), dp(18), dp(18))
            isClickable = true
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT,
                FrameLayout.LayoutParams.WRAP_CONTENT,
                Gravity.BOTTOM
            ).apply {
                leftMargin = dp(10)
                rightMargin = dp(10)
                bottomMargin = dp(14)
            }
        }

        // Header
        val head = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, dp(10))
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
            setTextColor(Color.parseColor("#9AA4B7"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 16f)
            setPadding(dp(8), dp(2), dp(4), dp(2))
            setOnClickListener { finish() }
        }
        head.addView(headTitle)
        head.addView(closeTv)
        card.addView(head)

        // Title EditText (Multi-line, generous height!)
        val titleInput = EditText(this).apply {
            hint = "准备做什么？（支持换行输入多行内容）"
            setHintTextColor(Color.parseColor("#7D8698"))
            setTextColor(Color.parseColor("#F5F7FA"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 16f)
            background = roundBg(Color.parseColor("#121620"), 12, Color.parseColor("#26FFFFFF"), 1)
            setPadding(dp(14), dp(12), dp(14), dp(12))
            isSingleLine = false
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_MULTI_LINE or InputType.TYPE_TEXT_FLAG_CAP_SENTENCES
            minLines = 2
            maxLines = 4
            minHeight = dp(76)
            gravity = Gravity.TOP or Gravity.START
            isVerticalScrollBarEnabled = true
        }
        card.addView(titleInput)

        // Description EditText (Spacious multi-line notes box)
        val descInput = EditText(this).apply {
            hint = "补充说明 / 详细背景 / 验收标准（可选，支持多行）"
            setHintTextColor(Color.parseColor("#6E7789"))
            setTextColor(Color.parseColor("#D9DFEB"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 14.5f)
            background = roundBg(Color.parseColor("#121620"), 12, Color.parseColor("#1AFFFFFF"), 1)
            setPadding(dp(14), dp(11), dp(14), dp(11))
            isSingleLine = false
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_MULTI_LINE
            minLines = 4
            maxLines = 8
            minHeight = dp(132)
            gravity = Gravity.TOP or Gravity.START
            isVerticalScrollBarEnabled = true
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { topMargin = dp(10) }
        }
        card.addView(descInput)

        // Date Chips Row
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
        val dateLbl = TextView(this).apply {
            text = "日期"
            setTextColor(Color.parseColor("#8C95A8"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            layoutParams = LinearLayout.LayoutParams(dp(34), LinearLayout.LayoutParams.WRAP_CONTENT)
        }
        dateRow.addView(dateLbl)

        listOf(todayYmd to "今天", tomYmd to "明天", afterYmd to "后天", "" to "无").forEach { (ymd, lbl) ->
            val chip = TextView(this).apply {
                text = lbl
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
                setPadding(dp(10), dp(6), dp(10), dp(6))
                layoutParams = LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
                ).apply { rightMargin = dp(6) }
                setOnClickListener {
                    selectedDueYmd = ymd
                    refreshChips(todayYmd, tomYmd, afterYmd)
                }
            }
            dateBtns[ymd] = chip
            dateRow.addView(chip)
        }
        customDateBtn = TextView(this).apply {
            text = "选日期"
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            setPadding(dp(10), dp(6), dp(10), dp(6))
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

        // Priority Chips Row
        val prioRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { topMargin = dp(8) }
        }
        val prioLbl = TextView(this).apply {
            text = "优先"
            setTextColor(Color.parseColor("#8C95A8"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            layoutParams = LinearLayout.LayoutParams(dp(34), LinearLayout.LayoutParams.WRAP_CONTENT)
        }
        prioRow.addView(prioLbl)
        listOf(0 to "无", 1 to "● 低", 3 to "● 中", 5 to "● 高").forEach { (valP, lbl) ->
            val chip = TextView(this).apply {
                text = lbl
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
                setPadding(dp(11), dp(6), dp(11), dp(6))
                layoutParams = LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
                ).apply { rightMargin = dp(6) }
                setOnClickListener {
                    selectedPriority = valP
                    refreshChips(todayYmd, tomYmd, afterYmd)
                }
            }
            prioBtns[valP] = chip
            prioRow.addView(chip)
        }
        card.addView(prioRow)

        // Footer Buttons
        val foot = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.END
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { topMargin = dp(16) }
        }
        val cancelBtn = TextView(this).apply {
            text = "取消"
            setTextColor(Color.parseColor("#9AA4B7"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 14f)
            setPadding(dp(16), dp(10), dp(16), dp(10))
            setOnClickListener { finish() }
        }
        val doSaveTask: () -> Unit = {
            val title = titleInput.text.toString().trim()
            if (title.isEmpty()) {
                Toast.makeText(this@StarHelmWidgetQuickAddActivity, "请先输入待办内容", Toast.LENGTH_SHORT).show()
            } else {
                StarHelmWidgetStore.addTaskOffline(
                    this@StarHelmWidgetQuickAddActivity,
                    title,
                    descInput.text.toString().trim(),
                    selectedDueYmd,
                    selectedPriority
                )
                StarHelmWidgetStore.updateAllWidgetTypes(this@StarHelmWidgetQuickAddActivity)
                StarHelmWidgetSyncScheduler.triggerImmediate(this@StarHelmWidgetQuickAddActivity, "widget_quick_add", force = true)
                Toast.makeText(this@StarHelmWidgetQuickAddActivity, "已添加到星舵待办", Toast.LENGTH_SHORT).show()
                finish()
            }
        }
        val saveBtn = TextView(this).apply {
            text = "保存待办"
            setTextColor(Color.WHITE)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 14.5f)
            typeface = Typeface.DEFAULT_BOLD
            background = roundBg(Color.parseColor("#4C8DFF"), 12)
            setPadding(dp(22), dp(11), dp(22), dp(11))
            setOnClickListener { doSaveTask() }
        }
        foot.addView(cancelBtn)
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
                if (active) Color.parseColor("#2B4C8DFF") else Color.parseColor("#14FFFFFF"),
                9,
                if (active) Color.parseColor("#994C8DFF") else 0,
                if (active) 1 else 0
            )
            tv.setTextColor(if (active) Color.parseColor("#7BB4FF") else Color.parseColor("#B6BFCE"))
            tv.typeface = if (active) Typeface.DEFAULT_BOLD else Typeface.DEFAULT
        }
        customDateBtn.text = if (isCustom) selectedDueYmd.substring(5) else "选日期"
        customDateBtn.background = roundBg(
            if (isCustom) Color.parseColor("#2B4C8DFF") else Color.parseColor("#14FFFFFF"),
            9,
            if (isCustom) Color.parseColor("#994C8DFF") else 0,
            if (isCustom) 1 else 0
        )
        customDateBtn.setTextColor(if (isCustom) Color.parseColor("#7BB4FF") else Color.parseColor("#B6BFCE"))

        for ((p, tv) in prioBtns) {
            val active = selectedPriority == p
            val c = when (p) {
                5 -> Color.parseColor("#F87171")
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
import android.app.DatePickerDialog
import android.content.Intent
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.os.Bundle
import android.util.TypedValue
import android.view.Gravity
import android.view.View
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast
import java.util.Calendar

/**
 * TickTick-aligned Translucent Floating Monthly Calendar Overlay right over the Android Home Screen!
 * NEVER jumps into StarHelm MainActivity — lets users browse months, select any date, inspect day agenda,
 * complete tasks, and quick-add tasks for that date right over the wallpaper.
 */
class StarHelmWidgetCalendarPopupActivity : Activity() {

    private var calYear = 2026
    private var calMonth = 11
    private var selectedYmd = ""

    private lateinit var monthTitleTv: TextView
    private lateinit var gridBox: LinearLayout
    private lateinit var agendaTitleTv: TextView
    private lateinit var agendaScroll: ScrollView
    private lateinit var agendaListBox: LinearLayout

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

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val (y, m, sel) = StarHelmWidgetStore.getCalendarState(this)
        calYear = y
        calMonth = m
        selectedYmd = sel

        val scrim = FrameLayout(this).apply {
            setBackgroundColor(Color.parseColor("#88000000"))
            setOnClickListener { finish() }
        }

        val card = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = roundBg(Color.parseColor("#F51C2029"), 22, Color.parseColor("#24FFFFFF"), 1)
            setPadding(dp(14), dp(14), dp(14), dp(14))
            isClickable = true
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT,
                FrameLayout.LayoutParams.WRAP_CONTENT,
                Gravity.CENTER
            ).apply {
                leftMargin = dp(14)
                rightMargin = dp(14)
            }
        }

        // Top Bar: 2026年12月   [ < 今 > ]  [+]  [✕]
        val head = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, dp(10))
        }
        monthTitleTv = TextView(this).apply {
            setTextColor(Color.parseColor("#F5F7FA"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 16.5f)
            typeface = Typeface.DEFAULT_BOLD
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
            setOnClickListener {
                val parts = selectedYmd.split("-")
                val d = parts.getOrNull(2)?.toIntOrNull() ?: 1
                DatePickerDialog(
                    this@StarHelmWidgetCalendarPopupActivity,
                    { _, y, m, day ->
                        calYear = y
                        calMonth = m
                        selectedYmd = StarHelmWidgetStore.formatYmd(y, m, day)
                        StarHelmWidgetStore.selectCalendarDay(this@StarHelmWidgetCalendarPopupActivity, selectedYmd)
                        StarHelmCalendarWidgetProvider.updateAllWidgets(this@StarHelmWidgetCalendarPopupActivity)
                        renderCalendar()
                    },
                    calYear,
                    calMonth,
                    d.coerceIn(1, 28)
                ).show()
            }
        }
        val navPill = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            background = roundBg(Color.parseColor("#14FFFFFF"), 10)
            setPadding(dp(4), dp(2), dp(4), dp(2))
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { rightMargin = dp(8) }
        }
        val prevBtn = TextView(this).apply {
            text = "‹"
            setTextColor(Color.parseColor("#CFD6E4"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 18f)
            setPadding(dp(8), dp(2), dp(8), dp(2))
            setOnClickListener { shiftMonth(-1) }
        }
        val todayBtn = TextView(this).apply {
            text = "今天"
            setTextColor(Color.parseColor("#7BB4FF"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            typeface = Typeface.DEFAULT_BOLD
            setPadding(dp(6), dp(4), dp(6), dp(4))
            setOnClickListener {
                val now = Calendar.getInstance()
                calYear = now.get(Calendar.YEAR)
                calMonth = now.get(Calendar.MONTH)
                selectedYmd = StarHelmWidgetStore.formatYmd(calYear, calMonth, now.get(Calendar.DAY_OF_MONTH))
                renderCalendar()
            }
        }
        val nextBtn = TextView(this).apply {
            text = "›"
            setTextColor(Color.parseColor("#CFD6E4"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 18f)
            setPadding(dp(8), dp(2), dp(8), dp(2))
            setOnClickListener { shiftMonth(1) }
        }
        navPill.addView(prevBtn)
        navPill.addView(todayBtn)
        navPill.addView(nextBtn)

        val closeBtn = TextView(this).apply {
            text = "✕"
            setTextColor(Color.parseColor("#9AA4B7"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 16f)
            setPadding(dp(6), dp(2), dp(4), dp(2))
            setOnClickListener { finish() }
        }
        head.addView(monthTitleTv)
        head.addView(navPill)
        head.addView(closeBtn)
        card.addView(head)

        // Weekdays row
        val wkRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, 0, 0, dp(4))
        }
        weekdays.forEach { w ->
            wkRow.addView(TextView(this).apply {
                text = w
                gravity = Gravity.CENTER
                setTextColor(Color.parseColor("#8891A3"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
                layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
            })
        }
        card.addView(wkRow)

        gridBox = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        card.addView(gridBox)

        // Divider + Selected Day Agenda Header
        card.addView(View(this).apply {
            setBackgroundColor(Color.parseColor("#18FFFFFF"))
            layoutParams = LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, 1).apply {
                topMargin = dp(8)
                bottomMargin = dp(8)
            }
        })

        val agHead = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, dp(6))
        }
        agendaTitleTv = TextView(this).apply {
            setTextColor(Color.parseColor("#E8ECF4"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
            typeface = Typeface.DEFAULT_BOLD
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        }
        val addDayBtn = TextView(this).apply {
            text = "+ 添加到当日"
            setTextColor(Color.parseColor("#7BB4FF"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            typeface = Typeface.DEFAULT_BOLD
            background = roundBg(Color.parseColor("#244C8DFF"), 10)
            setPadding(dp(10), dp(4), dp(10), dp(4))
            setOnClickListener {
                val i = Intent(this@StarHelmWidgetCalendarPopupActivity, StarHelmWidgetQuickAddActivity::class.java).apply {
                    putExtra(StarHelmWidgetQuickAddActivity.EXTRA_PRESET_DUE, selectedYmd)
                }
                startActivity(i)
            }
        }
        agHead.addView(agendaTitleTv)
        agHead.addView(addDayBtn)
        card.addView(agHead)

        agendaScroll = ScrollView(this).apply {
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT
            )
        }
        agendaListBox = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        agendaScroll.addView(agendaListBox)
        card.addView(agendaScroll)

        scrim.addView(card)
        setContentView(scrim)
        renderCalendar()
    }

    override fun onResume() {
        super.onResume()
        renderCalendar()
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
        renderCalendar()
    }

    private fun renderCalendar() {
        monthTitleTv.text = "\${calYear}年\${calMonth + 1}月 ▾"
        gridBox.removeAllViews()

        val now = Calendar.getInstance()
        val todayYmd = StarHelmWidgetStore.formatYmd(now.get(Calendar.YEAR), now.get(Calendar.MONTH), now.get(Calendar.DAY_OF_MONTH))
        val allTasks = StarHelmWidgetStore.loadAllActiveItems(this)
        val byDate = HashMap<String, ArrayList<WidgetTaskItem>>()
        for (t in allTasks) {
            if (t.dueYmd.isNotBlank()) byDate.getOrPut(t.dueYmd) { ArrayList() }.add(t)
        }

        val first = Calendar.getInstance().apply { set(calYear, calMonth, 1) }
        val startWd = (first.get(Calendar.DAY_OF_WEEK) + 5) % 7
        val daysInMonth = first.getActualMaximum(Calendar.DAY_OF_MONTH)
        val rows = if (startWd + daysInMonth > 35) 6 else 5
        val cursor = Calendar.getInstance().apply { set(calYear, calMonth, 1); add(Calendar.DAY_OF_MONTH, -startWd) }

        for (r in 0 until rows) {
            val rowView = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                layoutParams = LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
                ).apply { bottomMargin = dp(3) }
            }
            for (c in 0 until 7) {
                val cy = cursor.get(Calendar.YEAR)
                val cm = cursor.get(Calendar.MONTH)
                val cd = cursor.get(Calendar.DAY_OF_MONTH)
                val ymd = StarHelmWidgetStore.formatYmd(cy, cm, cd)
                val inMonth = cm == calMonth
                val isToday = ymd == todayYmd
                val isSel = ymd == selectedYmd
                val dayItems = byDate[ymd]

                val cell = LinearLayout(this).apply {
                    orientation = LinearLayout.VERTICAL
                    gravity = Gravity.CENTER_HORIZONTAL
                    setPadding(dp(2), dp(3), dp(2), dp(3))
                    background = if (isSel) roundBg(Color.parseColor("#264C8DFF"), 8, Color.parseColor("#994C8DFF"), 1) else null
                    layoutParams = LinearLayout.LayoutParams(0, dp(42), 1f)
                    setOnClickListener {
                        selectedYmd = ymd
                        StarHelmWidgetStore.selectCalendarDay(this@StarHelmWidgetCalendarPopupActivity, ymd)
                        StarHelmCalendarWidgetProvider.updateAllWidgets(this@StarHelmWidgetCalendarPopupActivity)
                        renderCalendar()
                    }
                }
                val numTv = TextView(this).apply {
                    text = cd.toString()
                    gravity = Gravity.CENTER
                    setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
                    typeface = if (isToday || isSel) Typeface.DEFAULT_BOLD else Typeface.DEFAULT
                    setTextColor(when {
                        isToday -> Color.WHITE
                        inMonth -> Color.parseColor("#ECEFF5")
                        else -> Color.parseColor("#565E70")
                    })
                    if (isToday) background = roundBg(Color.parseColor("#4C8DFF"), 11)
                    layoutParams = LinearLayout.LayoutParams(dp(22), dp(22))
                }
                cell.addView(numTv)

                if (dayItems != null && dayItems.isNotEmpty()) {
                    val top = dayItems[0]
                    val dotColor = when {
                        top.priority >= 5 -> Color.parseColor("#F87171")
                        top.priority >= 3 -> Color.parseColor("#FBBF24")
                        else -> Color.parseColor("#60A5FA")
                    }
                    val badge = TextView(this).apply {
                        text = if (dayItems.size > 1) "\${dayItems.size}项" else "•"
                        gravity = Gravity.CENTER
                        setTextSize(TypedValue.COMPLEX_UNIT_SP, 9f)
                        setTextColor(dotColor)
                        typeface = Typeface.DEFAULT_BOLD
                    }
                    cell.addView(badge)
                }
                rowView.addView(cell)
                cursor.add(Calendar.DAY_OF_MONTH, 1)
            }
            gridBox.addView(rowView)
        }

        // Render Day Agenda
        val selItems = byDate[selectedYmd] ?: emptyList()
        val parts = selectedYmd.split("-")
        val headerTxt = if (parts.size == 3) {
            val y = parts[0].toIntOrNull() ?: calYear
            val m = parts[1].toIntOrNull() ?: (calMonth + 1)
            val d = parts[2].toIntOrNull() ?: 1
            val c = Calendar.getInstance().apply { set(y, m - 1, d) }
            val rel = if (selectedYmd == todayYmd) " · 今天" else ""
            "\${m}月\${d}日 \${wkFull[c.get(Calendar.DAY_OF_WEEK) - 1]}\${rel} (\${selItems.size})"
        } else "$selectedYmd (\${selItems.size})"
        agendaTitleTv.text = headerTxt

        agendaListBox.removeAllViews()
        // Smart height: wrap cleanly for 0-4 tasks (no dead space), cap at 210dp for 5+ tasks
        agendaScroll.layoutParams = LinearLayout.LayoutParams(
            LinearLayout.LayoutParams.MATCH_PARENT,
            if (selItems.size > 4) dp(210) else LinearLayout.LayoutParams.WRAP_CONTENT
        )
        if (selItems.isEmpty()) {
            agendaListBox.addView(TextView(this).apply {
                text = "当日暂无待办 · 点右侧「+ 添加到当日」快速记录"
                setTextColor(Color.parseColor("#7D8698"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
                gravity = Gravity.CENTER
                setPadding(dp(8), dp(20), dp(8), dp(20))
            })
        } else {
            for (item in selItems) {
                val r = LinearLayout(this).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    setPadding(dp(4), dp(9), dp(4), dp(9))
                }
                val cbColor = when {
                    item.priority >= 5 -> Color.parseColor("#E5534B")
                    item.priority >= 3 -> Color.parseColor("#E3A018")
                    item.priority >= 1 -> Color.parseColor("#4C8DFF")
                    else -> Color.parseColor("#7A808E")
                }
                val cb = View(this).apply {
                    background = roundBg(Color.TRANSPARENT, 4, cbColor, 2)
                    layoutParams = LinearLayout.LayoutParams(dp(18), dp(18)).apply { rightMargin = dp(10) }
                    setOnClickListener {
                        StarHelmWidgetStore.markTaskCompletedOffline(this@StarHelmWidgetCalendarPopupActivity, item.id)
                        StarHelmWidgetStore.updateAllWidgetTypes(this@StarHelmWidgetCalendarPopupActivity)
                        Toast.makeText(this@StarHelmWidgetCalendarPopupActivity, "已完成：\${item.title}", Toast.LENGTH_SHORT).show()
                        renderCalendar()
                    }
                }
                val ttl = TextView(this).apply {
                    text = item.title
                    setTextColor(Color.parseColor("#F2F4F8"))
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
                }
                r.addView(cb)
                r.addView(ttl)
                if (item.dueLabel.isNotBlank()) {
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

        scrim.addView(cardContainer)
        setContentView(scrim)
        renderCurrentTask(0)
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
        StarHelmWidgetStore.markTaskCompletedOffline(this, item.id)
        StarHelmWidgetStore.updateAllWidgetTypes(this)
        Toast.makeText(this, "已完成：\${item.title}", Toast.LENGTH_SHORT).show()
        taskList.removeAt(currentIdx)
        if (taskList.isEmpty()) {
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
                    val clean = trimmed.replaceFirst(Regex("^#{1,3}\\\\s+"), "")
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
            aiCard.addView(TextView(this).apply {
                text = item.latestSummary
                setTextColor(Color.parseColor("#E6ECF8"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 14f)
                setLineSpacing(dp(3).toFloat(), 1f)
            })
            bodyContent.addView(aiCard)
        }

        // 4. Full Task Description (Markdown-light + clickable links)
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
            descCard.addView(TextView(this).apply {
                text = formatMarkdownLight(item.description)
                setTextColor(Color.parseColor("#D8E0EE"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 14f)
                setLineSpacing(dp(3).toFloat(), 1f)
                autoLinkMask = Linkify.WEB_URLS
                setLinkTextColor(Color.parseColor("#60A5FA"))
            })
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

        val dm = resources.displayMetrics
        val menuW = dp(210)
        val estMenuH = dp(224)

        val scrim = FrameLayout(this).apply {
            setBackgroundColor(Color.parseColor("#44000000"))
            setOnClickListener {
                finish()
                @Suppress("DEPRECATION")
                overridePendingTransition(0, 0)
            }
        }

        val cardBg = if (isLight) Color.parseColor("#FAFBFD") else Color.parseColor("#F51E232E")
        val cardStroke = if (isLight) Color.parseColor("#22161B26") else Color.parseColor("#2AFFFFFF")
        val txtPrimary = if (isLight) Color.parseColor("#161B26") else Color.parseColor("#F2F4F8")
        val txtMuted = if (isLight) Color.parseColor("#64748B") else Color.parseColor("#8C95A8")
        val activeColor = if (isLight) Color.parseColor("#2563EB") else Color.parseColor("#7BB4FF")
        val activeRowBg = if (isLight) Color.parseColor("#1A2563EB") else Color.parseColor("#244C8DFF")
        val dividerCol = if (isLight) Color.parseColor("#12161B26") else Color.parseColor("#14FFFFFF")

        val card = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = roundBg(cardBg, 16, cardStroke, 1)
            setPadding(dp(8), dp(8), dp(8), dp(8))
            elevation = dp(12).toFloat()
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

module.exports = {
  WIDGET_CONFIG_ACTIVITY_KT,
  WIDGET_QUICKADD_ACTIVITY_KT,
  WIDGET_CALENDAR_POPUP_ACTIVITY_KT,
  WIDGET_TASK_DETAIL_ACTIVITY_KT,
  WIDGET_VIEW_PICKER_ACTIVITY_KT,
};
