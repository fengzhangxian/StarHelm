// Native Kotlin Markdown Renderer, Full-Screen Interactive Image Lightbox (Zoom/Pan/Rotate),
// and Zero-Jitter Finger-Following Vertical-Swipe Rich Task Detail Activity for StarHelm Widgets.

const WIDGET_MARKDOWN_RENDERER_KT = `package dev.starhelm.mobile.widget

import android.content.Context
import android.content.Intent
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.net.Uri
import android.os.Handler
import android.os.Looper
import android.text.SpannableStringBuilder
import android.text.Spanned
import android.text.TextPaint
import android.text.method.LinkMovementMethod
import android.text.style.BackgroundColorSpan
import android.text.style.ClickableSpan
import android.text.style.ForegroundColorSpan
import android.text.style.StrikethroughSpan
import android.text.style.StyleSpan
import android.text.style.TypefaceSpan
import android.util.Base64
import android.util.TypedValue
import android.view.Gravity
import android.view.View
import android.widget.HorizontalScrollView
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import java.io.File
import java.net.HttpURLConnection
import java.net.URL
import java.util.concurrent.Executors

/**
 * Full native Markdown renderer for StarHelm Android widgets & floating overlays.
 * Supports headings, bold, italic, inline code, strikethrough, clickable links,
 * bullet/numbered lists, checklists, blockquotes, fenced code blocks, tables,
 * horizontal rules, inline images (![alt](url)), and DingTalk [图片消息](mediaId=...) cards.
 */
object StarHelmMarkdownRenderer {

    private val imgExecutor = Executors.newFixedThreadPool(3)
    private val mainHandler = Handler(Looper.getMainLooper())
    private val memCache = object : LinkedHashMap<String, Bitmap>(24, 0.75f, true) {
        override fun removeEldestEntry(eldest: MutableMap.MutableEntry<String, Bitmap>?): Boolean = size > 24
    }

    private fun dp(ctx: Context, v: Int): Int = TypedValue.applyDimension(
        TypedValue.COMPLEX_UNIT_DIP, v.toFloat(), ctx.resources.displayMetrics
    ).toInt()

    private fun roundBg(ctx: Context, fillColor: Int, radiusDp: Int, strokeColor: Int = 0, strokeDp: Int = 0): GradientDrawable {
        return GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = dp(ctx, radiusDp).toFloat()
            setColor(fillColor)
            if (strokeDp > 0 && strokeColor != 0) setStroke(dp(ctx, strokeDp), strokeColor)
        }
    }

    fun isDirectImageSource(url: String): Boolean {
        val s = url.trim().lowercase()
        if (s.startsWith("data:image/")) return true
        if (s.startsWith("http://") || s.startsWith("https://")) {
            return s.contains(".png") || s.contains(".jpg") || s.contains(".jpeg") ||
                s.contains(".webp") || s.contains(".gif") || s.contains("image")
        }
        if (s.startsWith("/") && File(url.trim()).exists()) return true
        return false
    }

    fun loadBitmapAsync(source: String, onLoaded: (Bitmap?) -> Unit) {
        val key = source.trim()
        if (key.isEmpty()) {
            onLoaded(null)
            return
        }
        synchronized(memCache) {
            memCache[key]?.let {
                onLoaded(it)
                return
            }
        }
        imgExecutor.execute {
            val bmp = decodeBitmap(key)
            if (bmp != null) {
                synchronized(memCache) { memCache[key] = bmp }
            }
            mainHandler.post { onLoaded(bmp) }
        }
    }

    private fun decodeBitmap(src: String): Bitmap? {
        return try {
            when {
                src.startsWith("data:image/", ignoreCase = true) -> {
                    val comma = src.indexOf(',')
                    if (comma < 0) return null
                    val b64 = src.substring(comma + 1)
                    val bytes = Base64.decode(b64, Base64.DEFAULT)
                    decodeSampled(bytes)
                }
                src.startsWith("http://", ignoreCase = true) || src.startsWith("https://", ignoreCase = true) -> {
                    val conn = (URL(src).openConnection() as HttpURLConnection).apply {
                        connectTimeout = 7000
                        readTimeout = 9000
                        instanceFollowRedirects = true
                        setRequestProperty("User-Agent", "StarHelm-Mobile")
                    }
                    conn.inputStream.use { stream ->
                        val bytes = stream.readBytes()
                        decodeSampled(bytes)
                    }
                }
                else -> {
                    val f = File(src)
                    if (f.exists() && f.isFile) decodeSampled(f.readBytes()) else null
                }
            }
        } catch (_: Exception) {
            null
        }
    }

    private fun decodeSampled(bytes: ByteArray): Bitmap? {
        if (bytes.isEmpty()) return null
        val opts = BitmapFactory.Options().apply { inJustDecodeBounds = true }
        BitmapFactory.decodeByteArray(bytes, 0, bytes.size, opts)
        var sample = 1
        while (opts.outWidth / sample > 2048 || opts.outHeight / sample > 2048) {
            sample *= 2
        }
        val decOpts = BitmapFactory.Options().apply { inSampleSize = sample }
        return BitmapFactory.decodeByteArray(bytes, 0, bytes.size, decOpts)
    }

    fun openMediaTarget(context: Context, taskId: String, target: String, title: String, kind: String) {
        val clean = target.trim()
        if (clean.isEmpty()) return
        if (kind == "image" && (clean.startsWith("http://", true) || clean.startsWith("https://", true) || clean.startsWith("data:image/", true) || File(clean).exists())) {
            val i = Intent(context, StarHelmWidgetImageViewerActivity::class.java).apply {
                putExtra(StarHelmWidgetImageViewerActivity.EXTRA_IMAGE_SRC, clean)
                putExtra(StarHelmWidgetImageViewerActivity.EXTRA_IMAGE_TITLE, title.ifBlank { "图片预览" })
                flags = Intent.FLAG_ACTIVITY_NEW_TASK
            }
            try { context.startActivity(i) } catch (_: Exception) {}
            return
        }
        if (kind == "file" && (clean.startsWith("http://", true) || clean.startsWith("https://", true))) {
            val i = Intent(Intent.ACTION_VIEW, Uri.parse(clean)).apply {
                flags = Intent.FLAG_ACTIVITY_NEW_TASK
            }
            try { context.startActivity(i) } catch (_: Exception) {}
            return
        }
        // Encrypted desktop/DingTalk media or local file -> launch StarHelm FilePreviewModal directly!
        val uri = "starhelm://preview-file?kind=" + Uri.encode(kind) +
            "&taskId=" + Uri.encode(taskId) +
            "&target=" + Uri.encode(clean) +
            "&title=" + Uri.encode(title.ifBlank { if (kind == "image") "图片预览" else "文件预览" })
        val i = StarHelmWidgetProvider.mainActivityIntent(context, uri)
        try { context.startActivity(i) } catch (_: Exception) {}
    }

    fun renderInto(
        context: Context,
        container: LinearLayout,
        markdown: String,
        taskId: String,
        baseTextSizeSp: Float = 14f,
    ) {
        val raw = markdown.replace("\\r\\n", "\\n").replace("\\r", "\\n").trim()
        if (raw.isEmpty()) return
        val lines = raw.split("\\n")
        var i = 0
        while (i < lines.size) {
            val line = lines[i]
            val trimmed = line.trim()

            if (trimmed.isEmpty() || Regex("^dingtalk:[A-Za-z0-9+/=_-]+(?::[A-Za-z0-9+/=_-]+)+$").matches(trimmed)) {
                i++
                continue
            }

            // 1. Fenced code block \`\`\`
            if (trimmed.startsWith("\`\`\`")) {
                val codeLines = ArrayList<String>()
                i++
                while (i < lines.size && !lines[i].trim().startsWith("\`\`\`")) {
                    codeLines.add(lines[i])
                    i++
                }
                if (i < lines.size) i++
                val hs = HorizontalScrollView(context).apply {
                    background = roundBg(context, Color.parseColor("#0B0F17"), 10, Color.parseColor("#1E293B"), 1)
                    setPadding(dp(context, 10), dp(context, 8), dp(context, 10), dp(context, 8))
                    layoutParams = LinearLayout.LayoutParams(
                        LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
                    ).apply { topMargin = dp(context, 4); bottomMargin = dp(context, 6) }
                }
                hs.addView(TextView(context).apply {
                    text = codeLines.joinToString("\\n")
                    typeface = Typeface.MONOSPACE
                    setTextColor(Color.parseColor("#CBD5E1"))
                    setTextSize(TypedValue.COMPLEX_UNIT_SP, (baseTextSizeSp - 1.5f).coerceAtLeast(11.5f))
                })
                container.addView(hs)
                continue
            }

            // 2. Horizontal rule --- / ***
            if (trimmed.matches(Regex("^(-{3,}|\\\\*{3,}|_{3,})$"))) {
                container.addView(View(context).apply {
                    setBackgroundColor(Color.parseColor("#22FFFFFF"))
                    layoutParams = LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, 1).apply {
                        topMargin = dp(context, 6)
                        bottomMargin = dp(context, 6)
                    }
                })
                i++
                continue
            }

            // 3. Standalone Markdown image ![alt](url)
            val imgMatch = Regex("^!\\\\[([^\\\\]]*)\\\\]\\\\(([^)]+)\\\\)$").find(trimmed)
            if (imgMatch != null) {
                val alt = imgMatch.groupValues[1].ifBlank { "图片附件" }
                val src = imgMatch.groupValues[2].trim()
                container.addView(buildInlineImageCard(context, taskId, src, alt))
                i++
                continue
            }

            // 4. DingTalk [图片消息](mediaId=...) or standalone [图片消息] + next line (mediaId=...)
            val dtImgInline = Regex("\\\\[图片消息\\\\]\\\\s*\\\\((mediaId=[^)]+)\\\\)").find(trimmed)
            if (dtImgInline != null) {
                val mediaId = dtImgInline.groupValues[1].removePrefix("mediaId=").trim()
                container.addView(buildInlineImageCard(context, taskId, "dingtalk-media://\$mediaId", "钉钉图片消息"))
                i++
                continue
            }
            if (trimmed == "[图片消息]" && i + 1 < lines.size && lines[i + 1].trim().startsWith("(mediaId=")) {
                val m2 = Regex("mediaId=([^)\\\\s]+)").find(lines[i + 1])
                val mediaId = m2?.groupValues?.getOrNull(1).orEmpty()
                if (mediaId.isNotEmpty()) {
                    container.addView(buildInlineImageCard(context, taskId, "dingtalk-media://\$mediaId", "钉钉图片消息"))
                    val restAfter = lines[i + 1].replaceFirst(Regex("^\\\\(mediaId=[^)]+\\\\)\\\\s*"), "").trim()
                    if (restAfter.isNotEmpty()) {
                        container.addView(makeStyledTextView(context, parseInlineSpans(context, restAfter, taskId), baseTextSizeSp, Color.parseColor("#D8E0EE")))
                    }
                    i += 2
                    continue
                }
            }

            // 5. Headings # / ## / ### / ####
            val headMatch = Regex("^(#{1,4})\\\\s+(.+)$").find(trimmed)
            if (headMatch != null) {
                val level = headMatch.groupValues[1].length
                val content = headMatch.groupValues[2]
                val sp = when (level) {
                    1 -> baseTextSizeSp + 3f
                    2 -> baseTextSizeSp + 2f
                    else -> baseTextSizeSp + 1f
                }
                val tv = makeStyledTextView(context, parseInlineSpans(context, content, taskId), sp, Color.parseColor("#F8FAFC")).apply {
                    typeface = Typeface.DEFAULT_BOLD
                    setPadding(0, dp(context, 7), 0, dp(context, 3))
                }
                container.addView(tv)
                i++
                continue
            }

            // 6. Blockquote > ...
            if (trimmed.startsWith(">")) {
                val qLines = ArrayList<String>()
                while (i < lines.size && lines[i].trim().startsWith(">")) {
                    qLines.add(lines[i].trim().removePrefix(">").trim())
                    i++
                }
                val qRow = LinearLayout(context).apply {
                    orientation = LinearLayout.HORIZONTAL
                    background = roundBg(context, Color.parseColor("#143B82F6"), 8)
                    setPadding(dp(context, 8), dp(context, 6), dp(context, 10), dp(context, 6))
                    layoutParams = LinearLayout.LayoutParams(
                        LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
                    ).apply { topMargin = dp(context, 3); bottomMargin = dp(context, 5) }
                }
                qRow.addView(View(context).apply {
                    background = roundBg(context, Color.parseColor("#4C8DFF"), 2)
                    layoutParams = LinearLayout.LayoutParams(dp(context, 3), LinearLayout.LayoutParams.MATCH_PARENT).apply {
                        rightMargin = dp(context, 8)
                    }
                })
                qRow.addView(makeStyledTextView(context, parseInlineSpans(context, qLines.joinToString("\\n"), taskId), baseTextSizeSp - 0.5f, Color.parseColor("#CBD5E1")))
                container.addView(qRow)
                continue
            }

            // 7. Checklist - [ ] / - [x]
            val chkMatch = Regex("^[-*]\\\\s+\\\\[([ xX])\\\\]\\\\s+(.+)$").find(trimmed)
            if (chkMatch != null) {
                val done = chkMatch.groupValues[1].equals("x", ignoreCase = true)
                val bodyTxt = chkMatch.groupValues[2]
                val row = LinearLayout(context).apply {
                    orientation = LinearLayout.HORIZONTAL
                    setPadding(dp(context, 2), dp(context, 2), 0, dp(context, 3))
                }
                row.addView(TextView(context).apply {
                    text = if (done) "☑" else "☐"
                    setTextColor(if (done) Color.parseColor("#4ADE80") else Color.parseColor("#94A3B8"))
                    setTextSize(TypedValue.COMPLEX_UNIT_SP, baseTextSizeSp)
                    setPadding(0, 0, dp(context, 7), 0)
                })
                val sp = parseInlineSpans(context, bodyTxt, taskId)
                if (done) sp.setSpan(StrikethroughSpan(), 0, sp.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                row.addView(makeStyledTextView(context, sp, baseTextSizeSp, if (done) Color.parseColor("#8C95A8") else Color.parseColor("#D8E0EE")))
                container.addView(row)
                i++
                continue
            }

            // 8. Bullet / Numbered list
            val bulletMatch = Regex("^([-*•]|\\\\d+\\\\.)\\\\s+(.+)$").find(trimmed)
            if (bulletMatch != null) {
                val rawMark = bulletMatch.groupValues[1]
                val marker = if (rawMark == "-" || rawMark == "*") "•" else rawMark
                val bodyTxt = bulletMatch.groupValues[2]
                val row = LinearLayout(context).apply {
                    orientation = LinearLayout.HORIZONTAL
                    setPadding(dp(context, 2), dp(context, 2), 0, dp(context, 3))
                }
                row.addView(TextView(context).apply {
                    text = marker
                    setTextColor(Color.parseColor("#60A5FA"))
                    setTextSize(TypedValue.COMPLEX_UNIT_SP, baseTextSizeSp)
                    typeface = Typeface.DEFAULT_BOLD
                    setPadding(0, 0, dp(context, 7), 0)
                })
                row.addView(makeStyledTextView(context, parseInlineSpans(context, bodyTxt, taskId), baseTextSizeSp, Color.parseColor("#D8E0EE")))
                container.addView(row)
                i++
                continue
            }

            // 9. Markdown Table (| a | b |)
            if (trimmed.startsWith("|") && trimmed.endsWith("|")) {
                val tableRows = ArrayList<List<String>>()
                while (i < lines.size && lines[i].trim().startsWith("|") && lines[i].trim().endsWith("|")) {
                    val rLine = lines[i].trim()
                    if (!rLine.matches(Regex("^[|:\\\\-\\\\s]+$"))) {
                        val cells = rLine.trim('|').split("|").map { it.trim() }
                        tableRows.add(cells)
                    }
                    i++
                }
                if (tableRows.isNotEmpty()) {
                    val hs = HorizontalScrollView(context).apply {
                        background = roundBg(context, Color.parseColor("#0E131D"), 10, Color.parseColor("#1E293B"), 1)
                        setPadding(dp(context, 8), dp(context, 6), dp(context, 8), dp(context, 6))
                        layoutParams = LinearLayout.LayoutParams(
                            LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
                        ).apply { topMargin = dp(context, 4); bottomMargin = dp(context, 6) }
                    }
                    val tBox = LinearLayout(context).apply { orientation = LinearLayout.VERTICAL }
                    tableRows.forEachIndexed { rIdx, cols ->
                        val rView = LinearLayout(context).apply {
                            orientation = LinearLayout.HORIZONTAL
                            setPadding(0, dp(context, 4), 0, dp(context, 4))
                        }
                        cols.forEach { cellTxt ->
                            rView.addView(TextView(context).apply {
                                text = parseInlineSpans(context, cellTxt, taskId)
                                setTextColor(if (rIdx == 0) Color.parseColor("#F8FAFC") else Color.parseColor("#CBD5E1"))
                                typeface = if (rIdx == 0) Typeface.DEFAULT_BOLD else Typeface.DEFAULT
                                setTextSize(TypedValue.COMPLEX_UNIT_SP, baseTextSizeSp - 1f)
                                minWidth = dp(context, 78)
                                setPadding(dp(context, 6), 0, dp(context, 10), 0)
                            })
                        }
                        tBox.addView(rView)
                    }
                    hs.addView(tBox)
                    container.addView(hs)
                }
                continue
            }

            // 10. Regular paragraph (also catches inline ![alt](url) embedded inside text)
            val embeddedImg = Regex("!\\\\[([^\\\\]]*)\\\\]\\\\(([^)]+)\\\\)").find(trimmed)
            if (embeddedImg != null) {
                val before = trimmed.substring(0, embeddedImg.range.first).trim()
                val after = trimmed.substring(embeddedImg.range.last + 1).trim()
                if (before.isNotEmpty()) {
                    container.addView(makeStyledTextView(context, parseInlineSpans(context, before, taskId), baseTextSizeSp, Color.parseColor("#D8E0EE")))
                }
                container.addView(buildInlineImageCard(context, taskId, embeddedImg.groupValues[2].trim(), embeddedImg.groupValues[1].ifBlank { "图片" }))
                if (after.isNotEmpty()) {
                    container.addView(makeStyledTextView(context, parseInlineSpans(context, after, taskId), baseTextSizeSp, Color.parseColor("#D8E0EE")))
                }
            } else {
                container.addView(makeStyledTextView(context, parseInlineSpans(context, trimmed, taskId), baseTextSizeSp, Color.parseColor("#D8E0EE")))
            }
            i++
        }
    }

    private fun makeStyledTextView(context: Context, text: CharSequence, sp: Float, color: Int): TextView {
        return TextView(context).apply {
            this.text = text
            setTextColor(color)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, sp)
            setLineSpacing(dp(context, 3).toFloat(), 1f)
            movementMethod = LinkMovementMethod.getInstance()
            highlightColor = Color.TRANSPARENT
            setPadding(0, dp(context, 1), 0, dp(context, 3))
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            )
        }
    }

    fun buildInlineImageCard(context: Context, taskId: String, src: String, alt: String): View {
        val box = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            background = roundBg(context, Color.parseColor("#161E2E"), 12, Color.parseColor("#2A4C8DFF"), 1)
            setPadding(dp(context, 8), dp(context, 8), dp(context, 8), dp(context, 8))
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { topMargin = dp(context, 5); bottomMargin = dp(context, 6) }
            setOnClickListener { openMediaTarget(context, taskId, src, alt, "image") }
        }
        if (isDirectImageSource(src)) {
            val iv = ImageView(context).apply {
                scaleType = ImageView.ScaleType.CENTER_CROP
                background = roundBg(context, Color.parseColor("#0D111A"), 8)
                clipToOutline = true
                layoutParams = LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, dp(context, 164))
            }
            box.addView(iv)
            loadBitmapAsync(src) { bmp ->
                if (bmp != null) iv.setImageBitmap(bmp)
            }
            box.addView(TextView(context).apply {
                text = "🖼 \$alt · 点击查看大图（缩放 / 旋转 / 拖动）"
                setTextColor(Color.parseColor("#93C5FD"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
                setPadding(dp(context, 2), dp(context, 6), dp(context, 2), 0)
            })
        } else {
            val row = LinearLayout(context).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding(dp(context, 4), dp(context, 4), dp(context, 4), dp(context, 4))
            }
            row.addView(TextView(context).apply {
                text = "🖼"
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 18f)
                setPadding(0, 0, dp(context, 8), 0)
            })
            row.addView(TextView(context).apply {
                text = alt.ifBlank { "图片附件" }
                setTextColor(Color.parseColor("#E2E8F0"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 13.5f)
                typeface = Typeface.DEFAULT_BOLD
                isSingleLine = true
                layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
            })
            row.addView(TextView(context).apply {
                text = "查看大图 ›"
                setTextColor(Color.parseColor("#60A5FA"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
                typeface = Typeface.DEFAULT_BOLD
            })
            box.addView(row)
        }
        return box
    }

    /**
     * Parses inline Markdown spans cleanly with zero raw token leakage:
     * **bold**, __bold__, *italic*, \`code\`, ~~strike~~, [label](url), and bare https:// URLs.
     */
    fun parseInlineSpans(context: Context, input: String, taskId: String): SpannableStringBuilder {
        // Close or strip dangling unclosed bold/code markers caused by server-side truncation (e.g. "**老版 Ap…")
        val normalized = input
            .replace(Regex("\\\\*\\\\*([^*]+?)([…\\\\.]{1,3})$")) { m -> "**" + m.groupValues[1] + "**" + m.groupValues[2] }
            .replace(Regex("\`([^\`]+?)([…\\\\.]{1,3})$")) { m -> "\`" + m.groupValues[1] + "\`" + m.groupValues[2] }
        val tokenRegex = Regex(
            "(\\\\[([^\\\\]]+)\\\\]\\\\(([^)]+)\\\\))|" +
                "(\\\\*\\\\*([^*]+)\\\\*\\\\*)|" +
                "(__([^_]+)__)|" +
                "(\`([^\`]+)\`)|" +
                "(~~([^~]+)~~)|" +
                "(\\\\*([^*\\\\s][^*]*?)\\\\*)|" +
                "(https?://[^\\\\s)\\\\]>]+)"
        )
        val sb = SpannableStringBuilder()
        var last = 0
        for (m in tokenRegex.findAll(normalized)) {
            if (m.range.first > last) {
                sb.append(normalized.substring(last, m.range.first).replace("**", ""))
            }
            val start = sb.length
            when {
                m.groups[1] != null -> {
                    // [label](url)
                    val label = m.groupValues[2]
                    val url = m.groupValues[3].trim()
                    sb.append(label)
                    val isImg = isDirectImageSource(url)
                    sb.setSpan(object : ClickableSpan() {
                        override fun onClick(widget: View) {
                            openMediaTarget(context, taskId, url, label, if (isImg) "image" else "file")
                        }
                        override fun updateDrawState(ds: TextPaint) {
                            ds.color = Color.parseColor("#60A5FA")
                            ds.isUnderlineText = true
                        }
                    }, start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                }
                m.groups[4] != null -> {
                    sb.append(m.groupValues[5])
                    sb.setSpan(StyleSpan(Typeface.BOLD), start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                    sb.setSpan(ForegroundColorSpan(Color.parseColor("#F8FAFC")), start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                }
                m.groups[6] != null -> {
                    sb.append(m.groupValues[7])
                    sb.setSpan(StyleSpan(Typeface.BOLD), start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                    sb.setSpan(ForegroundColorSpan(Color.parseColor("#F8FAFC")), start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                }
                m.groups[8] != null -> {
                    sb.append(" ").append(m.groupValues[9]).append(" ")
                    sb.setSpan(TypefaceSpan("monospace"), start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                    sb.setSpan(BackgroundColorSpan(Color.parseColor("#253047")), start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                    sb.setSpan(ForegroundColorSpan(Color.parseColor("#93C5FD")), start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                }
                m.groups[10] != null -> {
                    sb.append(m.groupValues[11])
                    sb.setSpan(StrikethroughSpan(), start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                    sb.setSpan(ForegroundColorSpan(Color.parseColor("#8C95A8")), start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                }
                m.groups[12] != null -> {
                    sb.append(m.groupValues[13])
                    sb.setSpan(StyleSpan(Typeface.ITALIC), start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                }
                m.groups[14] != null -> {
                    val url = m.groupValues[14]
                    sb.append(url)
                    val isImg = isDirectImageSource(url)
                    sb.setSpan(object : ClickableSpan() {
                        override fun onClick(widget: View) {
                            openMediaTarget(context, taskId, url, url, if (isImg) "image" else "file")
                        }
                        override fun updateDrawState(ds: TextPaint) {
                            ds.color = Color.parseColor("#60A5FA")
                            ds.isUnderlineText = true
                        }
                    }, start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                }
            }
            last = m.range.last + 1
        }
        if (last < normalized.length) {
            sb.append(normalized.substring(last).replace("**", ""))
        }
        return sb
    }
}
`;

const WIDGET_IMAGE_VIEWER_ACTIVITY_KT = `package dev.starhelm.mobile.widget

import android.app.Activity
import android.content.Context
import android.graphics.Bitmap
import android.graphics.Color
import android.graphics.Matrix
import android.graphics.PointF
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.os.Build
import android.os.Bundle
import android.util.TypedValue
import android.view.GestureDetector
import android.view.Gravity
import android.view.MotionEvent
import android.view.ScaleGestureDetector
import android.view.View
import android.view.WindowInsets
import android.widget.FrameLayout
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.ProgressBar
import android.widget.TextView
import android.widget.Toast
import kotlin.math.min

/**
 * Full-Screen Native Interactive Image Viewer right over the Android Home Screen!
 * Supports:
 * - Two-finger pinch zoom (0.5x – 6.0x) around focal point
 * - One-finger smooth drag-to-pan
 * - Double-tap zoom (1.0x <-> 2.5x)
 * - Toolbar buttons: － / 100% / ＋ / ↺ 左转90° / ↻ 右转90° / 复位
 */
class StarHelmWidgetImageViewerActivity : Activity() {

    companion object {
        const val EXTRA_IMAGE_SRC = "image_src"
        const val EXTRA_IMAGE_TITLE = "image_title"
    }

    private lateinit var imageCanvas: ZoomRotateImageView
    private lateinit var zoomPctTv: TextView
    private lateinit var loader: ProgressBar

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
        val src = intent?.getStringExtra(EXTRA_IMAGE_SRC).orEmpty()
        val title = intent?.getStringExtra(EXTRA_IMAGE_TITLE).orEmpty().ifBlank { "图片预览" }
        if (src.isBlank()) {
            finish()
            return
        }

        val root = FrameLayout(this).apply {
            setBackgroundColor(Color.parseColor("#F00A0D14"))
        }

        imageCanvas = ZoomRotateImageView(this) { pct ->
            zoomPctTv.text = "\${pct}%"
        }.apply {
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT, FrameLayout.LayoutParams.MATCH_PARENT
            )
        }
        root.addView(imageCanvas)

        loader = ProgressBar(this).apply {
            layoutParams = FrameLayout.LayoutParams(dp(42), dp(42), Gravity.CENTER)
        }
        root.addView(loader)

        // Top Bar
        val topBar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setBackgroundColor(Color.parseColor("#B80D111A"))
            setPadding(dp(16), dp(12), dp(14), dp(12))
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT, FrameLayout.LayoutParams.WRAP_CONTENT, Gravity.TOP
            )
        }
        val titleTv = TextView(this).apply {
            text = title
            setTextColor(Color.parseColor("#F5F7FA"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 15.5f)
            typeface = Typeface.DEFAULT_BOLD
            isSingleLine = true
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        }
        val closeTv = TextView(this).apply {
            text = "✕"
            setTextColor(Color.parseColor("#E2E8F0"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 18f)
            setPadding(dp(12), dp(4), dp(6), dp(4))
            setOnClickListener { finish() }
        }
        topBar.addView(titleTv)
        topBar.addView(closeTv)
        root.addView(topBar)

        // Bottom Interactive Action Bar: － | 100% | ＋ | ↺ | ↻ | 复位
        val bottomWrap = FrameLayout(this).apply {
            setPadding(dp(16), dp(8), dp(16), dp(22))
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT, FrameLayout.LayoutParams.WRAP_CONTENT, Gravity.BOTTOM
            )
        }
        val toolbar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER
            background = roundBg(Color.parseColor("#E0181D29"), 22, Color.parseColor("#2AFFFFFF"), 1)
            setPadding(dp(10), dp(8), dp(10), dp(8))
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.WRAP_CONTENT, FrameLayout.LayoutParams.WRAP_CONTENT, Gravity.CENTER
            )
        }
        fun toolBtn(label: String, onClick: () -> Unit): TextView = TextView(this).apply {
            text = label
            setTextColor(Color.parseColor("#F1F5F9"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 15f)
            typeface = Typeface.DEFAULT_BOLD
            gravity = Gravity.CENTER
            setPadding(dp(12), dp(6), dp(12), dp(6))
            setOnClickListener { onClick() }
        }
        zoomPctTv = TextView(this).apply {
            text = "100%"
            setTextColor(Color.parseColor("#7BB4FF"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13.5f)
            typeface = Typeface.DEFAULT_BOLD
            gravity = Gravity.CENTER
            minWidth = dp(52)
            setPadding(dp(4), dp(6), dp(4), dp(6))
            setOnClickListener { imageCanvas.resetTransform() }
        }
        toolbar.addView(toolBtn("－") { imageCanvas.zoomBy(0.75f) })
        toolbar.addView(zoomPctTv)
        toolbar.addView(toolBtn("＋") { imageCanvas.zoomBy(1.33f) })
        toolbar.addView(toolBtn("↺") { imageCanvas.rotateBy(-90f) })
        toolbar.addView(toolBtn("↻") { imageCanvas.rotateBy(90f) })
        toolbar.addView(toolBtn("复位") { imageCanvas.resetTransform() })
        bottomWrap.addView(toolbar)
        root.addView(bottomWrap)

        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            root.setOnApplyWindowInsetsListener { _, insets ->
                val bars = insets.getInsets(WindowInsets.Type.systemBars())
                topBar.setPadding(dp(16) + bars.left, dp(12) + bars.top, dp(14) + bars.right, dp(12))
                bottomWrap.setPadding(dp(16) + bars.left, dp(8), dp(16) + bars.right, dp(20) + bars.bottom)
                insets
            }
        }

        setContentView(root)

        StarHelmMarkdownRenderer.loadBitmapAsync(src) { bmp ->
            loader.visibility = View.GONE
            if (bmp != null) {
                imageCanvas.setLoadedBitmap(bmp)
            } else {
                Toast.makeText(this, "图片加载失败", Toast.LENGTH_SHORT).show()
            }
        }
    }
}

private class ZoomRotateImageView(
    context: Context,
    private val onZoomChanged: (Int) -> Unit,
) : ImageView(context) {

    private var bmp: Bitmap? = null
    private val drawMatrix = Matrix()
    private var baseScale = 1f
    private var userScale = 1f
    private var rotationDeg = 0f
    private var panX = 0f
    private var panY = 0f

    private var activePointerId = MotionEvent.INVALID_POINTER_ID
    private val lastTouch = PointF()

    private val scaleDetector = ScaleGestureDetector(context, object : ScaleGestureDetector.SimpleOnScaleGestureListener() {
        override fun onScale(detector: ScaleGestureDetector): Boolean {
            val next = (userScale * detector.scaleFactor).coerceIn(0.5f, 6.0f)
            userScale = next
            applyMatrix()
            return true
        }
    })

    private val gestureDetector = GestureDetector(context, object : GestureDetector.SimpleOnGestureListener() {
        override fun onDoubleTap(e: MotionEvent): Boolean {
            if (userScale > 1.25f) {
                userScale = 1f
                panX = 0f
                panY = 0f
            } else {
                userScale = 2.5f
            }
            applyMatrix()
            return true
        }
    })

    init {
        scaleType = ScaleType.MATRIX
    }

    fun setLoadedBitmap(bitmap: Bitmap) {
        bmp = bitmap
        setImageBitmap(bitmap)
        post { resetTransform() }
    }

    fun zoomBy(factor: Float) {
        userScale = (userScale * factor).coerceIn(0.5f, 6.0f)
        if (userScale <= 1.01f) {
            panX = 0f
            panY = 0f
        }
        applyMatrix()
    }

    fun rotateBy(deltaDeg: Float) {
        rotationDeg = (rotationDeg + deltaDeg) % 360f
        computeBaseScale()
        applyMatrix()
    }

    fun resetTransform() {
        userScale = 1f
        rotationDeg = 0f
        panX = 0f
        panY = 0f
        computeBaseScale()
        applyMatrix()
    }

    override fun onSizeChanged(w: Int, h: Int, oldw: Int, oldh: Int) {
        super.onSizeChanged(w, h, oldw, oldh)
        computeBaseScale()
        applyMatrix()
    }

    private fun computeBaseScale() {
        val b = bmp ?: return
        if (width <= 0 || height <= 0) return
        val swapped = ((rotationDeg.toInt() % 180) + 180) % 180 == 90
        val bw = if (swapped) b.height.toFloat() else b.width.toFloat()
        val bh = if (swapped) b.width.toFloat() else b.height.toFloat()
        baseScale = min(width / bw, height / bh) * 0.94f
    }

    private fun applyMatrix() {
        val b = bmp ?: return
        if (width <= 0 || height <= 0) return
        val s = baseScale * userScale
        drawMatrix.reset()
        drawMatrix.postTranslate(-b.width / 2f, -b.height / 2f)
        drawMatrix.postRotate(rotationDeg)
        drawMatrix.postScale(s, s)
        drawMatrix.postTranslate(width / 2f + panX, height / 2f + panY)
        imageMatrix = drawMatrix
        onZoomChanged((userScale * 100f).toInt())
    }

    override fun onTouchEvent(event: MotionEvent): Boolean {
        scaleDetector.onTouchEvent(event)
        gestureDetector.onTouchEvent(event)
        when (event.actionMasked) {
            MotionEvent.ACTION_DOWN -> {
                activePointerId = event.getPointerId(0)
                lastTouch.set(event.x, event.y)
            }
            MotionEvent.ACTION_MOVE -> {
                if (!scaleDetector.isInProgress) {
                    val idx = event.findPointerIndex(activePointerId)
                    if (idx >= 0) {
                        val x = event.getX(idx)
                        val y = event.getY(idx)
                        panX += (x - lastTouch.x)
                        panY += (y - lastTouch.y)
                        lastTouch.set(x, y)
                        applyMatrix()
                    }
                }
            }
            MotionEvent.ACTION_POINTER_UP -> {
                val pi = event.actionIndex
                if (event.getPointerId(pi) == activePointerId) {
                    val newIdx = if (pi == 0) 1 else 0
                    activePointerId = event.getPointerId(newIdx)
                    lastTouch.set(event.getX(newIdx), event.getY(newIdx))
                }
            }
            MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL -> {
                activePointerId = MotionEvent.INVALID_POINTER_ID
            }
        }
        return true
    }
}
`;

const WIDGET_RICH_TASK_DETAIL_ACTIVITY_KT = `package dev.starhelm.mobile.widget

import android.app.Activity
import android.app.DatePickerDialog
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.util.TypedValue
import android.view.Gravity
import android.view.MotionEvent
import android.view.VelocityTracker
import android.view.View
import android.view.WindowInsets
import android.view.animation.AccelerateInterpolator
import android.view.animation.DecelerateInterpolator
import android.widget.FrameLayout
import android.widget.HorizontalScrollView
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast
import java.util.Calendar
import kotlin.math.abs

/**
 * Commercial-Grade Translucent Floating Task Detail Card over the Home Screen:
 * - Fixed 74% viewport height -> ZERO layout-jump jitter when switching tasks!
 * - Finger-following vertical drag + VelocityTracker + smooth two-stage slide animation!
 * - Inline editable Priority selector, Due/Span quick reschedule bar, Pin / Shelve / Dispatch AI toolbar
 *   with multi-station inline picker, and 4s Completion Undo Snackbar!
 * - Full native Markdown rendering for BOTH AI Progress Summary AND Task Description!
 * - Inline Images & Attachments shelf -> tap images for native Zoom/Pan/Rotate Lightbox,
 *   or tap desktop/DingTalk files to open directly in StarHelm FilePreviewModal!
 */
class StarHelmWidgetTaskDetailActivity : Activity() {

    private var taskList: MutableList<WidgetTaskItem> = mutableListOf()
    private var currentIdx: Int = 0
    private var listSource: String = "widget"
    private var isAnimatingSwitch = false

    private var showPriorityEditor = false
    private var showScheduleEditor = false
    private var showStationPicker = false

    private val mainHandler = Handler(Looper.getMainLooper())
    private var lastCompletedItem: WidgetTaskItem? = null
    private var lastCompletedIndex: Int = 0
    private var undoHideRunnable: Runnable? = null
    private var syncDelayRunnable: Runnable? = null

    private lateinit var cardContainer: LinearLayout
    private lateinit var contentStage: FrameLayout
    private lateinit var bodyScroll: ScrollView
    private lateinit var bodyContent: LinearLayout
    private lateinit var badgeStrip: LinearLayout
    private lateinit var actionToolbar: LinearLayout
    private lateinit var stationPickerStrip: LinearLayout
    private lateinit var counterTv: TextView
    private lateinit var swipeHintTv: TextView
    private lateinit var undoBar: LinearLayout
    private lateinit var undoMsgTv: TextView
    private lateinit var prevBtn: TextView
    private lateinit var nextBtn: TextView
    private lateinit var doneBtn: TextView
    private lateinit var openFullBtn: TextView

    private var downX = 0f
    private var downY = 0f
    private var isDraggingSwitch = false
    private var dragDeltaY = 0f
    private var velocityTracker: VelocityTracker? = null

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
            val fallback = StarHelmWidgetStore.loadAllCachedItems(this, includeShelved = true)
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
        // Fixed card height guarantees ZERO vertical jitter when switching between short and long tasks!
        val fixedCardH = (dm.heightPixels * 0.76f).toInt().coerceIn(dp(460), dm.heightPixels - dp(88))

        val scrim = FrameLayout(this).apply {
            setBackgroundColor(Color.parseColor("#92000000"))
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
            background = roundBg(Color.parseColor("#F71A1F2B"), 22, Color.parseColor("#2AFFFFFF"), 1)
            setPadding(dp(18), dp(14), dp(18), dp(14))
            isClickable = true
            clipChildren = true
            clipToPadding = false
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT,
                fixedCardH,
                Gravity.CENTER
            ).apply {
                leftMargin = dp(14)
                rightMargin = dp(14)
            }
        }

        // Top Bar: Badges + Counter + Close
        val topRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, dp(6))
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

        // Compact Action Toolbar: ★ 置顶 | 搁置 | ⚡ 派给 AI
        actionToolbar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, dp(6))
        }
        cardContainer.addView(actionToolbar)

        // Inline Multi-Station Picker Strip (hidden until 派给 AI tapped with >1 ready stations)
        stationPickerStrip = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            visibility = View.GONE
            setPadding(0, 0, 0, dp(6))
        }
        cardContainer.addView(stationPickerStrip)

        // Clipped Stage for Silky Hardware-Accelerated Slide Transitions
        contentStage = FrameLayout(this).apply {
            clipChildren = true
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, 0, 1f
            )
        }
        bodyScroll = ScrollView(this).apply {
            isVerticalScrollBarEnabled = true
            overScrollMode = View.OVER_SCROLL_NEVER
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT, FrameLayout.LayoutParams.MATCH_PARENT
            )
        }
        bodyContent = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(0, dp(2), 0, dp(10))
        }
        bodyScroll.addView(bodyContent)
        contentStage.addView(bodyScroll)
        cardContainer.addView(contentStage)

        // Inline Completion Undo Snackbar
        undoBar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            background = roundBg(Color.parseColor("#E614233B"), 12, Color.parseColor("#664C8DFF"), 1)
            setPadding(dp(12), dp(8), dp(12), dp(8))
            visibility = View.GONE
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { topMargin = dp(6) }
        }
        undoMsgTv = TextView(this).apply {
            setTextColor(Color.parseColor("#E2E8F0"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
            isSingleLine = true
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        }
        val undoActionBtn = TextView(this).apply {
            text = "撤销"
            setTextColor(Color.parseColor("#7BB4FF"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
            typeface = Typeface.DEFAULT_BOLD
            setPadding(dp(10), dp(2), dp(4), dp(2))
            setOnClickListener { undoLastCompletion() }
        }
        undoBar.addView(undoMsgTv)
        undoBar.addView(undoActionBtn)
        cardContainer.addView(undoBar)

        // Subtle Swipe Hint Strip
        swipeHintTv = TextView(this).apply {
            text = "⇅ 上下滑动或点下方箭头切换任务"
            setTextColor(Color.parseColor("#7E8799"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 11f)
            gravity = Gravity.CENTER
            setPadding(0, dp(6), 0, dp(6))
        }
        cardContainer.addView(swipeHintTv)

        // Bottom Action Bar: [▲] [▼] [✓ 完成] [主程序详情 ↗]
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
            setOnClickListener { animateSwitchBy(-1) }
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
            setOnClickListener { animateSwitchBy(1) }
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
        bindCurrentTask()
    }

    override fun onDestroy() {
        undoHideRunnable?.let { mainHandler.removeCallbacks(it) }
        super.onDestroy()
    }

    override fun dispatchTouchEvent(ev: MotionEvent): Boolean {
        if (taskList.size > 1 && !isAnimatingSwitch) {
            when (ev.actionMasked) {
                MotionEvent.ACTION_DOWN -> {
                    downX = ev.rawX
                    downY = ev.rawY
                    dragDeltaY = 0f
                    isDraggingSwitch = false
                    velocityTracker?.recycle()
                    velocityTracker = VelocityTracker.obtain().apply { addMovement(ev) }
                }
                MotionEvent.ACTION_MOVE -> {
                    velocityTracker?.addMovement(ev)
                    val dx = ev.rawX - downX
                    val dy = ev.rawY - downY
                    val slop = dp(12)
                    if (!isDraggingSwitch && abs(dy) > slop && abs(dy) > abs(dx) * 1.25f) {
                        val atBottomGoingUp = dy < 0 && !bodyScroll.canScrollVertically(1)
                        val atTopGoingDown = dy > 0 && !bodyScroll.canScrollVertically(-1)
                        if (atBottomGoingUp || atTopGoingDown) {
                            isDraggingSwitch = true
                            val cancelEv = MotionEvent.obtain(ev).apply { action = MotionEvent.ACTION_CANCEL }
                            super.dispatchTouchEvent(cancelEv)
                            cancelEv.recycle()
                        }
                    }
                    if (isDraggingSwitch) {
                        dragDeltaY = dy
                        val canMove = (dy < 0 && currentIdx < taskList.size - 1) || (dy > 0 && currentIdx > 0)
                        val damp = if (canMove) 0.56f else 0.18f
                        bodyScroll.translationY = dy * damp
                        bodyScroll.alpha = (1f - abs(dy) / dp(420).toFloat()).coerceIn(0.45f, 1f)
                        return true
                    }
                }
                MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL -> {
                    if (isDraggingSwitch) {
                        isDraggingSwitch = false
                        velocityTracker?.computeCurrentVelocity(1000)
                        val vy = velocityTracker?.yVelocity ?: 0f
                        velocityTracker?.recycle()
                        velocityTracker = null

                        val threshold = dp(60).toFloat()
                        val wantNext = (dragDeltaY < -threshold || vy < -750f) && currentIdx < taskList.size - 1
                        val wantPrev = (dragDeltaY > threshold || vy > 750f) && currentIdx > 0
                        when {
                            wantNext -> animateSwitchBy(1)
                            wantPrev -> animateSwitchBy(-1)
                            else -> {
                                bodyScroll.animate()
                                    .translationY(0f)
                                    .alpha(1f)
                                    .setDuration(170)
                                    .setInterpolator(DecelerateInterpolator(2.2f))
                                    .start()
                            }
                        }
                        return true
                    } else {
                        velocityTracker?.recycle()
                        velocityTracker = null
                    }
                }
            }
        }
        return super.dispatchTouchEvent(ev)
    }

    private fun animateSwitchBy(delta: Int) {
        if (isAnimatingSwitch || taskList.size <= 1) return
        val next = currentIdx + delta
        if (next < 0) {
            Toast.makeText(this, "已经是第一条待办", Toast.LENGTH_SHORT).show()
            return
        }
        if (next >= taskList.size) {
            Toast.makeText(this, "已经是最后一条待办", Toast.LENGTH_SHORT).show()
            return
        }
        isAnimatingSwitch = true
        showPriorityEditor = false
        showScheduleEditor = false
        showStationPicker = false
        val travel = dp(86).toFloat()
        val outY = if (delta > 0) -travel else travel
        val inStartY = if (delta > 0) travel else -travel

        bodyScroll.animate().cancel()
        bodyScroll.animate()
            .translationY(outY)
            .alpha(0f)
            .setDuration(110)
            .setInterpolator(AccelerateInterpolator(1.5f))
            .withEndAction {
                currentIdx = next
                bindCurrentTask()
                bodyScroll.translationY = inStartY
                bodyScroll.alpha = 0f
                bodyScroll.animate()
                    .translationY(0f)
                    .alpha(1f)
                    .setDuration(210)
                    .setInterpolator(DecelerateInterpolator(2.2f))
                    .withEndAction { isAnimatingSwitch = false }
                    .start()
            }
            .start()
    }

    private fun completeCurrentTask() {
        val item = taskList.getOrNull(currentIdx) ?: return
        syncDelayRunnable?.let { mainHandler.removeCallbacks(it) }
        undoHideRunnable?.let { mainHandler.removeCallbacks(it) }

        lastCompletedItem = item
        lastCompletedIndex = currentIdx
        StarHelmWidgetStore.markTaskCompletedOffline(this, item.id)
        StarHelmWidgetStore.updateAllWidgetTypes(this)

        taskList.removeAt(currentIdx)
        if (currentIdx >= taskList.size && taskList.isNotEmpty()) currentIdx = taskList.size - 1

        val shortTtl = if (item.title.length > 14) item.title.take(14) + "…" else item.title
        undoMsgTv.text = "已完成「\$shortTtl」"
        undoBar.visibility = View.VISIBLE

        val emptyAfter = taskList.isEmpty()
        val hideRun = Runnable {
            undoBar.visibility = View.GONE
            lastCompletedItem = null
            if (taskList.isEmpty()) finish()
        }
        undoHideRunnable = hideRun
        mainHandler.postDelayed(hideRun, 4000L)

        val syncRun = Runnable {
            StarHelmWidgetSyncScheduler.triggerImmediate(applicationContext, "widget_detail_complete", force = true)
        }
        syncDelayRunnable = syncRun
        mainHandler.postDelayed(syncRun, 4200L)

        if (emptyAfter) {
            bodyContent.removeAllViews()
            badgeStrip.removeAllViews()
            actionToolbar.removeAllViews()
            stationPickerStrip.visibility = View.GONE
            doneBtn.alpha = 0.4f
            bodyContent.addView(TextView(this).apply {
                text = "本列表待办已全部完成 ✨\\n点下方「撤销」可恢复刚刚完成的任务"
                setTextColor(Color.parseColor("#9AA4B7"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 14f)
                gravity = Gravity.CENTER
                setPadding(dp(12), dp(64), dp(12), dp(40))
            })
        } else {
            showPriorityEditor = false
            showScheduleEditor = false
            showStationPicker = false
            bindCurrentTask()
        }
    }

    private fun undoLastCompletion() {
        val item = lastCompletedItem ?: return
        undoHideRunnable?.let { mainHandler.removeCallbacks(it) }
        syncDelayRunnable?.let { mainHandler.removeCallbacks(it) }
        lastCompletedItem = null
        undoBar.visibility = View.GONE
        doneBtn.alpha = 1f

        StarHelmWidgetStore.undoOrReopenTaskOffline(this, item.id, item.status.ifBlank { "inbox" })
        StarHelmWidgetStore.updateAllWidgetTypes(this)
        StarHelmWidgetSyncScheduler.triggerImmediate(applicationContext, "widget_detail_undo", force = true)

        val insertPos = lastCompletedIndex.coerceIn(0, taskList.size)
        taskList.add(insertPos, item)
        currentIdx = insertPos
        Toast.makeText(this, "已撤销完成", Toast.LENGTH_SHORT).show()
        bindCurrentTask()
    }

    private fun applyInlineEdit(startAt: String? = null, due: String? = null, priority: Int? = null, toastMsg: String) {
        val item = taskList.getOrNull(currentIdx) ?: return
        val updated = StarHelmWidgetStore.editTaskOffline(
            this,
            item.id,
            startAt = startAt,
            due = due,
            priority = priority
        )
        if (updated != null) {
            taskList[currentIdx] = updated
        }
        StarHelmWidgetStore.updateAllWidgetTypes(this)
        StarHelmWidgetSyncScheduler.triggerImmediate(applicationContext, "widget_detail_edit", force = true)
        Toast.makeText(this, toastMsg, Toast.LENGTH_SHORT).show()
        bindCurrentTask()
    }

    private fun executeDispatch(stationId: String, stationName: String) {
        val item = taskList.getOrNull(currentIdx) ?: return
        StarHelmWidgetStore.dispatchTaskOffline(this, item.id, stationId)
        taskList[currentIdx] = item.copy(status = "queued", stationId = stationId.ifBlank { item.stationId })
        showStationPicker = false
        StarHelmWidgetStore.updateAllWidgetTypes(this)
        StarHelmWidgetSyncScheduler.triggerImmediate(applicationContext, "widget_detail_dispatch", force = true)
        val msg = if (stationName.isNotBlank()) "已派给 \$stationName" else "已排队派发给 AI"
        Toast.makeText(this, msg, Toast.LENGTH_SHORT).show()
        bindCurrentTask()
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

    private fun makeToolbarChip(label: String, txtColor: Int, bgColor: Int, strokeColor: Int = 0, onClick: () -> Unit): TextView = TextView(this).apply {
        text = label
        setTextColor(txtColor)
        setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
        typeface = Typeface.DEFAULT_BOLD
        background = roundBg(bgColor, 9, strokeColor, if (strokeColor != 0) 1 else 0)
        setPadding(dp(10), dp(5), dp(10), dp(5))
        isSingleLine = true
        layoutParams = LinearLayout.LayoutParams(
            LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
        ).apply { rightMargin = dp(6) }
        setOnClickListener { onClick() }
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

    private fun formatSize(bytes: Long): String {
        if (bytes <= 0L) return ""
        return when {
            bytes >= 1024 * 1024 -> String.format("%.1f MB", bytes / (1024.0 * 1024.0))
            bytes >= 1024 -> String.format("%.0f KB", bytes / 1024.0)
            else -> "\${bytes} B"
        }
    }

    private fun bindCurrentTask() {
        val item = taskList.getOrNull(currentIdx) ?: return
        doneBtn.alpha = 1f

        // 1. Top Badges (Priority badge is clickable for inline editing!)
        badgeStrip.removeAllViews()
        val stLabel = when (item.status) {
            "running" -> "执行中"
            "review" -> "待验收"
            "queued" -> "排队中"
            "needs_me" -> "待拍板"
            "paused" -> "已暂停"
            "failed" -> "失败"
            "shelved" -> "已搁置"
            else -> "待派发"
        }
        badgeStrip.addView(makeBadge(stLabel, Color.parseColor("#7BB4FF"), Color.parseColor("#284C8DFF")))

        val prioTxt = when {
            item.priority >= 5 -> "紧急 ▾"
            item.priority >= 4 -> "高优 ▾"
            item.priority >= 3 -> "中优 ▾"
            item.priority >= 1 -> "低优 ▾"
            else -> "无优先级 ▾"
        }
        val pCol = when {
            item.priority >= 5 -> Color.parseColor("#F87171")
            item.priority >= 4 -> Color.parseColor("#FB923C")
            item.priority >= 3 -> Color.parseColor("#FBBF24")
            item.priority >= 1 -> Color.parseColor("#60A5FA")
            else -> Color.parseColor("#94A3B8")
        }
        val pBg = when {
            item.priority >= 5 -> Color.parseColor("#3B1F26")
            item.priority >= 4 -> Color.parseColor("#3B2818")
            item.priority >= 3 -> Color.parseColor("#382C16")
            item.priority >= 1 -> Color.parseColor("#1D2E4D")
            else -> Color.parseColor("#1AFFFFFF")
        }
        val prioBadge = makeBadge(prioTxt, pCol, pBg).apply {
            setOnClickListener {
                showPriorityEditor = !showPriorityEditor
                bindCurrentTask()
            }
        }
        badgeStrip.addView(prioBadge)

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
            badgeStrip.addView(makeBadge(srcBadgeTxt.take(8), Color.parseColor("#CBD5E1"), Color.parseColor("#18FFFFFF")))
        }

        // 2. Action Toolbar: ★ 置顶 | 搁置 | ⚡ 派给 AI
        actionToolbar.removeAllViews()
        actionToolbar.addView(
            makeToolbarChip(
                if (item.pinned) "★ 已置顶" else "★ 置顶",
                if (item.pinned) Color.parseColor("#FBBF24") else Color.parseColor("#CBD5E1"),
                if (item.pinned) Color.parseColor("#33FBBF24") else Color.parseColor("#14FFFFFF"),
                if (item.pinned) Color.parseColor("#88FBBF24") else 0
            ) {
                val nextPinned = StarHelmWidgetStore.togglePinTaskOffline(this, item.id)
                taskList[currentIdx] = item.copy(pinned = nextPinned)
                StarHelmWidgetStore.updateAllWidgetTypes(this)
                StarHelmWidgetSyncScheduler.triggerImmediate(applicationContext, "widget_detail_pin", force = true)
                Toast.makeText(this, if (nextPinned) "已置顶" else "已取消置顶", Toast.LENGTH_SHORT).show()
                bindCurrentTask()
            }
        )
        if (item.status != "shelved") {
            actionToolbar.addView(
                makeToolbarChip(
                    "搁置",
                    Color.parseColor("#CBD5E1"),
                    Color.parseColor("#14FFFFFF")
                ) {
                    StarHelmWidgetStore.shelveTaskOffline(this, item.id)
                    StarHelmWidgetStore.updateAllWidgetTypes(this)
                    StarHelmWidgetSyncScheduler.triggerImmediate(applicationContext, "widget_detail_shelve", force = true)
                    Toast.makeText(this, "已搁置：\${item.title}", Toast.LENGTH_SHORT).show()
                    taskList.removeAt(currentIdx)
                    if (taskList.isEmpty()) {
                        finish()
                    } else {
                        if (currentIdx >= taskList.size) currentIdx = taskList.size - 1
                        bindCurrentTask()
                    }
                }
            )
        }
        val readyStations = StarHelmWidgetStore.loadStations(this).filter { it.ready }
        actionToolbar.addView(
            makeToolbarChip(
                "⚡ 派给 AI",
                Color.parseColor("#93C5FD"),
                Color.parseColor("#244C8DFF"),
                Color.parseColor("#554C8DFF")
            ) {
                if (readyStations.size > 1) {
                    showStationPicker = !showStationPicker
                    bindCurrentTask()
                } else {
                    val st = readyStations.firstOrNull()
                    executeDispatch(st?.id.orEmpty(), st?.name.orEmpty())
                }
            }
        )

        // Multi-station inline picker when >1 ready stations
        stationPickerStrip.removeAllViews()
        if (showStationPicker && readyStations.size > 1) {
            stationPickerStrip.visibility = View.VISIBLE
            stationPickerStrip.addView(TextView(this).apply {
                text = "选工位:"
                setTextColor(Color.parseColor("#8C95A8"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
                setPadding(0, 0, dp(6), 0)
            })
            val hs = HorizontalScrollView(this).apply {
                isHorizontalScrollBarEnabled = false
                layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
            }
            val inner = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }
            for (st in readyStations) {
                inner.addView(makeToolbarChip(st.name, Color.parseColor("#86EFAC"), Color.parseColor("#2222C55E"), Color.parseColor("#6622C55E")) {
                    executeDispatch(st.id, st.name)
                })
            }
            hs.addView(inner)
            stationPickerStrip.addView(hs)
        } else {
            stationPickerStrip.visibility = View.GONE
        }

        val multi = taskList.size > 1
        counterTv.text = if (multi) "\${currentIdx + 1}/\${taskList.size}" else ""
        swipeHintTv.visibility = if (multi) View.VISIBLE else View.GONE
        prevBtn.visibility = if (multi) View.VISIBLE else View.GONE
        nextBtn.visibility = if (multi) View.VISIBLE else View.GONE
        prevBtn.alpha = if (currentIdx > 0) 1f else 0.35f
        nextBtn.alpha = if (currentIdx < taskList.size - 1) 1f else 0.35f

        bodyContent.removeAllViews()
        bodyScroll.scrollTo(0, 0)

        // Inline Priority Editor Strip (toggled by clicking priority badge)
        if (showPriorityEditor) {
            val prioCard = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                background = roundBg(Color.parseColor("#161D2C"), 12, Color.parseColor("#334C8DFF"), 1)
                setPadding(dp(10), dp(8), dp(10), dp(8))
                layoutParams = LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
                ).apply { bottomMargin = dp(8) }
            }
            listOf(0 to "无", 1 to "低", 3 to "中", 4 to "高", 5 to "紧急").forEach { (pVal, lbl) ->
                val active = item.priority == pVal
                val col = when (pVal) {
                    5 -> Color.parseColor("#F87171")
                    4 -> Color.parseColor("#FB923C")
                    3 -> Color.parseColor("#FBBF24")
                    1 -> Color.parseColor("#60A5FA")
                    else -> Color.parseColor("#94A3B8")
                }
                prioCard.addView(TextView(this).apply {
                    text = lbl
                    gravity = Gravity.CENTER
                    setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
                    typeface = if (active) Typeface.DEFAULT_BOLD else Typeface.DEFAULT
                    setTextColor(if (active) Color.WHITE else col)
                    background = roundBg(
                        if (active) col else Color.parseColor("#14FFFFFF"),
                        8
                    )
                    setPadding(dp(6), dp(6), dp(6), dp(6))
                    layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply {
                        if (pVal != 5) rightMargin = dp(5)
                    }
                    setOnClickListener {
                        showPriorityEditor = false
                        applyInlineEdit(priority = pVal, toastMsg = "优先级已设为\$lbl")
                    }
                })
            }
            bodyContent.addView(prioCard)
        }

        // 1. Full Multi-line Title
        bodyContent.addView(TextView(this).apply {
            text = if (item.pinned) "★ \${item.title}" else item.title
            setTextColor(Color.parseColor("#F8FAFC"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 18.5f)
            typeface = Typeface.DEFAULT_BOLD
            setLineSpacing(dp(3).toFloat(), 1f)
            setPadding(0, dp(2), 0, dp(10))
        })

        // 2. Structured Metadata Card (clickable Due/Span row for inline quick-reschedule!)
        val metaCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = roundBg(Color.parseColor("#121722"), 14, Color.parseColor("#18FFFFFF"), 1)
            setPadding(dp(12), dp(9), dp(12), dp(9))
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { bottomMargin = dp(10) }
        }
        val dueDisplay = when {
            item.spanLabel.isNotBlank() -> "\${item.startYmd} ~ \${item.dueYmd}"
            item.dueAt.isNotBlank() && item.dueLabel.isNotBlank() && !item.dueAt.contains(item.dueLabel) ->
                "\${item.dueAt}（\${item.dueLabel}）"
            item.dueAt.isNotBlank() -> item.dueAt
            item.dueYmd.isNotBlank() && item.dueLabel.isNotBlank() && !item.dueYmd.contains(item.dueLabel) ->
                "\${item.dueYmd}（\${item.dueLabel}）"
            item.dueLabel.isNotBlank() -> item.dueLabel
            else -> "未设置"
        }
        val overdueTag = if (item.overdue) " · 已逾期" else ""
        val dueRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, dp(4), 0, dp(4))
            setOnClickListener {
                showScheduleEditor = !showScheduleEditor
                bindCurrentTask()
            }
        }
        dueRow.addView(TextView(this).apply {
            text = if (item.spanLabel.isNotBlank()) "排期范围" else "截止时间"
            setTextColor(Color.parseColor("#8C95A8"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
            layoutParams = LinearLayout.LayoutParams(dp(72), LinearLayout.LayoutParams.WRAP_CONTENT)
        })
        dueRow.addView(TextView(this).apply {
            text = dueDisplay + overdueTag
            setTextColor(if (item.overdue) Color.parseColor("#F87171") else Color.parseColor("#93C5FD"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13.5f)
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        })
        dueRow.addView(TextView(this).apply {
            text = if (showScheduleEditor) "收起 ▴" else "改期 ▾"
            setTextColor(Color.parseColor("#7BB4FF"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
            typeface = Typeface.DEFAULT_BOLD
            setPadding(dp(6), dp(2), 0, dp(2))
        })
        metaCard.addView(dueRow)

        // Inline Quick-Reschedule Bar inside metaCard
        if (showScheduleEditor) {
            val now = Calendar.getInstance()
            val todayYmd = StarHelmWidgetStore.formatYmd(now.get(Calendar.YEAR), now.get(Calendar.MONTH), now.get(Calendar.DAY_OF_MONTH))
            val tomCal = Calendar.getInstance().apply { add(Calendar.DAY_OF_MONTH, 1) }
            val tomYmd = StarHelmWidgetStore.formatYmd(tomCal.get(Calendar.YEAR), tomCal.get(Calendar.MONTH), tomCal.get(Calendar.DAY_OF_MONTH))
            val wkCal = Calendar.getInstance().apply { add(Calendar.DAY_OF_MONTH, 7) }
            val nextWeekYmd = StarHelmWidgetStore.formatYmd(wkCal.get(Calendar.YEAR), wkCal.get(Calendar.MONTH), wkCal.get(Calendar.DAY_OF_MONTH))
            val clock = StarHelmWidgetStore.extractClockTime(item.dueAt)

            fun withClock(ymd: String): String = if (clock.isNotBlank()) "\$ymd \$clock" else ymd

            val schedScroll = HorizontalScrollView(this).apply {
                isHorizontalScrollBarEnabled = false
                setPadding(0, dp(6), 0, dp(6))
            }
            val schedInner = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }
            schedInner.addView(makeToolbarChip("今天", Color.parseColor("#93C5FD"), Color.parseColor("#244C8DFF")) {
                showScheduleEditor = false
                applyInlineEdit(due = withClock(todayYmd), toastMsg = "已改到今天")
            })
            schedInner.addView(makeToolbarChip("明天", Color.parseColor("#93C5FD"), Color.parseColor("#244C8DFF")) {
                showScheduleEditor = false
                applyInlineEdit(due = withClock(tomYmd), toastMsg = "已改到明天")
            })
            schedInner.addView(makeToolbarChip("下周", Color.parseColor("#93C5FD"), Color.parseColor("#244C8DFF")) {
                showScheduleEditor = false
                applyInlineEdit(due = withClock(nextWeekYmd), toastMsg = "已改到下周")
            })
            schedInner.addView(makeToolbarChip("设开始日", Color.parseColor("#C7D2FE"), Color.parseColor("#2A6366F1")) {
                val base = Calendar.getInstance()
                DatePickerDialog(
                    this@StarHelmWidgetTaskDetailActivity,
                    { _, y, m, d ->
                        val pickedStart = StarHelmWidgetStore.formatYmd(y, m, d)
                        showScheduleEditor = false
                        applyInlineEdit(startAt = pickedStart, toastMsg = "开始日期已设为 \$pickedStart")
                    },
                    base.get(Calendar.YEAR),
                    base.get(Calendar.MONTH),
                    base.get(Calendar.DAY_OF_MONTH)
                ).show()
            })
            schedInner.addView(makeToolbarChip("选截止日", Color.parseColor("#E2E8F0"), Color.parseColor("#1AFFFFFF")) {
                val base = Calendar.getInstance()
                DatePickerDialog(
                    this@StarHelmWidgetTaskDetailActivity,
                    { _, y, m, d ->
                        val pickedDue = StarHelmWidgetStore.formatYmd(y, m, d)
                        showScheduleEditor = false
                        applyInlineEdit(due = withClock(pickedDue), toastMsg = "截止日期已设为 \$pickedDue")
                    },
                    base.get(Calendar.YEAR),
                    base.get(Calendar.MONTH),
                    base.get(Calendar.DAY_OF_MONTH)
                ).show()
            })
            schedInner.addView(makeToolbarChip("清除", Color.parseColor("#FCA5A5"), Color.parseColor("#26E5534B")) {
                showScheduleEditor = false
                applyInlineEdit(startAt = "", due = "", toastMsg = "已清除排期")
            })
            schedScroll.addView(schedInner)
            metaCard.addView(schedScroll)
        }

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

        // 3. AI Progress Summary — Full Native Markdown Rendering (ZERO raw ** or ###!)
        if (item.latestSummary.isNotBlank()) {
            val aiCard = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
                background = roundBg(Color.parseColor("#18253D"), 14, Color.parseColor("#444C8DFF"), 1)
                setPadding(dp(12), dp(10), dp(12), dp(10))
                layoutParams = LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
                ).apply { bottomMargin = dp(10) }
            }
            aiCard.addView(TextView(this).apply {
                text = "AI 进展摘要"
                setTextColor(Color.parseColor("#7BB4FF"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
                typeface = Typeface.DEFAULT_BOLD
                setPadding(0, 0, 0, dp(5))
            })
            StarHelmMarkdownRenderer.renderInto(this, aiCard, item.latestSummary, item.id, 14f)
            bodyContent.addView(aiCard)
        }

        // 4. Full Task Description — Full Native Markdown Rendering + Inline Images & Clickable Links
        if (item.description.isNotBlank()) {
            val descCard = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
                background = roundBg(Color.parseColor("#121722"), 14, Color.parseColor("#18FFFFFF"), 1)
                setPadding(dp(12), dp(10), dp(12), dp(10))
                layoutParams = LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
                ).apply { bottomMargin = dp(10) }
            }
            descCard.addView(TextView(this).apply {
                text = "任务描述"
                setTextColor(Color.parseColor("#9AA4B7"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
                typeface = Typeface.DEFAULT_BOLD
                setPadding(0, 0, 0, dp(5))
            })
            StarHelmMarkdownRenderer.renderInto(this, descCard, item.description, item.id, 14f)
            bodyContent.addView(descCard)
        }

        // 5. Attachments & Images Shelf (Images -> Interactive Lightbox; Files -> Direct Preview!)
        if (item.attachments.isNotEmpty()) {
            val attCard = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
                background = roundBg(Color.parseColor("#121722"), 14, Color.parseColor("#18FFFFFF"), 1)
                setPadding(dp(12), dp(10), dp(12), dp(10))
            }
            attCard.addView(TextView(this).apply {
                text = "附件与图片 (\${item.attachments.size})"
                setTextColor(Color.parseColor("#9AA4B7"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
                typeface = Typeface.DEFAULT_BOLD
                setPadding(0, 0, 0, dp(6))
            })
            for (att in item.attachments) {
                val isImg = att.kind == "image" || att.mimeType.startsWith("image/", true)
                if (isImg) {
                    val imgSrc = att.previewUrl.ifBlank { att.target }
                    attCard.addView(StarHelmMarkdownRenderer.buildInlineImageCard(this, item.id, imgSrc, att.name.ifBlank { "图片附件" }))
                } else {
                    val fRow = LinearLayout(this).apply {
                        orientation = LinearLayout.HORIZONTAL
                        gravity = Gravity.CENTER_VERTICAL
                        background = roundBg(Color.parseColor("#1A2233"), 11, Color.parseColor("#24FFFFFF"), 1)
                        setPadding(dp(10), dp(9), dp(10), dp(9))
                        layoutParams = LinearLayout.LayoutParams(
                            LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
                        ).apply { bottomMargin = dp(6) }
                        setOnClickListener {
                            StarHelmMarkdownRenderer.openMediaTarget(this@StarHelmWidgetTaskDetailActivity, item.id, att.target, att.name, "file")
                        }
                    }
                    fRow.addView(TextView(this).apply {
                        text = "📄"
                        setTextSize(TypedValue.COMPLEX_UNIT_SP, 16f)
                        setPadding(0, 0, dp(8), 0)
                    })
                    val metaCol = LinearLayout(this).apply {
                        orientation = LinearLayout.VERTICAL
                        layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
                    }
                    metaCol.addView(TextView(this).apply {
                        text = att.name.ifBlank { "未命名文件" }
                        setTextColor(Color.parseColor("#ECEFF5"))
                        setTextSize(TypedValue.COMPLEX_UNIT_SP, 13.5f)
                        typeface = Typeface.DEFAULT_BOLD
                        isSingleLine = true
                    })
                    val sz = formatSize(att.sizeBytes)
                    if (sz.isNotBlank()) {
                        metaCol.addView(TextView(this).apply {
                            text = sz
                            setTextColor(Color.parseColor("#8C95A8"))
                            setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
                        })
                    }
                    fRow.addView(metaCol)
                    fRow.addView(TextView(this).apply {
                        text = "查看 ›"
                        setTextColor(Color.parseColor("#60A5FA"))
                        setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
                        typeface = Typeface.DEFAULT_BOLD
                    })
                    attCard.addView(fRow)
                }
            }
            bodyContent.addView(attCard)
        }
    }
}
`;

module.exports = {
  WIDGET_MARKDOWN_RENDERER_KT,
  WIDGET_IMAGE_VIEWER_ACTIVITY_KT,
  WIDGET_RICH_TASK_DETAIL_ACTIVITY_KT,
};
