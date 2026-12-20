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
import android.text.TextUtils
import android.text.method.LinkMovementMethod
import android.text.style.BackgroundColorSpan
import android.text.style.ClickableSpan
import android.text.style.ForegroundColorSpan
import android.text.style.StrikethroughSpan
import android.text.style.StyleSpan
import android.text.style.TypefaceSpan
import android.util.Base64
import android.util.LruCache
import android.util.TypedValue
import android.view.Gravity
import android.view.View
import android.widget.HorizontalScrollView
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.InputStream
import java.net.HttpURLConnection
import java.net.Inet4Address
import java.net.Inet6Address
import java.net.InetAddress
import java.net.URL
import java.util.concurrent.Executors

/**
 * Full native Markdown renderer for StarHelm Android widgets & floating overlays.
 * Supports headings, bold, italic, inline code, strikethrough, clickable links,
 * bullet/numbered lists, checklists, blockquotes, fenced code blocks, tables,
 * horizontal rules, inline images (![alt](url)), and DingTalk [图片消息](mediaId=...) cards.
 */
object StarHelmMarkdownRenderer {

    private const val MAX_IMAGE_DOWNLOAD_BYTES = 12 * 1024 * 1024
    private const val MAX_IMAGE_REDIRECTS = 3
    private val imgExecutor = Executors.newFixedThreadPool(3)
    private val mainHandler = Handler(Looper.getMainLooper())
    private val memCache = object : LruCache<String, Bitmap>(16 * 1024) {
        override fun sizeOf(key: String, value: Bitmap): Int =
            (value.allocationByteCount / 1024).coerceAtLeast(1)
    }

    private fun readStreamBounded(stream: InputStream, maxBytes: Int = MAX_IMAGE_DOWNLOAD_BYTES): ByteArray? {
        val out = ByteArrayOutputStream()
        val buf = ByteArray(16 * 1024)
        var total = 0
        while (true) {
            val n = stream.read(buf)
            if (n <= 0) break
            total += n
            if (total > maxBytes) return null
            out.write(buf, 0, n)
        }
        return out.toByteArray()
    }

    // Hoisted compiled regex constants (zero per-line / per-render Pattern compilation)
    private val TITLE_SPLIT_RE = Regex("^(\\\\S+)\\\\s+[\\\"'].*[\\\"']$")
    private val MD_IMG_RE = Regex("!\\\\[([^\\\\]]*)\\\\]\\\\(([^)]+)\\\\)")
    private val HTML_IMG_TAG_RE = Regex("<img\\\\b[^>]*>", RegexOption.IGNORE_CASE)
    private val HTML_IMG_SRC_RE = Regex("\\\\bsrc\\\\s*=\\\\s*(?:\\\"([^\\\"]+)\\\"|'([^']+)'|([^\\\\s>]+))", RegexOption.IGNORE_CASE)
    private val HTML_IMG_ALT_RE = Regex("\\\\balt\\\\s*=\\\\s*(?:\\\"([^\\\"]*)\\\"|'([^']*)')", RegexOption.IGNORE_CASE)
    private val DT_LINK_MEDIA_RE = Regex("\\\\[([^\\\\]]+)\\\\]\\\\s*\\\\(mediaId=([^)]+)\\\\)", RegexOption.IGNORE_CASE)
    private val DT_INLINE_MEDIA_RE = Regex("\\\\[图片(?:消息)?\\\\]\\\\s*mediaId\\\\s*[:=]\\\\s*([^\\\\s,;\\\\)\\\\]]+)", RegexOption.IGNORE_CASE)
    private val OBSIDIAN_EMBED_RE = Regex("!\\\\[\\\\[([^\\\\]|]+)(?:\\\\|([^\\\\]]*))?\\\\]\\\\]")
    private val SIZE_ALIAS_RE = Regex("^\\\\d+(?:x\\\\d+)?$")
    private val BARE_DT_MEDIA_RE = Regex("dingtalk-media://[^\\\\s\\\\)\\\\]>\\\"']+", RegexOption.IGNORE_CASE)
    private val DT_META_LINE_RE = Regex("^dingtalk:[A-Za-z0-9+/=_-]+(?::[A-Za-z0-9+/=_-]+)+$")
    private val HR_RE = Regex("^(-{3,}|\\\\*{3,}|_{3,})$")
    private val MEDIA_ID_RE = Regex("mediaId=([^)\\\\s]+)")
    private val MEDIA_ID_PREFIX_RE = Regex("^\\\\(mediaId=[^)]+\\\\)\\\\s*")
    private val HEADING_RE = Regex("^(#{1,4})\\\\s+(.+)$")
    private val CHECKLIST_RE = Regex("^[-*]\\\\s+\\\\[([ xX])\\\\]\\\\s+(.+)$")
    private val BULLET_RE = Regex("^([-*•]|\\\\d+\\\\.)\\\\s+(.+)$")
    private val TABLE_SEP_RE = Regex("^[|:\\\\-\\\\s]+$")
    private val DOUBLE_STAR_RE = Regex("\\\\*\\\\*")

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

    private data class InlineMediaToken(
        val range: IntRange,
        val src: String,
        val alt: String,
    )

    fun normalizeLocalFilePath(context: Context, src: String): String? =
        StarHelmWidgetStore.normalizeLocalFilePath(context, src)

    fun isAuthGatedOrProxyRequired(src: String): Boolean {
        val s = src.trim().lowercase()
        if (s.isEmpty()) return false
        if (s.startsWith("dingtalk-media://") ||
            s.startsWith("source-media:") ||
            s.startsWith("mediaid=")
        ) {
            return true
        }
        val isWinPath = (s.length >= 3 && s[0] in 'a'..'z' && s[1] == ':' && (s[2] == '/' || s[2] == '\\\\')) ||
            s.startsWith("\\\\\\\\")
        if (isWinPath) return true
        return s.contains("devops.aliyun.com") ||
            s.contains("fileidentifier=") ||
            s.contains("dida365.com") ||
            s.contains("ticktick.com") ||
            s.contains("dingtalk.com") ||
            s.contains("dingtalk-media://") ||
            s.contains("oapi.dingtalk") ||
            s.contains("alidocs.dingtalk")
    }

    fun isDirectImageSource(context: Context, url: String, explicitImageSlot: Boolean = false): Boolean {
        val clean = url.trim()
        if (clean.isEmpty()) return false
        val s = clean.lowercase()
        if (s.startsWith("data:image/")) return true
        if (normalizeLocalFilePath(context, clean) != null) return true
        if (s.startsWith("http://") || s.startsWith("https://")) {
            if (isAuthGatedOrProxyRequired(clean)) return false
            if (explicitImageSlot) return true
            val pathOnly = s.substringBefore('?').substringBefore('#')
            return pathOnly.endsWith(".png") ||
                pathOnly.endsWith(".jpg") ||
                pathOnly.endsWith(".jpeg") ||
                pathOnly.endsWith(".webp") ||
                pathOnly.endsWith(".gif") ||
                pathOnly.endsWith(".bmp") ||
                pathOnly.endsWith(".avif") ||
                s.contains("image")
        }
        return false
    }

    fun loadBitmapAsync(context: Context, source: String, onLoaded: (Bitmap?) -> Unit) {
        val appContext = context.applicationContext ?: context
        val raw = source.trim()
        if (raw.isEmpty()) {
            onLoaded(null)
            return
        }
        memCache.get(raw)?.let {
            onLoaded(it)
            return
        }
        imgExecutor.execute {
            val key = normalizeLocalFilePath(appContext, raw) ?: raw
            val cached = memCache.get(key)
            if (cached != null) {
                memCache.put(raw, cached)
                mainHandler.post { onLoaded(cached) }
                return@execute
            }
            val bmp = decodeBitmap(appContext, key)
            if (bmp != null) {
                memCache.put(key, bmp)
                if (raw != key) memCache.put(raw, bmp)
            }
            mainHandler.post { onLoaded(bmp) }
        }
    }

    private fun decodeSampledFile(path: String): Bitmap? {
        val opts = BitmapFactory.Options().apply { inJustDecodeBounds = true }
        BitmapFactory.decodeFile(path, opts)
        if (opts.outWidth <= 0 || opts.outHeight <= 0) return null
        var sample = 1
        while (opts.outWidth / sample > 2048 || opts.outHeight / sample > 2048) {
            sample *= 2
        }
        val decOpts = BitmapFactory.Options().apply { inSampleSize = sample }
        return BitmapFactory.decodeFile(path, decOpts)
    }

    private fun isBlockedIpv4(b0: Int, b1: Int): Boolean {
        if (b0 == 0) return true
        if (b0 == 10) return true
        if (b0 == 100 && (b1 and 0xC0) == 64) return true
        if (b0 == 127) return true
        if (b0 == 169 && b1 == 254) return true
        if (b0 == 172 && (b1 and 0xF0) == 16) return true
        if (b0 == 192 && b1 == 168) return true
        if (b0 >= 224) return true
        return false
    }

    private fun isSafeRemoteImageUrl(rawUrl: String): Boolean {
        return try {
            val url = URL(rawUrl.trim())
            if (!url.protocol.equals("https", ignoreCase = true)) return false
            val host = url.host?.trim()?.removePrefix("[")?.removeSuffix("]").orEmpty()
            if (host.isEmpty()) return false
            val addrs = InetAddress.getAllByName(host)
            if (addrs.isEmpty()) return false
            for (addr in addrs) {
                if (addr.isAnyLocalAddress ||
                    addr.isLoopbackAddress ||
                    addr.isLinkLocalAddress ||
                    addr.isSiteLocalAddress ||
                    addr.isMulticastAddress
                ) {
                    return false
                }
                val raw = addr.address
                when (addr) {
                    is Inet4Address -> {
                        if (raw.size < 4) return false
                        val b0 = raw[0].toInt() and 0xFF
                        val b1 = raw[1].toInt() and 0xFF
                        if (isBlockedIpv4(b0, b1)) return false
                    }
                    is Inet6Address -> {
                        if (raw.size < 16) return false
                        val b0 = raw[0].toInt() and 0xFF
                        if ((b0 and 0xFE) == 0xFC) return false
                        var isV4Mapped = true
                        for (i in 0..9) {
                            if (raw[i].toInt() != 0) {
                                isV4Mapped = false
                                break
                            }
                        }
                        if (isV4Mapped && (raw[10].toInt() and 0xFF) == 0xFF && (raw[11].toInt() and 0xFF) == 0xFF) {
                            val v4b0 = raw[12].toInt() and 0xFF
                            val v4b1 = raw[13].toInt() and 0xFF
                            if (isBlockedIpv4(v4b0, v4b1)) return false
                        }
                    }
                }
            }
            true
        } catch (_: Throwable) {
            false
        }
    }

    private fun decodeBitmap(context: Context, src: String): Bitmap? {
        return try {
            val clean = src.trim()
            if (clean.isEmpty()) return null
            if (clean.startsWith("data:image/", ignoreCase = true)) {
                val comma = clean.indexOf(',')
                if (comma < 0) return null
                val b64 = clean.substring(comma + 1)
                if (b64.length > MAX_IMAGE_DOWNLOAD_BYTES * 4 / 3 + 128) return null
                val bytes = Base64.decode(b64, Base64.DEFAULT)
                if (bytes.size > MAX_IMAGE_DOWNLOAD_BYTES) return null
                return decodeSampled(bytes)
            }
            val localPath = normalizeLocalFilePath(context, clean)
            if (localPath != null) {
                return decodeSampledFile(localPath)
            }
            if (clean.startsWith("http://", ignoreCase = true) || clean.startsWith("https://", ignoreCase = true)) {
                if (isAuthGatedOrProxyRequired(clean)) return null
                if (!isSafeRemoteImageUrl(clean)) return null
                var currentUrl = clean
                for (hop in 0..MAX_IMAGE_REDIRECTS) {
                    if (isAuthGatedOrProxyRequired(currentUrl)) return null
                    val conn = (URL(currentUrl).openConnection() as HttpURLConnection).apply {
                        connectTimeout = 7000
                        readTimeout = 9000
                        instanceFollowRedirects = false
                        setRequestProperty("User-Agent", "StarHelm-Mobile")
                    }
                    var nextUrl: String? = null
                    try {
                        val code = conn.responseCode
                        if (code == 301 || code == 302 || code == 303 || code == 307 || code == 308) {
                            if (hop >= MAX_IMAGE_REDIRECTS) return null
                            val location = conn.getHeaderField("Location")?.trim().orEmpty()
                            if (location.isEmpty()) return null
                            val resolved = URL(URL(currentUrl), location)
                            if (!resolved.protocol.equals("https", ignoreCase = true)) return null
                            val candidate = resolved.toString()
                            if (isAuthGatedOrProxyRequired(candidate)) return null
                            if (!isSafeRemoteImageUrl(candidate)) return null
                            nextUrl = candidate
                        } else if (code in 200..299) {
                            return conn.inputStream.use { stream ->
                                val bytes = readStreamBounded(stream, MAX_IMAGE_DOWNLOAD_BYTES) ?: return@use null
                                decodeSampled(bytes)
                            }
                        } else {
                            return null
                        }
                    } finally {
                        try { conn.disconnect() } catch (_: Throwable) {}
                    }
                    currentUrl = nextUrl ?: return null
                }
                return null
            }
            null
        } catch (_: Throwable) {
            null
        }
    }

    private fun decodeSampled(bytes: ByteArray): Bitmap? {
        if (bytes.isEmpty()) return null
        val opts = BitmapFactory.Options().apply { inJustDecodeBounds = true }
        BitmapFactory.decodeByteArray(bytes, 0, bytes.size, opts)
        if (opts.outWidth <= 0 || opts.outHeight <= 0) return null
        var sample = 1
        while (opts.outWidth / sample > 2048 || opts.outHeight / sample > 2048) {
            sample *= 2
        }
        val decOpts = BitmapFactory.Options().apply { inSampleSize = sample }
        return BitmapFactory.decodeByteArray(bytes, 0, bytes.size, decOpts)
    }

    fun launchAppFilePreview(
        context: Context,
        taskId: String,
        target: String,
        title: String,
        kind: String,
    ) {
        val clean = target.trim()
        if (clean.isEmpty()) return
        val effectiveKind = kind.ifBlank { "file" }
        val sb = StringBuilder("starhelm://preview-file?kind=")
            .append(Uri.encode(effectiveKind))
            .append("&target=").append(Uri.encode(clean))
            .append("&title=").append(Uri.encode(title.ifBlank { if (effectiveKind == "image") "图片预览" else "文件预览" }))
        if (taskId.isNotBlank()) {
            sb.append("&taskId=").append(Uri.encode(taskId))
        }
        val i = StarHelmWidgetProvider.mainActivityIntent(context, sb.toString())
        try { context.startActivity(i) } catch (_: Exception) {}
    }

    fun openMediaTarget(
        context: Context,
        taskId: String,
        target: String,
        title: String,
        kind: String,
        imageCache: Map<String, String> = emptyMap(),
        rawTarget: String = "",
    ) {
        val clean = target.trim()
        val originalTarget = rawTarget.trim().ifBlank { clean }
        if (clean.isEmpty() && originalTarget.isEmpty()) return
        val displayTitle = title.ifBlank { if (kind == "image") "图片预览" else "文件预览" }
        if (kind == "image") {
            val localCached = StarHelmWidgetStore.resolveLocalImagePath(context, clean, imageCache)
                ?: StarHelmWidgetStore.resolveLocalImagePath(context, originalTarget, imageCache)
            if (localCached != null) {
                val i = Intent(context, StarHelmWidgetImageViewerActivity::class.java).apply {
                    putExtra(StarHelmWidgetImageViewerActivity.EXTRA_IMAGE_SRC, localCached)
                    putExtra(StarHelmWidgetImageViewerActivity.EXTRA_IMAGE_RAW_TARGET, originalTarget)
                    putExtra(StarHelmWidgetImageViewerActivity.EXTRA_IMAGE_TASK_ID, taskId)
                    putExtra(StarHelmWidgetImageViewerActivity.EXTRA_IMAGE_TITLE, displayTitle)
                    flags = Intent.FLAG_ACTIVITY_NEW_TASK
                }
                try { context.startActivity(i) } catch (_: Exception) {}
                return
            }
            if (isDirectImageSource(context, clean, explicitImageSlot = true)) {
                val i = Intent(context, StarHelmWidgetImageViewerActivity::class.java).apply {
                    putExtra(StarHelmWidgetImageViewerActivity.EXTRA_IMAGE_SRC, clean)
                    putExtra(StarHelmWidgetImageViewerActivity.EXTRA_IMAGE_RAW_TARGET, originalTarget)
                    putExtra(StarHelmWidgetImageViewerActivity.EXTRA_IMAGE_TASK_ID, taskId)
                    putExtra(StarHelmWidgetImageViewerActivity.EXTRA_IMAGE_TITLE, displayTitle)
                    flags = Intent.FLAG_ACTIVITY_NEW_TASK
                }
                try { context.startActivity(i) } catch (_: Exception) {}
                return
            }
            launchAppFilePreview(context, taskId, originalTarget, displayTitle, "image")
            return
        }
        if (kind == "file" &&
            (clean.startsWith("http://", true) || clean.startsWith("https://", true)) &&
            !clean.lowercase().contains("fileidentifier=")
        ) {
            val i = Intent(Intent.ACTION_VIEW, Uri.parse(clean)).apply {
                flags = Intent.FLAG_ACTIVITY_NEW_TASK
            }
            try { context.startActivity(i) } catch (_: Exception) {}
            return
        }
        // Auth-gated/encrypted desktop/DingTalk/Yunxiao media or local file -> launch StarHelm FilePreviewModal directly!
        launchAppFilePreview(context, taskId, originalTarget, displayTitle, kind)
    }

    private fun cleanMarkdownImageTarget(raw: String): String {
        val t = raw.trim().removePrefix("<").removeSuffix(">").trim()
        val titleSplit = TITLE_SPLIT_RE.find(t)
        return titleSplit?.groupValues?.getOrNull(1) ?: t
    }

    private fun unescapeHtmlAttr(raw: String): String {
        return raw.trim()
            .replace("&amp;", "&")
            .replace("&lt;", "<")
            .replace("&gt;", ">")
            .replace("&quot;", "\\"")
            .replace("&#39;", "'")
    }

    private fun findInlineMediaTokens(text: String): List<InlineMediaToken> {
        val found = ArrayList<InlineMediaToken>()
        fun overlapsExisting(range: IntRange): Boolean {
            return found.any { it.range.first <= range.last && range.first <= it.range.last }
        }
        fun addIfClear(range: IntRange, src: String, alt: String) {
            val s = src.trim()
            if (s.isEmpty() || overlapsExisting(range)) return
            found.add(InlineMediaToken(range, s, alt.trim().ifBlank { "图片附件" }))
        }

        // 1. Standard Markdown images: ![alt](url)
        for (m in MD_IMG_RE.findAll(text)) {
            val alt = m.groupValues[1].trim().ifBlank { "图片附件" }
            val src = cleanMarkdownImageTarget(m.groupValues[2])
            addIfClear(m.range, src, alt)
        }

        // 2. HTML <img ... src="..." ...>
        for (m in HTML_IMG_TAG_RE.findAll(text)) {
            val tag = m.value
            val srcM = HTML_IMG_SRC_RE.find(tag) ?: continue
            val rawSrc = srcM.groupValues[1].ifBlank { srcM.groupValues[2].ifBlank { srcM.groupValues[3] } }
            val src = unescapeHtmlAttr(rawSrc)
            val altM = HTML_IMG_ALT_RE.find(tag)
            val alt = altM?.let { it.groupValues[1].ifBlank { it.groupValues[2] } }.orEmpty().ifBlank { "图片" }
            addIfClear(m.range, src, alt)
        }

        // 3. DingTalk [图片消息](mediaId=...) or [xxx.png](mediaId=...)
        for (m in DT_LINK_MEDIA_RE.findAll(text)) {
            val label = m.groupValues[1].trim().ifBlank { "钉钉图片消息" }
            val mediaId = m.groupValues[2].trim()
            if (mediaId.isNotEmpty()) {
                addIfClear(m.range, "dingtalk-media://\$mediaId", label)
            }
        }

        // 4. DingTalk [图片] mediaId: xxx or [图片消息] mediaId=xxx
        for (m in DT_INLINE_MEDIA_RE.findAll(text)) {
            val mediaId = m.groupValues[1].trim()
            if (mediaId.isNotEmpty()) {
                addIfClear(m.range, "dingtalk-media://\$mediaId", "钉钉图片")
            }
        }

        // 5. Obsidian embed ![[img.png]] or ![[folder/img.png|alias]]
        for (m in OBSIDIAN_EMBED_RE.findAll(text)) {
            val target = m.groupValues[1].trim()
            val alias = m.groupValues[2].trim()
            val fileName = target.substringAfterLast('/').substringAfterLast('\\\\').ifBlank { target }
            val label = if (alias.isNotEmpty() && !SIZE_ALIAS_RE.matches(alias)) alias else fileName
            addIfClear(m.range, target, label.ifBlank { "图片附件" })
        }

        // 6. Bare dingtalk-media://...
        for (m in BARE_DT_MEDIA_RE.findAll(text)) {
            addIfClear(m.range, m.value.trim(), "钉钉图片")
        }

        found.sortBy { it.range.first }
        return found
    }

    private fun renderSegmentsInto(
        context: Context,
        container: LinearLayout,
        text: String,
        taskId: String,
        baseTextSizeSp: Float,
        textColor: Int,
        imageCache: Map<String, String>,
        strikeAll: Boolean = false,
    ) {
        val tokens = findInlineMediaTokens(text)
        if (tokens.isEmpty()) {
            val sp = parseInlineSpans(context, text, taskId, imageCache)
            if (strikeAll && sp.isNotEmpty()) {
                sp.setSpan(StrikethroughSpan(), 0, sp.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
            }
            container.addView(makeStyledTextView(context, sp, baseTextSizeSp, textColor))
            return
        }
        var cursor = 0
        for (tok in tokens) {
            if (tok.range.first > cursor) {
                val before = text.substring(cursor, tok.range.first).trim()
                if (before.isNotEmpty()) {
                    val sp = parseInlineSpans(context, before, taskId, imageCache)
                    if (strikeAll && sp.isNotEmpty()) {
                        sp.setSpan(StrikethroughSpan(), 0, sp.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                    }
                    container.addView(makeStyledTextView(context, sp, baseTextSizeSp, textColor))
                }
            }
            container.addView(buildInlineImageCard(context, taskId, tok.src, tok.alt, imageCache, tok.src))
            cursor = tok.range.last + 1
        }
        if (cursor < text.length) {
            val after = text.substring(cursor).trim()
            if (after.isNotEmpty()) {
                val sp = parseInlineSpans(context, after, taskId, imageCache)
                if (strikeAll && sp.isNotEmpty()) {
                    sp.setSpan(StrikethroughSpan(), 0, sp.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                }
                container.addView(makeStyledTextView(context, sp, baseTextSizeSp, textColor))
            }
        }
    }

    fun renderInto(
        context: Context,
        container: LinearLayout,
        markdown: String,
        taskId: String = "",
        baseTextSizeSp: Float = 14f,
        imageCache: Map<String, String> = emptyMap(),
    ) {
        val raw = markdown.replace("\\r\\n", "\\n").replace("\\r", "\\n").trim()
        if (raw.isEmpty()) return
        val lines = raw.split("\\n")
        var i = 0
        while (i < lines.size) {
            val line = lines[i]
            val trimmed = line.trim()

            if (trimmed.isEmpty() || DT_META_LINE_RE.matches(trimmed)) {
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
            if (HR_RE.matches(trimmed)) {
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

            // 3. Two-line DingTalk [图片消息] + next line (mediaId=...)
            if ((trimmed == "[图片消息]" || trimmed == "[图片]") && i + 1 < lines.size && lines[i + 1].trim().startsWith("(mediaId=")) {
                val m2 = MEDIA_ID_RE.find(lines[i + 1])
                val mediaId = m2?.groupValues?.getOrNull(1).orEmpty()
                if (mediaId.isNotEmpty()) {
                    val dtTarget = "dingtalk-media://\$mediaId"
                    container.addView(buildInlineImageCard(context, taskId, dtTarget, "钉钉图片消息", imageCache, dtTarget))
                    val restAfter = lines[i + 1].replaceFirst(MEDIA_ID_PREFIX_RE, "").trim()
                    if (restAfter.isNotEmpty()) {
                        renderSegmentsInto(context, container, restAfter, taskId, baseTextSizeSp, Color.parseColor("#D8E0EE"), imageCache)
                    }
                    i += 2
                    continue
                }
            }

            // 4. Headings # / ## / ### / ####
            val headMatch = HEADING_RE.find(trimmed)
            if (headMatch != null) {
                val level = headMatch.groupValues[1].length
                val content = headMatch.groupValues[2]
                val sp = when (level) {
                    1 -> baseTextSizeSp + 3f
                    2 -> baseTextSizeSp + 2f
                    else -> baseTextSizeSp + 1f
                }
                val tv = makeStyledTextView(context, parseInlineSpans(context, content, taskId, imageCache), sp, Color.parseColor("#F8FAFC")).apply {
                    typeface = Typeface.DEFAULT_BOLD
                    setPadding(0, dp(context, 7), 0, dp(context, 3))
                }
                container.addView(tv)
                i++
                continue
            }

            // 5. Blockquote > ... (supports embedded images inside blockquotes)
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
                val hasMedia = qLines.any { findInlineMediaTokens(it).isNotEmpty() }
                if (hasMedia) {
                    val qCol = LinearLayout(context).apply {
                        orientation = LinearLayout.VERTICAL
                        layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
                    }
                    for (ql in qLines) {
                        if (ql.isNotEmpty()) {
                            renderSegmentsInto(context, qCol, ql, taskId, baseTextSizeSp - 0.5f, Color.parseColor("#CBD5E1"), imageCache)
                        }
                    }
                    qRow.addView(qCol)
                } else {
                    qRow.addView(makeStyledTextView(context, parseInlineSpans(context, qLines.joinToString("\\n"), taskId, imageCache), baseTextSizeSp - 0.5f, Color.parseColor("#CBD5E1")))
                }
                container.addView(qRow)
                continue
            }

            // 6. Checklist - [ ] / - [x] (supports embedded images inside checklist items)
            val chkMatch = CHECKLIST_RE.find(trimmed)
            if (chkMatch != null) {
                val done = chkMatch.groupValues[1].equals("x", ignoreCase = true)
                val bodyTxt = chkMatch.groupValues[2]
                val itemColor = if (done) Color.parseColor("#8C95A8") else Color.parseColor("#D8E0EE")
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
                if (findInlineMediaTokens(bodyTxt).isNotEmpty()) {
                    val col = LinearLayout(context).apply {
                        orientation = LinearLayout.VERTICAL
                        layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
                    }
                    renderSegmentsInto(context, col, bodyTxt, taskId, baseTextSizeSp, itemColor, imageCache, strikeAll = done)
                    row.addView(col)
                } else {
                    val sp = parseInlineSpans(context, bodyTxt, taskId, imageCache)
                    if (done) sp.setSpan(StrikethroughSpan(), 0, sp.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                    row.addView(makeStyledTextView(context, sp, baseTextSizeSp, itemColor))
                }
                container.addView(row)
                i++
                continue
            }

            // 7. Bullet / Numbered list (supports embedded images inside list items)
            val bulletMatch = BULLET_RE.find(trimmed)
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
                if (findInlineMediaTokens(bodyTxt).isNotEmpty()) {
                    val col = LinearLayout(context).apply {
                        orientation = LinearLayout.VERTICAL
                        layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
                    }
                    renderSegmentsInto(context, col, bodyTxt, taskId, baseTextSizeSp, Color.parseColor("#D8E0EE"), imageCache)
                    row.addView(col)
                } else {
                    row.addView(makeStyledTextView(context, parseInlineSpans(context, bodyTxt, taskId, imageCache), baseTextSizeSp, Color.parseColor("#D8E0EE")))
                }
                container.addView(row)
                i++
                continue
            }

            // 8. Markdown Table (| a | b |)
            if (trimmed.startsWith("|") && trimmed.endsWith("|")) {
                val tableRows = ArrayList<List<String>>()
                while (i < lines.size && lines[i].trim().startsWith("|") && lines[i].trim().endsWith("|")) {
                    val rLine = lines[i].trim()
                    if (!TABLE_SEP_RE.matches(rLine)) {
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
                                text = parseInlineSpans(context, cellTxt, taskId, imageCache)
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

            // 9. Regular paragraph (supports multiple inline images, HTML <img>, DingTalk media & Obsidian embeds)
            renderSegmentsInto(context, container, trimmed, taskId, baseTextSizeSp, Color.parseColor("#D8E0EE"), imageCache)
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

    private fun buildCompactImageFallbackRow(context: Context, subtitle: String): LinearLayout {
        val row = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(dp(context, 10), dp(context, 10), dp(context, 10), dp(context, 10))
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            )
        }
        row.addView(TextView(context).apply {
            text = "🖼"
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 15f)
            setPadding(0, 0, dp(context, 8), 0)
        })
        row.addView(TextView(context).apply {
            text = subtitle.ifBlank { "图片待加载" }
            setTextColor(Color.parseColor("#94A3B8"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        })
        return row
    }

    fun buildInlineImageCard(
        context: Context,
        taskId: String,
        src: String,
        alt: String,
        imageCache: Map<String, String> = emptyMap(),
        rawTarget: String = "",
    ): View {
        val cleanSrc = src.trim()
        val fallbackTarget = rawTarget.trim().ifBlank { cleanSrc }
        val label = alt.ifBlank { "图片" }
        val localPath = StarHelmWidgetStore.resolveLocalImagePath(context, cleanSrc, imageCache)
            ?: StarHelmWidgetStore.resolveLocalImagePath(context, fallbackTarget, imageCache)
        val cachedOrSrc = localPath ?: imageCache[cleanSrc]?.trim()?.ifBlank { null } ?: cleanSrc
        val canLoadDirectly = localPath != null || isDirectImageSource(context, cachedOrSrc, explicitImageSlot = true)

        val box = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            background = roundBg(context, Color.parseColor("#0D111A"), 12, Color.parseColor("#24FFFFFF"), 1)
            clipToOutline = true
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { topMargin = dp(context, 6); bottomMargin = dp(context, 6) }
            setOnClickListener {
                openMediaTarget(context, taskId, cachedOrSrc, label, "image", imageCache, fallbackTarget)
            }
        }
        if (canLoadDirectly) {
            val iv = ImageView(context).apply {
                adjustViewBounds = true
                scaleType = ImageView.ScaleType.FIT_CENTER
                maxHeight = dp(context, 360)
                layoutParams = LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
                )
            }
            val fallbackRow = buildCompactImageFallbackRow(context, "图片待加载").apply {
                visibility = View.GONE
            }
            var viewDetached = false
            iv.addOnAttachStateChangeListener(object : View.OnAttachStateChangeListener {
                override fun onViewAttachedToWindow(v: View) { viewDetached = false }
                override fun onViewDetachedFromWindow(v: View) { viewDetached = true }
            })
            box.addView(iv)
            box.addView(fallbackRow)
            loadBitmapAsync(context, cachedOrSrc) { bmp ->
                val hostActivity = context as? android.app.Activity
                if (hostActivity != null && (hostActivity.isFinishing || hostActivity.isDestroyed)) return@loadBitmapAsync
                if (viewDetached || (!iv.isAttachedToWindow && box.windowToken != null)) return@loadBitmapAsync
                if (bmp != null) {
                    iv.setImageBitmap(bmp)
                    iv.visibility = View.VISIBLE
                    fallbackRow.visibility = View.GONE
                } else {
                    iv.visibility = View.GONE
                    fallbackRow.visibility = View.VISIBLE
                    box.setOnClickListener {
                        launchAppFilePreview(context, taskId, fallbackTarget, label, "image")
                    }
                }
            }
        } else {
            box.addView(buildCompactImageFallbackRow(context, "图片待加载"))
            box.setOnClickListener {
                openMediaTarget(context, taskId, fallbackTarget, label, "image", imageCache, fallbackTarget)
            }
        }
        return box
    }

    private fun normalizeTruncatedInlineSpans(input: String): String {
        if (!input.endsWith("…")) return input
        var out = input
        // Only close dangling backtick when total backtick count is odd AND string was truncated with …
        if (out.count { it == '\`' } % 2 == 1) {
            val lastTick = out.lastIndexOf('\`')
            val ellIdx = out.length - 1
            if (lastTick >= 0 && lastTick + 1 < ellIdx) {
                out = out.substring(0, ellIdx) + "\`…"
            }
        }
        // Only close dangling ** when total ** count is odd AND string was truncated with …
        val boldCount = DOUBLE_STAR_RE.findAll(out).count()
        if (boldCount % 2 == 1) {
            val lastBold = out.lastIndexOf("**")
            val ellIdx = out.length - 1
            if (lastBold >= 0 && lastBold + 2 < ellIdx) {
                out = out.substring(0, ellIdx) + "**…"
            }
        }
        return out
    }

    private fun applyColorIfUnset(sb: SpannableStringBuilder, start: Int, end: Int, color: Int) {
        if (start >= end) return
        val existing = sb.getSpans(start, end, ForegroundColorSpan::class.java)
            .map { sb.getSpanStart(it) to sb.getSpanEnd(it) }
            .filter { it.first < it.second }
            .sortedBy { it.first }
        var cursor = start
        for ((s, e) in existing) {
            val segEnd = s.coerceAtMost(end)
            if (cursor < segEnd) {
                sb.setSpan(ForegroundColorSpan(color), cursor, segEnd, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
            }
            if (e > cursor) cursor = e
        }
        if (cursor < end) {
            sb.setSpan(ForegroundColorSpan(color), cursor, end, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
        }
    }

    private val inlineTokenRegex = Regex(
        "(\\\\[([^\\\\]]+)\\\\]\\\\(([^)]+)\\\\))|" +
            "(\\\\*\\\\*((?:\`[^\`]+\`|(?!\\\\*\\\\*).)+?)\\\\*\\\\*)|" +
            "(__((?:\`[^\`]+\`|(?!__).)+?)__)|" +
            "(\`([^\`]+)\`)|" +
            "(~~((?:\`[^\`]+\`|(?!~~).)+?)~~)|" +
            "(\\\\*((?:\`[^\`]+\`|[^\\\\s*])(?:(?:\`[^\`]+\`|[^*])*?(?:\`[^\`]+\`|[^\\\\s*]))?)\\\\*)|" +
            "(https?://[^\\\\s)\\\\]>]+)"
    )

    private fun appendInlineSpans(
        sb: SpannableStringBuilder,
        context: Context,
        input: String,
        taskId: String,
        imageCache: Map<String, String>,
        depth: Int,
    ) {
        var last = 0
        for (m in inlineTokenRegex.findAll(input)) {
            if (m.range.first > last) {
                sb.append(input.substring(last, m.range.first).replace("**", ""))
            }
            val start = sb.length
            when {
                m.groups[1] != null -> {
                    // [label](url)
                    val label = m.groupValues[2]
                    val url = m.groupValues[3].trim()
                    if (depth < 4) {
                        appendInlineSpans(sb, context, label, taskId, imageCache, depth + 1)
                    } else {
                        sb.append(label)
                    }
                    val isImg = StarHelmWidgetStore.resolveLocalImagePath(context, url, imageCache) != null || isDirectImageSource(context, url)
                    sb.setSpan(object : ClickableSpan() {
                        override fun onClick(widget: View) {
                            openMediaTarget(context, taskId, url, label, if (isImg) "image" else "file", imageCache)
                        }
                        override fun updateDrawState(ds: TextPaint) {
                            ds.color = Color.parseColor("#60A5FA")
                            ds.isUnderlineText = true
                        }
                    }, start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                }
                m.groups[4] != null -> {
                    val inner = m.groupValues[5]
                    if (depth < 4) {
                        appendInlineSpans(sb, context, inner, taskId, imageCache, depth + 1)
                    } else {
                        sb.append(inner)
                    }
                    sb.setSpan(StyleSpan(Typeface.BOLD), start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                    applyColorIfUnset(sb, start, sb.length, Color.parseColor("#F8FAFC"))
                }
                m.groups[6] != null -> {
                    val inner = m.groupValues[7]
                    if (depth < 4) {
                        appendInlineSpans(sb, context, inner, taskId, imageCache, depth + 1)
                    } else {
                        sb.append(inner)
                    }
                    sb.setSpan(StyleSpan(Typeface.BOLD), start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                    applyColorIfUnset(sb, start, sb.length, Color.parseColor("#F8FAFC"))
                }
                m.groups[8] != null -> {
                    sb.append(" ").append(m.groupValues[9]).append(" ")
                    sb.setSpan(TypefaceSpan("monospace"), start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                    sb.setSpan(BackgroundColorSpan(Color.parseColor("#253047")), start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                    sb.setSpan(ForegroundColorSpan(Color.parseColor("#93C5FD")), start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                }
                m.groups[10] != null -> {
                    val inner = m.groupValues[11]
                    if (depth < 4) {
                        appendInlineSpans(sb, context, inner, taskId, imageCache, depth + 1)
                    } else {
                        sb.append(inner)
                    }
                    sb.setSpan(StrikethroughSpan(), start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                    applyColorIfUnset(sb, start, sb.length, Color.parseColor("#8C95A8"))
                }
                m.groups[12] != null -> {
                    val inner = m.groupValues[13]
                    if (depth < 4) {
                        appendInlineSpans(sb, context, inner, taskId, imageCache, depth + 1)
                    } else {
                        sb.append(inner)
                    }
                    sb.setSpan(StyleSpan(Typeface.ITALIC), start, sb.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                }
                m.groups[14] != null -> {
                    val url = m.groupValues[14]
                    sb.append(url)
                    val isImg = StarHelmWidgetStore.resolveLocalImagePath(context, url, imageCache) != null || isDirectImageSource(context, url)
                    sb.setSpan(object : ClickableSpan() {
                        override fun onClick(widget: View) {
                            openMediaTarget(context, taskId, url, url, if (isImg) "image" else "file", imageCache)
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
        if (last < input.length) {
            sb.append(input.substring(last).replace("**", ""))
        }
    }

    /**
     * Parses inline Markdown spans cleanly with zero raw token leakage:
     * **bold**, __bold__, *italic*, \`code\`, ~~strike~~, [label](url), and bare https:// URLs.
     * Supports nested inline \`code\` inside bold / italic / strikethrough spans.
     */
    fun parseInlineSpans(
        context: Context,
        input: String,
        taskId: String = "",
        imageCache: Map<String, String> = emptyMap(),
    ): SpannableStringBuilder {
        val normalized = normalizeTruncatedInlineSpans(input)
        val sb = SpannableStringBuilder()
        appendInlineSpans(sb, context, normalized, taskId, imageCache, 0)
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
        const val EXTRA_IMAGE_RAW_TARGET = "image_raw_target"
        const val EXTRA_IMAGE_TASK_ID = "image_task_id"
    }

    private lateinit var imageCanvas: ZoomRotateImageView
    private lateinit var zoomPctTv: TextView
    private lateinit var loader: ProgressBar
    private lateinit var errorBox: LinearLayout
    private lateinit var bottomWrap: FrameLayout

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
        val rawSrc = intent?.getStringExtra(EXTRA_IMAGE_SRC).orEmpty().trim()
        val rawTarget = intent?.getStringExtra(EXTRA_IMAGE_RAW_TARGET).orEmpty().trim().ifBlank { rawSrc }
        val taskId = intent?.getStringExtra(EXTRA_IMAGE_TASK_ID).orEmpty().trim()
        val title = intent?.getStringExtra(EXTRA_IMAGE_TITLE).orEmpty().ifBlank { "图片预览" }
        if (rawSrc.isBlank() && rawTarget.isBlank()) {
            finish()
            return
        }
        val imageCache = StarHelmWidgetStore.loadImageCache(this)
        val resolvedSrc = StarHelmWidgetStore.resolveLocalImagePath(this, rawSrc, imageCache)
            ?: StarHelmWidgetStore.resolveLocalImagePath(this, rawTarget, imageCache)
            ?: rawSrc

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

        // Clean error fallback view with "在星舵中打开" button
        errorBox = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER
            visibility = View.GONE
            background = roundBg(Color.parseColor("#E6141B29"), 18, Color.parseColor("#2A4C8DFF"), 1)
            setPadding(dp(24), dp(22), dp(24), dp(20))
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT, FrameLayout.LayoutParams.WRAP_CONTENT, Gravity.CENTER
            ).apply {
                leftMargin = dp(28)
                rightMargin = dp(28)
            }
        }
        errorBox.addView(TextView(this).apply {
            text = "🖼"
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 34f)
            gravity = Gravity.CENTER
            setPadding(0, 0, 0, dp(8))
        })
        errorBox.addView(TextView(this).apply {
            text = "当前无法在小组件内直接加载该图片"
            setTextColor(Color.parseColor("#F1F5F9"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 15f)
            typeface = Typeface.DEFAULT_BOLD
            gravity = Gravity.CENTER
        })
        errorBox.addView(TextView(this).apply {
            text = "图片可能需要登录态、代理访问或链接已过期"
            setTextColor(Color.parseColor("#94A3B8"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
            gravity = Gravity.CENTER
            setPadding(0, dp(6), 0, dp(16))
        })
        val errBtnRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER
        }
        errBtnRow.addView(TextView(this).apply {
            text = "在星舵中打开"
            setTextColor(Color.WHITE)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 14f)
            typeface = Typeface.DEFAULT_BOLD
            gravity = Gravity.CENTER
            background = roundBg(Color.parseColor("#2563EB"), 12)
            setPadding(dp(18), dp(10), dp(18), dp(10))
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { rightMargin = dp(10) }
            setOnClickListener {
                StarHelmMarkdownRenderer.launchAppFilePreview(
                    this@StarHelmWidgetImageViewerActivity,
                    taskId,
                    rawTarget,
                    title,
                    "image"
                )
                finish()
            }
        })
        errBtnRow.addView(TextView(this).apply {
            text = "关闭"
            setTextColor(Color.parseColor("#CBD5E1"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 14f)
            typeface = Typeface.DEFAULT_BOLD
            gravity = Gravity.CENTER
            background = roundBg(Color.parseColor("#1E293B"), 12, Color.parseColor("#28FFFFFF"), 1)
            setPadding(dp(16), dp(10), dp(16), dp(10))
            setOnClickListener { finish() }
        })
        errorBox.addView(errBtnRow)
        root.addView(errorBox)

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
        bottomWrap = FrameLayout(this).apply {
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

        StarHelmMarkdownRenderer.loadBitmapAsync(this, resolvedSrc) { bmp ->
            if (isFinishing || isDestroyed) return@loadBitmapAsync
            loader.visibility = View.GONE
            if (bmp != null) {
                imageCanvas.visibility = View.VISIBLE
                bottomWrap.visibility = View.VISIBLE
                errorBox.visibility = View.GONE
                imageCanvas.setLoadedBitmap(bmp)
            } else {
                imageCanvas.visibility = View.GONE
                bottomWrap.visibility = View.GONE
                errorBox.visibility = View.VISIBLE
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
import android.text.TextUtils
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
    private var onlinePeers: List<WidgetPeerItem> = emptyList()
    private var selectedPeerIdx: Int = 0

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
    private lateinit var counterTv: TextView
    private lateinit var undoBar: LinearLayout
    private lateinit var undoMsgTv: TextView
    private lateinit var doneBtn: TextView
    private lateinit var openFullBtn: TextView
    private lateinit var confettiOverlay: StarHelmConfettiOverlayView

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

        val glass = StarHelmWidgetGlass.applyGlassWindow(
            this,
            blurRadiusDp = 24,
            dimAmount = 0.28f,
            lightTheme = false,
        )

        val dm = resources.displayMetrics
        // Generous fixed height gives task description and inline images breathing room without layout jitter
        val fixedCardH = (dm.heightPixels * 0.76f).toInt().coerceIn(dp(480), dm.heightPixels - dp(84))

        val scrim = FrameLayout(this).apply {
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

        cardContainer = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = StarHelmWidgetGlass.buildGlassCardBackground(
                this@StarHelmWidgetTaskDetailActivity,
                glass.blurActive,
                isLight = false,
                cornerRadiusDp = 26,
            )
            setPadding(dp(20), dp(10), dp(20), dp(14))
            elevation = dp(24).toFloat()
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

        // Subtle centered top grab handle for native frosted sheet materiality
        val handlePill = View(this).apply {
            background = roundBg(Color.parseColor("#38FFFFFF"), 3)
            layoutParams = LinearLayout.LayoutParams(dp(36), dp(4)).apply {
                gravity = Gravity.CENTER_HORIZONTAL
                bottomMargin = dp(10)
            }
        }
        cardContainer.addView(handlePill)

        // Single Clean Top Bar: Status + Priority Pills | Counter + Circular Close
        val topRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, dp(8))
        }
        val badgeScroll = HorizontalScrollView(this).apply {
            isHorizontalScrollBarEnabled = false
            isHorizontalFadingEdgeEnabled = true
            setFadingEdgeLength(dp(20))
            clipToPadding = false
            setPadding(0, 0, dp(10), 0)
            overScrollMode = View.OVER_SCROLL_NEVER
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        }
        badgeStrip = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        badgeScroll.addView(badgeStrip)
        counterTv = TextView(this).apply {
            setTextColor(Color.parseColor("#8A96B0"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            typeface = Typeface.DEFAULT_BOLD
            setPadding(dp(6), 0, dp(10), 0)
        }
        val closeTv = TextView(this).apply {
            text = "✕"
            setTextColor(Color.parseColor("#CBD5E1"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13.5f)
            gravity = Gravity.CENTER
            background = roundBg(Color.parseColor("#16FFFFFF"), 15, Color.parseColor("#24FFFFFF"), 1)
            layoutParams = LinearLayout.LayoutParams(dp(30), dp(30))
            setOnClickListener { finish() }
        }
        topRow.addView(badgeScroll)
        topRow.addView(counterTv)
        topRow.addView(closeTv)
        cardContainer.addView(topRow)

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
            setPadding(0, dp(2), 0, dp(12))
        }
        bodyScroll.addView(bodyContent)
        contentStage.addView(bodyScroll)
        cardContainer.addView(contentStage)

        // Inline Completion Undo Snackbar
        undoBar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            background = roundBg(Color.parseColor("#E6131A2E"), 14, Color.parseColor("#55818CF8"), 1)
            setPadding(dp(14), dp(9), dp(14), dp(9))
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
        cardContainer.addView(undoBar)

        // Subtle Hairline Divider above Pinned Bottom Action Dock
        cardContainer.addView(View(this).apply {
            setBackgroundColor(Color.parseColor("#14FFFFFF"))
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, dp(1)
            ).apply {
                topMargin = dp(6)
                bottomMargin = dp(10)
            }
        })

        // Clean Symmetrical Bottom Action Bar: [✓ 完成] [主程序详情 ↗]
        val btnRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        doneBtn = TextView(this).apply {
            text = "✓ 完成"
            setTextColor(Color.WHITE)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 14.5f)
            typeface = Typeface.DEFAULT_BOLD
            gravity = Gravity.CENTER
            background = GradientDrawable(
                GradientDrawable.Orientation.TOP_BOTTOM,
                intArrayOf(Color.parseColor("#D910B981"), Color.parseColor("#D9059669"))
            ).apply {
                shape = GradientDrawable.RECTANGLE
                cornerRadius = dp(15).toFloat()
                setStroke(dp(1), Color.parseColor("#40FFFFFF"))
            }
            elevation = dp(4).toFloat()
            setPadding(dp(14), dp(12), dp(14), dp(12))
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1.05f).apply {
                rightMargin = dp(10)
            }
            setOnClickListener { completeCurrentTask() }
        }
        openFullBtn = TextView(this).apply {
            text = "主程序详情 ↗"
            setTextColor(Color.parseColor("#E2E8F0"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 14f)
            typeface = Typeface.DEFAULT_BOLD
            gravity = Gravity.CENTER
            background = roundBg(Color.parseColor("#18FFFFFF"), 15, Color.parseColor("#28FFFFFF"), 1)
            setPadding(dp(14), dp(12), dp(14), dp(12))
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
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
        bindCurrentTask()
    }

    override fun onDestroy() {
        velocityTracker?.recycle()
        velocityTracker = null
        undoHideRunnable?.let { mainHandler.removeCallbacks(it) }
        val pendingSync = syncDelayRunnable
        if (pendingSync != null) {
            mainHandler.removeCallbacks(pendingSync)
            syncDelayRunnable = null
            StarHelmWidgetSyncScheduler.triggerImmediate(applicationContext, "widget_detail_close_flush", force = true)
        }
        if (::confettiOverlay.isInitialized) confettiOverlay.clearAnimations()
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

        StarHelmCelebrationFx.playSuccessFeedback(this, doneBtn)
        if (::confettiOverlay.isInitialized) {
            val (cx, cy) = StarHelmCelebrationFx.viewCenterInOverlay(doneBtn, confettiOverlay)
            confettiOverlay.burst(cx, cy, showCheckRipple = true)
        }
        doneBtn.animate().cancel()
        doneBtn.scaleX = 0.92f
        doneBtn.scaleY = 0.92f
        doneBtn.animate()
            .scaleX(1.04f)
            .scaleY(1.04f)
            .setDuration(110L)
            .setInterpolator(DecelerateInterpolator(2f))
            .withEndAction {
                doneBtn.animate()
                    .scaleX(1f)
                    .scaleY(1f)
                    .setDuration(130L)
                    .setInterpolator(DecelerateInterpolator(1.8f))
                    .start()
            }
            .start()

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
            syncDelayRunnable = null
            StarHelmWidgetSyncScheduler.triggerImmediate(applicationContext, "widget_detail_complete", force = true)
        }
        syncDelayRunnable = syncRun
        mainHandler.postDelayed(syncRun, 4200L)

        if (emptyAfter) {
            bodyContent.removeAllViews()
            badgeStrip.removeAllViews()
            counterTv.text = ""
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

    private fun executeDispatch(
        stationId: String,
        stationName: String,
        targetHostId: String = "",
        targetHostName: String = "",
    ) {
        val item = taskList.getOrNull(currentIdx) ?: return
        StarHelmWidgetStore.dispatchTaskOffline(this, item.id, stationId, targetHostId)
        taskList[currentIdx] = item.copy(
            status = "queued",
            stationId = stationId.ifBlank { item.stationId },
            targetHostName = targetHostName.ifBlank { item.targetHostName },
        )
        showStationPicker = false
        StarHelmWidgetStore.updateAllWidgetTypes(this)
        StarHelmWidgetSyncScheduler.triggerImmediate(applicationContext, "widget_detail_dispatch", force = true)
        val msg = when {
            targetHostName.isNotBlank() && stationName.isNotBlank() -> "已派给 \$targetHostName · \$stationName"
            targetHostName.isNotBlank() -> "已派给 \$targetHostName"
            stationName.isNotBlank() -> "已派给 \$stationName"
            else -> "已排队派发给 AI"
        }
        Toast.makeText(this, msg, Toast.LENGTH_SHORT).show()
        bindCurrentTask()
    }

    private fun hairlinePx(): Int =
        (0.5f * resources.displayMetrics.density).toInt().coerceAtLeast(1)

    private fun makeBadge(text: String, txtColor: Int, bgColor: Int, strokeColor: Int = 0): TextView = TextView(this).apply {
        this.text = text
        setTextColor(txtColor)
        setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
        typeface = Typeface.DEFAULT_BOLD
        background = roundBg(bgColor, 10, 0, 0)
        setPadding(dp(10), dp(4), dp(10), dp(4))
        isSingleLine = true
        layoutParams = LinearLayout.LayoutParams(
            LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
        ).apply { rightMargin = dp(8) }
    }

    private fun makeToolbarChip(label: String, txtColor: Int, bgColor: Int, strokeColor: Int = 0, onClick: () -> Unit): TextView = TextView(this).apply {
        text = label
        setTextColor(txtColor)
        setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
        typeface = Typeface.DEFAULT_BOLD
        background = roundBg(bgColor, 9, 0, 0)
        setPadding(dp(10), dp(6), dp(10), dp(6))
        isSingleLine = true
        layoutParams = LinearLayout.LayoutParams(
            LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
        ).apply { rightMargin = dp(6) }
        setOnClickListener { onClick() }
    }

    private fun makeStationGlassPill(
        label: String,
        isActive: Boolean,
        showReadyDot: Boolean,
        onClick: () -> Unit,
    ): LinearLayout = LinearLayout(this).apply {
        orientation = LinearLayout.HORIZONTAL
        gravity = Gravity.CENTER_VERTICAL
        background = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = dp(10).toFloat()
            setColor(if (isActive) Color.parseColor("#306366F1") else Color.parseColor("#12FFFFFF"))
            if (isActive) setStroke(hairlinePx(), Color.parseColor("#52818CF8"))
        }
        setPadding(dp(10), dp(6), dp(11), dp(6))
        layoutParams = LinearLayout.LayoutParams(
            LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
        ).apply { rightMargin = dp(7) }
        if (showReadyDot) {
            addView(View(this@StarHelmWidgetTaskDetailActivity).apply {
                background = roundBg(Color.parseColor("#34D399"), 3)
                layoutParams = LinearLayout.LayoutParams(dp(5), dp(5)).apply {
                    rightMargin = dp(6)
                }
            })
        }
        addView(TextView(this@StarHelmWidgetTaskDetailActivity).apply {
            text = label
            setTextColor(if (isActive) Color.WHITE else Color.parseColor("#CBD5E1"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            typeface = Typeface.DEFAULT_BOLD
            isSingleLine = true
        })
        setOnClickListener { onClick() }
    }

    private fun makeEqualActionTile(label: String, txtColor: Int, bgColor: Int, strokeColor: Int, addRightGap: Boolean, onClick: () -> Unit): TextView = TextView(this).apply {
        text = label
        setTextColor(txtColor)
        setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
        typeface = Typeface.DEFAULT_BOLD
        gravity = Gravity.CENTER
        background = GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = dp(12).toFloat()
            setColor(bgColor)
            if (strokeColor != 0) setStroke(hairlinePx(), strokeColor)
        }
        setPadding(dp(8), dp(9), dp(8), dp(9))
        isSingleLine = true
        layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply {
            if (addRightGap) rightMargin = dp(8)
        }
        setOnClickListener { onClick() }
    }

    private fun makeHairlineDivider(vPadDp: Int = 0): View = View(this).apply {
        setBackgroundColor(Color.parseColor("#0DFFFFFF"))
        layoutParams = LinearLayout.LayoutParams(
            LinearLayout.LayoutParams.MATCH_PARENT, hairlinePx()
        ).apply {
            if (vPadDp > 0) {
                topMargin = dp(vPadDp)
                bottomMargin = dp(vPadDp)
            }
        }
    }

    private fun makeMetaRow(label: String, value: String, valColor: Int = Color.parseColor("#E8EEF8")): LinearLayout {
        val row = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, dp(6), 0, dp(6))
        }
        val lbl = TextView(this).apply {
            text = label
            setTextColor(Color.parseColor("#8A96B0"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
            layoutParams = LinearLayout.LayoutParams(dp(70), LinearLayout.LayoutParams.WRAP_CONTENT)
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

        // 1. Minimal Single-Row Header: Status + Clickable Priority only (source lives cleanly in Meta Card)
        badgeStrip.removeAllViews()
        val stLabel: String
        val stColor: Int
        val stBg: Int
        val stStroke: Int
        when (item.status) {
            "running" -> {
                stLabel = "● 执行中"; stColor = Color.parseColor("#60A5FA"); stBg = Color.parseColor("#243B82F6"); stStroke = Color.parseColor("#4460A5FA")
            }
            "review" -> {
                stLabel = "● 待验收"; stColor = Color.parseColor("#34D399"); stBg = Color.parseColor("#2210B981"); stStroke = Color.parseColor("#4434D399")
            }
            "queued" -> {
                stLabel = "● 排队中"; stColor = Color.parseColor("#A5B4FC"); stBg = Color.parseColor("#226366F1"); stStroke = Color.parseColor("#44818CF8")
            }
            "needs_me" -> {
                stLabel = "● 待拍板"; stColor = Color.parseColor("#FBBF24"); stBg = Color.parseColor("#26F59E0B"); stStroke = Color.parseColor("#55FBBF24")
            }
            "paused" -> {
                stLabel = "● 已暂停"; stColor = Color.parseColor("#94A3B8"); stBg = Color.parseColor("#1AFFFFFF"); stStroke = Color.parseColor("#24FFFFFF")
            }
            "failed" -> {
                stLabel = "● 失败"; stColor = Color.parseColor("#F87171"); stBg = Color.parseColor("#28EF4444"); stStroke = Color.parseColor("#55F87171")
            }
            "shelved" -> {
                stLabel = "● 已搁置"; stColor = Color.parseColor("#94A3B8"); stBg = Color.parseColor("#1AFFFFFF"); stStroke = Color.parseColor("#24FFFFFF")
            }
            else -> {
                stLabel = "● 待派发"; stColor = Color.parseColor("#93C5FD"); stBg = Color.parseColor("#203B82F6"); stStroke = Color.parseColor("#3D60A5FA")
            }
        }
        badgeStrip.addView(makeBadge(stLabel, stColor, stBg, stStroke))

        val prioTxt = when {
            item.priority >= 5 -> "紧急 ▾"
            item.priority >= 4 -> "高优 ▾"
            item.priority >= 3 -> "中优 ▾"
            item.priority >= 1 -> "低优 ▾"
            else -> "优先级 ▾"
        }
        val pCol = when {
            item.priority >= 5 -> Color.parseColor("#FCA5A5")
            item.priority >= 4 -> Color.parseColor("#FDBA74")
            item.priority >= 3 -> Color.parseColor("#FCD34D")
            item.priority >= 1 -> Color.parseColor("#93C5FD")
            else -> Color.parseColor("#94A3B8")
        }
        val pBg = when {
            item.priority >= 5 -> Color.parseColor("#2AEF4444")
            item.priority >= 4 -> Color.parseColor("#2AF97316")
            item.priority >= 3 -> Color.parseColor("#26F59E0B")
            item.priority >= 1 -> Color.parseColor("#223B82F6")
            else -> Color.parseColor("#14FFFFFF")
        }
        val pStroke = when {
            item.priority >= 5 -> Color.parseColor("#44F87171")
            item.priority >= 4 -> Color.parseColor("#44FB923C")
            item.priority >= 3 -> Color.parseColor("#44FBBF24")
            item.priority >= 1 -> Color.parseColor("#4460A5FA")
            else -> Color.parseColor("#20FFFFFF")
        }
        var prioCardRef: LinearLayout? = null
        val prioBadge = makeBadge(prioTxt, pCol, pBg, pStroke).apply {
            setOnClickListener {
                showPriorityEditor = !showPriorityEditor
                prioCardRef?.visibility = if (showPriorityEditor) View.VISIBLE else View.GONE
            }
        }
        badgeStrip.addView(prioBadge)

        if (item.ownerHostName.isNotBlank()) {
            badgeStrip.addView(
                makeBadge(
                    "🖥 \${item.ownerHostName.take(18)}",
                    Color.parseColor("#E0E7FF"),
                    Color.parseColor("#16FFFFFF"),
                    Color.parseColor("#28FFFFFF"),
                )
            )
        }
        if (item.targetHostName.isNotBlank() && !item.targetHostName.equals(item.ownerHostName, ignoreCase = true)) {
            badgeStrip.addView(
                makeBadge(
                    "⏰ → \${item.targetHostName.take(18)}",
                    Color.parseColor("#C7D2FE"),
                    Color.parseColor("#246366F1"),
                    Color.parseColor("#4A818CF8"),
                )
            )
        }

        val multi = taskList.size > 1
        counterTv.text = if (multi) "\${currentIdx + 1} / \${taskList.size}" else ""

        bodyContent.removeAllViews()
        bodyScroll.scrollTo(0, 0)

        // Inline Priority Editor Strip (toggled in place without re-rendering Markdown/images)
        val prioCard = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            background = roundBg(Color.parseColor("#14FFFFFF"), 14, Color.parseColor("#32818CF8"), 1)
            setPadding(dp(8), dp(8), dp(8), dp(8))
            visibility = if (showPriorityEditor) View.VISIBLE else View.GONE
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { bottomMargin = dp(10) }
        }
        listOf(0 to "无", 1 to "低", 3 to "中", 4 to "高", 5 to "紧急").forEach { (pVal, lbl) ->
            val active = item.priority == pVal
            val col = when (pVal) {
                5 -> Color.parseColor("#F87171")
                4 -> Color.parseColor("#FB923C")
                3 -> Color.parseColor("#FBBF24")
                1 -> Color.parseColor("#818CF8")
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
                    9
                )
                setPadding(dp(6), dp(7), dp(6), dp(7))
                layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply {
                    if (pVal != 5) rightMargin = dp(5)
                }
                setOnClickListener {
                    showPriorityEditor = false
                    applyInlineEdit(priority = pVal, toastMsg = "优先级已设为\$lbl")
                }
            })
        }
        prioCardRef = prioCard
        bodyContent.addView(prioCard)

        // 2. Hero Multi-line Task Title (Primary Visual Anchor)
        bodyContent.addView(TextView(this).apply {
            text = if (item.pinned) "★ \${item.title}" else item.title
            setTextColor(Color.parseColor("#F8FAFC"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 20f)
            typeface = Typeface.DEFAULT_BOLD
            setLineSpacing(dp(4).toFloat(), 1f)
            setPadding(0, dp(2), 0, dp(12))
        })

        // 3. Symmetrical Full-Width Quick Action Bar (Cleanly BELOW Title, Visually Distinct from Header)
        val readyStations = StarHelmWidgetStore.loadStations(this).filter { it.ready }
        onlinePeers = StarHelmWidgetStore.loadPeers(this).filter { it.online }.sortedBy { it.activeRuns }
        if (selectedPeerIdx >= onlinePeers.size) selectedPeerIdx = 0
        val needsDispatchPicker = readyStations.size > 1 || onlinePeers.size > 1
        val showShelve = item.status != "shelved"
        val quickBar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { bottomMargin = dp(12) }
        }
        quickBar.addView(
            makeEqualActionTile(
                if (item.pinned) "★ 已置顶" else "★ 置顶",
                if (item.pinned) Color.parseColor("#FDE68A") else Color.parseColor("#CBD5E1"),
                if (item.pinned) Color.parseColor("#28F59E0B") else Color.parseColor("#12FFFFFF"),
                if (item.pinned) Color.parseColor("#58FBBF24") else Color.parseColor("#1EFFFFFF"),
                true
            ) {
                val nextPinned = StarHelmWidgetStore.togglePinTaskOffline(this, item.id)
                taskList[currentIdx] = item.copy(pinned = nextPinned)
                StarHelmWidgetStore.updateAllWidgetTypes(this)
                StarHelmWidgetSyncScheduler.triggerImmediate(applicationContext, "widget_detail_pin", force = true)
                Toast.makeText(this, if (nextPinned) "已置顶" else "已取消置顶", Toast.LENGTH_SHORT).show()
                bindCurrentTask()
            }
        )
        if (showShelve) {
            quickBar.addView(
                makeEqualActionTile(
                    "搁置",
                    Color.parseColor("#CBD5E1"),
                    Color.parseColor("#12FFFFFF"),
                    Color.parseColor("#1EFFFFFF"),
                    true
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
        var stationPickerRef: LinearLayout? = null
        quickBar.addView(
            makeEqualActionTile(
                "⚡ 派给 AI",
                Color.parseColor("#C7D2FE"),
                Color.parseColor("#286366F1"),
                Color.parseColor("#55818CF8"),
                false
            ) {
                if (needsDispatchPicker) {
                    showStationPicker = !showStationPicker
                    stationPickerRef?.visibility = if (showStationPicker) View.VISIBLE else View.GONE
                } else {
                    val st = readyStations.firstOrNull()
                    val peer = onlinePeers.firstOrNull()
                    executeDispatch(
                        st?.id.orEmpty(),
                        st?.name.orEmpty(),
                        peer?.hostId.orEmpty(),
                        peer?.hostName.orEmpty(),
                    )
                }
            }
        )
        bodyContent.addView(quickBar)

        // Multi-host / multi-station inline dispatch picker directly below quick action bar (toggled in place)
        if (needsDispatchPicker) {
            val pickBox = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
                background = roundBg(Color.parseColor("#14FFFFFF"), 14, Color.parseColor("#2E818CF8"), 1)
                setPadding(dp(12), dp(10), dp(12), dp(10))
                visibility = if (showStationPicker) View.VISIBLE else View.GONE
                layoutParams = LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
                ).apply { bottomMargin = dp(10) }
            }
            if (onlinePeers.size > 1) {
                val hostRow = LinearLayout(this).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    layoutParams = LinearLayout.LayoutParams(
                        LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
                    ).apply { bottomMargin = dp(8) }
                }
                hostRow.addView(TextView(this).apply {
                    text = "选电脑"
                    setTextColor(Color.parseColor("#8A96B0"))
                    setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
                    setPadding(0, 0, dp(10), 0)
                })
                val hostNameTv = TextView(this).apply {
                    val curPeer = onlinePeers.getOrNull(selectedPeerIdx)
                    text = curPeer?.hostName?.take(28) ?: "默认"
                    setTextColor(Color.parseColor("#E0E7FF"))
                    setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
                    typeface = Typeface.DEFAULT_BOLD
                    isSingleLine = true
                    ellipsize = TextUtils.TruncateAt.END
                    layoutParams = LinearLayout.LayoutParams(
                        0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f
                    )
                }
                val hostPill = LinearLayout(this).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    background = roundBg(Color.parseColor("#1F6366F1"), 10, Color.parseColor("#45818CF8"), 1)
                    setPadding(dp(10), dp(6), dp(10), dp(6))
                    layoutParams = LinearLayout.LayoutParams(
                        0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f
                    )
                    addView(View(this@StarHelmWidgetTaskDetailActivity).apply {
                        background = roundBg(Color.parseColor("#34D399"), 3)
                        layoutParams = LinearLayout.LayoutParams(dp(6), dp(6)).apply {
                            rightMargin = dp(7)
                        }
                    })
                    addView(hostNameTv)
                    addView(TextView(this@StarHelmWidgetTaskDetailActivity).apply {
                        text = "▾"
                        setTextColor(Color.parseColor("#A5B4FC"))
                        setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
                        setPadding(dp(6), 0, 0, 0)
                    })
                    setOnClickListener {
                        selectedPeerIdx = (selectedPeerIdx + 1) % onlinePeers.size
                        val nextPeer = onlinePeers.getOrNull(selectedPeerIdx)
                        hostNameTv.text = nextPeer?.hostName?.take(28) ?: "默认"
                    }
                }
                hostRow.addView(hostPill)
                pickBox.addView(hostRow)
            }
            val pickRow = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            pickRow.addView(TextView(this).apply {
                text = if (readyStations.size > 1) "选工位" else "派发"
                setTextColor(Color.parseColor("#8A96B0"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
                setPadding(0, 0, dp(10), 0)
            })
            val hs = HorizontalScrollView(this).apply {
                isHorizontalScrollBarEnabled = false
                isHorizontalFadingEdgeEnabled = true
                setFadingEdgeLength(dp(24))
                clipToPadding = false
                setPadding(0, 0, dp(16), 0)
                overScrollMode = View.OVER_SCROLL_NEVER
                layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
            }
            val inner = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            if (readyStations.isNotEmpty()) {
                for (st in readyStations) {
                    val isSelectedStation = item.stationId.isNotBlank() && item.stationId.equals(st.id, ignoreCase = true)
                    inner.addView(makeStationGlassPill(st.name, isSelectedStation, showReadyDot = true) {
                        val peer = onlinePeers.getOrNull(selectedPeerIdx)
                        executeDispatch(st.id, st.name, peer?.hostId.orEmpty(), peer?.hostName.orEmpty())
                    })
                }
            } else {
                inner.addView(makeStationGlassPill("⚡ 立即派发", isActive = true, showReadyDot = false) {
                    val peer = onlinePeers.getOrNull(selectedPeerIdx)
                    executeDispatch("", "", peer?.hostId.orEmpty(), peer?.hostName.orEmpty())
                })
            }
            hs.addView(inner)
            pickRow.addView(hs)
            pickBox.addView(pickRow)
            stationPickerRef = pickBox
            bodyContent.addView(pickBox)
        }

        // 4. Structured Metadata Card (Translucent Frosted Glass + Whisper Hairlines + Indigo Tints)
        val metaCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = StarHelmWidgetGlass.buildGlassSurface(
                this@StarHelmWidgetTaskDetailActivity,
                cornerRadiusDp = 16,
                isLight = false,
                indigoTinted = false,
            )
            setPadding(dp(14), dp(3), dp(14), dp(3))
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
        var schedScrollRef: HorizontalScrollView? = null
        val schedToggleTv = TextView(this).apply {
            text = if (showScheduleEditor) "收起 ▴" else "改期 ▾"
            setTextColor(Color.parseColor("#C7D2FE"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
            typeface = Typeface.DEFAULT_BOLD
            background = roundBg(Color.parseColor("#226366F1"), 8, Color.parseColor("#45818CF8"), 1)
            setPadding(dp(9), dp(4), dp(9), dp(4))
        }
        val dueRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, dp(7), 0, dp(7))
            setOnClickListener {
                showScheduleEditor = !showScheduleEditor
                schedScrollRef?.visibility = if (showScheduleEditor) View.VISIBLE else View.GONE
                schedToggleTv.text = if (showScheduleEditor) "收起 ▴" else "改期 ▾"
            }
        }
        dueRow.addView(TextView(this).apply {
            text = if (item.spanLabel.isNotBlank()) "排期范围" else "截止时间"
            setTextColor(Color.parseColor("#8A96B0"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
            layoutParams = LinearLayout.LayoutParams(dp(70), LinearLayout.LayoutParams.WRAP_CONTENT)
        })
        dueRow.addView(TextView(this).apply {
            text = dueDisplay + overdueTag
            setTextColor(if (item.overdue) Color.parseColor("#FCA5A5") else Color.parseColor("#A5B4FC"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13.5f)
            typeface = Typeface.DEFAULT_BOLD
            layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
        })
        dueRow.addView(schedToggleTv)
        metaCard.addView(dueRow)

        // Inline Quick-Reschedule Bar inside metaCard (toggled in place without tearing down Markdown/images)
        run {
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
                isHorizontalFadingEdgeEnabled = true
                setFadingEdgeLength(dp(20))
                clipToPadding = false
                setPadding(0, dp(5), dp(12), dp(6))
                overScrollMode = View.OVER_SCROLL_NEVER
                visibility = if (showScheduleEditor) View.VISIBLE else View.GONE
            }
            val schedInner = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }
            schedInner.addView(makeToolbarChip("今天", Color.parseColor("#C7D2FE"), Color.parseColor("#246366F1"), Color.parseColor("#40818CF8")) {
                showScheduleEditor = false
                applyInlineEdit(due = withClock(todayYmd), toastMsg = "已改到今天")
            })
            schedInner.addView(makeToolbarChip("明天", Color.parseColor("#C7D2FE"), Color.parseColor("#246366F1"), Color.parseColor("#40818CF8")) {
                showScheduleEditor = false
                applyInlineEdit(due = withClock(tomYmd), toastMsg = "已改到明天")
            })
            schedInner.addView(makeToolbarChip("下周", Color.parseColor("#C7D2FE"), Color.parseColor("#246366F1"), Color.parseColor("#40818CF8")) {
                showScheduleEditor = false
                applyInlineEdit(due = withClock(nextWeekYmd), toastMsg = "已改到下周")
            })
            schedInner.addView(makeToolbarChip("设开始日", Color.parseColor("#E0E7FF"), Color.parseColor("#18FFFFFF"), Color.parseColor("#24FFFFFF")) {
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
            schedInner.addView(makeToolbarChip("选截止日", Color.parseColor("#E2E8F0"), Color.parseColor("#14FFFFFF"), Color.parseColor("#22FFFFFF")) {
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
            schedInner.addView(makeToolbarChip("清除", Color.parseColor("#FCA5A5"), Color.parseColor("#24EF4444"), Color.parseColor("#44F87171")) {
                showScheduleEditor = false
                applyInlineEdit(startAt = "", due = "", toastMsg = "已清除排期")
            })
            schedScroll.addView(schedInner)
            schedScrollRef = schedScroll
            metaCard.addView(schedScroll)
        }

        val srcParts = listOf(item.sourceLabel, item.sourceStatus, item.sourceAssignee).filter { it.isNotBlank() }
        if (srcParts.isNotEmpty()) {
            metaCard.addView(makeHairlineDivider())
            metaCard.addView(makeMetaRow("来源信息", srcParts.joinToString(" · ")))
        }
        val devParts = listOf(item.repoName, item.stationId, item.model).filter { it.isNotBlank() }
        if (devParts.isNotEmpty()) {
            metaCard.addView(makeHairlineDivider())
            metaCard.addView(makeMetaRow("工程/工位", devParts.joinToString(" · ")))
        }
        val extraParts = ArrayList<String>()
        if (item.splitCount > 0) extraParts.add("已拆 \${item.splitCount} 项子单")
        if (item.releaseStage.isNotBlank()) extraParts.add("发布：\${item.releaseStage}")
        if (item.checkpointTitle.isNotBlank()) extraParts.add("待拍板：\${item.checkpointTitle}")
        if (extraParts.isNotEmpty()) {
            metaCard.addView(makeHairlineDivider())
            metaCard.addView(makeMetaRow("进度状态", extraParts.joinToString(" · "), Color.parseColor("#FBBF24")))
        }
        if (item.tags.isNotEmpty()) {
            metaCard.addView(makeHairlineDivider())
            val tagRow = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding(0, dp(6), 0, dp(6))
            }
            tagRow.addView(TextView(this).apply {
                text = "标签"
                setTextColor(Color.parseColor("#8A96B0"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
                layoutParams = LinearLayout.LayoutParams(dp(70), LinearLayout.LayoutParams.WRAP_CONTENT)
            })
            val tagScroll = HorizontalScrollView(this).apply {
                isHorizontalScrollBarEnabled = false
                isHorizontalFadingEdgeEnabled = true
                setFadingEdgeLength(dp(18))
                clipToPadding = false
                setPadding(0, 0, dp(10), 0)
                overScrollMode = View.OVER_SCROLL_NEVER
                layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
            }
            val tagInner = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }
            for (tg in item.tags) {
                tagInner.addView(TextView(this).apply {
                    text = "#\$tg"
                    setTextColor(Color.parseColor("#C7D2FE"))
                    setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
                    typeface = Typeface.DEFAULT_BOLD
                    background = roundBg(Color.parseColor("#226366F1"), 8, Color.parseColor("#40818CF8"), 1)
                    setPadding(dp(8), dp(3), dp(8), dp(3))
                    isSingleLine = true
                    layoutParams = LinearLayout.LayoutParams(
                        LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT
                    ).apply { rightMargin = dp(6) }
                })
            }
            tagScroll.addView(tagInner)
            tagRow.addView(tagScroll)
            metaCard.addView(tagRow)
        }
        if (item.updatedLabel.isNotBlank()) {
            metaCard.addView(makeHairlineDivider())
            metaCard.addView(makeMetaRow("更新时间", item.updatedLabel, Color.parseColor("#94A3B8")))
        }
        bodyContent.addView(metaCard)

        // 5. AI Progress Summary — Full Native Markdown Rendering (ZERO raw ** or ###!)
        val imageCache = StarHelmWidgetStore.loadImageCache(this)
        if (item.latestSummary.isNotBlank()) {
            val aiCard = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
                background = StarHelmWidgetGlass.buildGlassSurface(
                    this@StarHelmWidgetTaskDetailActivity,
                    cornerRadiusDp = 16,
                    isLight = false,
                    indigoTinted = true,
                )
                setPadding(dp(14), dp(11), dp(14), dp(12))
                layoutParams = LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
                ).apply { bottomMargin = dp(10) }
            }
            aiCard.addView(TextView(this).apply {
                text = "✦ AI 进展摘要"
                setTextColor(Color.parseColor("#A5B4FC"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
                typeface = Typeface.DEFAULT_BOLD
                setPadding(0, 0, 0, dp(7))
            })
            aiCard.addView(makeHairlineDivider().apply {
                (layoutParams as LinearLayout.LayoutParams).bottomMargin = dp(8)
            })
            StarHelmMarkdownRenderer.renderInto(this, aiCard, item.latestSummary, item.id, 14f, imageCache)
            bodyContent.addView(aiCard)
        }

        // 6. Full Task Description — Full Native Markdown Rendering + Inline Images & Clickable Links
        if (item.description.isNotBlank()) {
            val descCard = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
                background = StarHelmWidgetGlass.buildGlassSurface(
                    this@StarHelmWidgetTaskDetailActivity,
                    cornerRadiusDp = 16,
                    isLight = false,
                    indigoTinted = false,
                )
                setPadding(dp(14), dp(11), dp(14), dp(12))
                layoutParams = LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
                ).apply { bottomMargin = dp(10) }
            }
            descCard.addView(TextView(this).apply {
                text = "任务描述"
                setTextColor(Color.parseColor("#8A96B0"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
                typeface = Typeface.DEFAULT_BOLD
                setPadding(0, 0, 0, dp(7))
            })
            descCard.addView(makeHairlineDivider().apply {
                (layoutParams as LinearLayout.LayoutParams).bottomMargin = dp(8)
            })
            StarHelmMarkdownRenderer.renderInto(this, descCard, item.description, item.id, 14f, imageCache)
            bodyContent.addView(descCard)
        }

        // 7. Attachments & Images Shelf (Images -> Interactive Lightbox; Files -> Direct Preview!)
        if (item.attachments.isNotEmpty()) {
            val attCard = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
                background = StarHelmWidgetGlass.buildGlassSurface(
                    this@StarHelmWidgetTaskDetailActivity,
                    cornerRadiusDp = 16,
                    isLight = false,
                    indigoTinted = false,
                )
                setPadding(dp(14), dp(11), dp(14), dp(12))
            }
            attCard.addView(TextView(this).apply {
                text = "附件与图片 (\${item.attachments.size})"
                setTextColor(Color.parseColor("#8A96B0"))
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
                typeface = Typeface.DEFAULT_BOLD
                setPadding(0, 0, 0, dp(7))
            })
            attCard.addView(makeHairlineDivider().apply {
                (layoutParams as LinearLayout.LayoutParams).bottomMargin = dp(8)
            })
            for (att in item.attachments) {
                val isImg = att.kind == "image" || att.mimeType.startsWith("image/", true)
                if (isImg) {
                    val rawImgTarget = att.target.ifBlank { att.previewUrl }
                    val effectiveSrc = StarHelmWidgetStore.resolveLocalImagePath(this, att.previewUrl, imageCache)
                        ?: StarHelmWidgetStore.resolveLocalImagePath(this, att.target, imageCache)
                        ?: imageCache[att.previewUrl]?.trim()?.ifBlank { null }
                        ?: imageCache[att.target]?.trim()?.ifBlank { null }
                        ?: att.previewUrl.ifBlank { att.target }
                    attCard.addView(
                        StarHelmMarkdownRenderer.buildInlineImageCard(
                            this,
                            item.id,
                            effectiveSrc,
                            att.name.ifBlank { "图片附件" },
                            imageCache,
                            rawImgTarget,
                        )
                    )
                } else {
                    val fRow = LinearLayout(this).apply {
                        orientation = LinearLayout.HORIZONTAL
                        gravity = Gravity.CENTER_VERTICAL
                        background = roundBg(Color.parseColor("#14FFFFFF"), 12, Color.parseColor("#1EFFFFFF"), 1)
                        setPadding(dp(10), dp(9), dp(10), dp(9))
                        layoutParams = LinearLayout.LayoutParams(
                            LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT
                        ).apply { bottomMargin = dp(6) }
                        setOnClickListener {
                            StarHelmMarkdownRenderer.openMediaTarget(
                                this@StarHelmWidgetTaskDetailActivity,
                                item.id,
                                att.target,
                                att.name,
                                "file",
                                imageCache,
                            )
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
                        setTextColor(Color.parseColor("#A5B4FC"))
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

// ---------------------------------------------------------------------------
// 4. StarHelmWidgetCelebration.kt — Shared 60/120fps Confetti Physics, Crisp
//    Dual-Pulse Haptic Feedback & Zero-Flicker Transparent Home-Screen Overlay
// ---------------------------------------------------------------------------
const WIDGET_CELEBRATION_FX_KT = `package dev.starhelm.mobile.widget

import android.app.Activity
import android.content.Context
import android.content.Intent
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.graphics.Path
import android.graphics.drawable.ColorDrawable
import android.media.AudioAttributes
import android.media.AudioFormat
import android.media.AudioManager
import android.media.AudioTrack
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import android.os.VibrationAttributes
import android.os.VibrationEffect
import android.os.Vibrator
import android.os.VibratorManager
import android.view.HapticFeedbackConstants
import android.view.MotionEvent
import android.view.View
import android.view.WindowManager
import android.widget.FrameLayout
import kotlin.math.PI
import kotlin.math.abs
import kotlin.math.cos
import kotlin.math.exp
import kotlin.math.pow
import kotlin.math.sin
import kotlin.random.Random

/**
 * Shared haptic, crystalline chime audio & coordinate helpers for task completion celebrations
 * across all Android Home Screen widgets and translucent floating overlay activities.
 */
object StarHelmCelebrationFx {

    private const val CHIME_SAMPLE_RATE = 44100
    @Volatile
    private var cachedChimePcm: ShortArray? = null

    fun vibrateSuccess(context: Context) {
        playSuccessFeedback(context, null)
    }

    fun playSuccessFeedback(context: Context, anchorView: View? = null) {
        triggerHaptic(context, anchorView)
        playSuccessChime(context)
    }

    private fun triggerHaptic(context: Context, anchorView: View?) {
        try {
            if (anchorView != null) {
                val flag = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                    HapticFeedbackConstants.CONFIRM
                } else {
                    HapticFeedbackConstants.VIRTUAL_KEY
                }
                @Suppress("DEPRECATION")
                anchorView.performHapticFeedback(flag, HapticFeedbackConstants.FLAG_IGNORE_GLOBAL_SETTING)
            }
        } catch (_: Throwable) {
        }
        try {
            val vibrator: Vibrator? = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                val vm = context.getSystemService(Context.VIBRATOR_MANAGER_SERVICE) as? VibratorManager
                vm?.defaultVibrator
            } else {
                @Suppress("DEPRECATION")
                context.getSystemService(Context.VIBRATOR_SERVICE) as? Vibrator
            }
            if (vibrator == null || !vibrator.hasVibrator()) return

            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                val timings = longArrayOf(0L, 26L, 54L, 46L)
                val effect = if (vibrator.hasAmplitudeControl()) {
                    VibrationEffect.createWaveform(timings, intArrayOf(0, 220, 0, 255), -1)
                } else {
                    VibrationEffect.createWaveform(timings, -1)
                }
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                    val attrs = VibrationAttributes.Builder()
                        .setUsage(VibrationAttributes.USAGE_NOTIFICATION)
                        .build()
                    vibrator.vibrate(effect, attrs)
                } else {
                    @Suppress("DEPRECATION")
                    val audioAttrs = AudioAttributes.Builder()
                        .setUsage(AudioAttributes.USAGE_ASSISTANCE_SONIFICATION)
                        .setContentType(AudioAttributes.CONTENT_TYPE_SONIFICATION)
                        .build()
                    @Suppress("DEPRECATION")
                    vibrator.vibrate(effect, audioAttrs)
                }
            } else {
                @Suppress("DEPRECATION")
                vibrator.vibrate(45L)
            }
        } catch (_: Throwable) {
            // Gracefully ignore missing vibrator hardware or OEM restrictions
        }
    }

    private fun buildChimePcm(): ShortArray {
        cachedChimePcm?.let { return it }
        // Crisp 2-note ascending crystalline completion chime (C6 1046.5Hz -> E6 1318.5Hz, 260ms)
        val totalMs = 260
        val count = (CHIME_SAMPLE_RATE * totalMs) / 1000
        val pcm = ShortArray(count)
        val note2Start = (CHIME_SAMPLE_RATE * 85) / 1000
        val twoPi = 2.0 * PI
        for (i in 0 until count) {
            var sample = 0.0
            // Note 1: C6 (1046.5Hz) + soft 2nd harmonic
            val t1 = i.toDouble() / CHIME_SAMPLE_RATE
            val env1 = (1.0 - exp(-t1 / 0.004)) * exp(-t1 / 0.065)
            sample += env1 * (0.78 * sin(twoPi * 1046.5 * t1) + 0.22 * sin(twoPi * 2093.0 * t1))
            // Note 2: E6 (1318.5Hz) + gentle shimmer overtone
            if (i >= note2Start) {
                val t2 = (i - note2Start).toDouble() / CHIME_SAMPLE_RATE
                val env2 = (1.0 - exp(-t2 / 0.004)) * exp(-t2 / 0.085)
                sample += env2 * (0.82 * sin(twoPi * 1318.5 * t2) + 0.18 * sin(twoPi * 2637.0 * t2))
            }
            val scaled = (sample * 18500.0).toInt().coerceIn(-32767, 32767)
            pcm[i] = scaled.toShort()
        }
        cachedChimePcm = pcm
        return pcm
    }

    private fun playSuccessChime(context: Context) {
        try {
            val am = context.getSystemService(Context.AUDIO_SERVICE) as? AudioManager ?: return
            if (am.ringerMode != AudioManager.RINGER_MODE_NORMAL) return
            val pcm = buildChimePcm()
            Thread({
                var track: AudioTrack? = null
                try {
                    val bufBytes = pcm.size * 2
                    val attrs = AudioAttributes.Builder()
                        .setUsage(AudioAttributes.USAGE_NOTIFICATION)
                        .setContentType(AudioAttributes.CONTENT_TYPE_SONIFICATION)
                        .build()
                    val fmt = AudioFormat.Builder()
                        .setEncoding(AudioFormat.ENCODING_PCM_16BIT)
                        .setSampleRate(CHIME_SAMPLE_RATE)
                        .setChannelMask(AudioFormat.CHANNEL_OUT_MONO)
                        .build()
                    track = AudioTrack(attrs, fmt, bufBytes, AudioTrack.MODE_STATIC, AudioManager.AUDIO_SESSION_ID_GENERATE)
                    track.write(pcm, 0, pcm.size)
                    track.play()
                    Thread.sleep(320L)
                } catch (_: Throwable) {
                } finally {
                    try { track?.stop() } catch (_: Throwable) {}
                    try { track?.release() } catch (_: Throwable) {}
                }
            }, "starhelm-chime").apply { isDaemon = true }.start()
        } catch (_: Throwable) {
        }
    }

    fun viewCenterInOverlay(target: View, overlay: View): Pair<Float, Float> {
        val targetLoc = IntArray(2)
        val overlayLoc = IntArray(2)
        target.getLocationInWindow(targetLoc)
        overlay.getLocationInWindow(overlayLoc)
        val cx = (targetLoc[0] - overlayLoc[0]) + target.width * 0.5f
        val cy = (targetLoc[1] - overlayLoc[1]) + target.height * 0.5f
        return Pair(cx, cy)
    }
}

/**
 * Hardware-friendly 60/120Hz confetti & emerald check-ripple canvas aligned 1:1 with
 * StarHelm Desktop's celebration physics (ui/app.js).
 * - Never intercepts touches or steals focus.
 * - Supports overlapping multi-bursts without interrupting in-flight particles.
 */
class StarHelmConfettiOverlayView(context: Context) : View(context) {

    companion object {
        private const val KIND_RIBBON = 0
        private const val KIND_DOT = 1
        private const val KIND_STAR = 2
        private const val PARTICLES_PER_BURST = 56
        private const val MAX_PARTICLES = 180
        private val PALETTE = intArrayOf(
            0xFF34D399.toInt(),
            0xFF60A5FA.toInt(),
            0xFFFBBF24.toInt(),
            0xFFF472B6.toInt(),
            0xFFA78BFA.toInt(),
            0xFFF8FAFC.toInt(),
            0xFF2DD4BF.toInt()
        )
    }

    private class Particle(
        var x: Float,
        var y: Float,
        var vx: Float,
        var vy: Float,
        val size: Float,
        val ratio: Float,
        val color: Int,
        var rot: Float,
        val vrot: Float,
        var tilt: Float,
        val vtilt: Float,
        val drag: Float,
        val grav: Float,
        var life: Float,
        val maxLife: Float,
        val kind: Int
    )

    private class CheckRipple(
        val x: Float,
        val y: Float,
        var life: Float = 0f,
        val ringMaxLife: Float = 0.38f,
        val badgeMaxLife: Float = 0.52f
    )

    private val density = resources.displayMetrics.density.coerceAtLeast(1f)
    private val rng = Random(SystemClock.uptimeMillis())
    private val particles = ArrayList<Particle>(128)
    private val ripples = ArrayList<CheckRipple>(6)
    private val finishCallbacks = ArrayList<() -> Unit>(4)

    private val fillPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply { style = Paint.Style.FILL }
    private val ringPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply { style = Paint.Style.STROKE }
    private val checkPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.STROKE
        strokeCap = Paint.Cap.ROUND
        strokeJoin = Paint.Join.ROUND
        color = Color.WHITE
    }
    private val starPath = Path()
    private val checkPath = Path()

    private var running = false
    private var lastFrameMs = 0L

    init {
        isClickable = false
        isFocusable = false
        isFocusableInTouchMode = false
        importantForAccessibility = IMPORTANT_FOR_ACCESSIBILITY_NO
        elevation = 64f * density
        outlineProvider = null
        setWillNotDraw(false)
    }

    override fun onTouchEvent(event: MotionEvent?): Boolean = false

    fun burst(
        originX: Float,
        originY: Float,
        showCheckRipple: Boolean = true,
        onAllFinished: (() -> Unit)? = null
    ) {
        if (onAllFinished != null) {
            finishCallbacks.add(onAllFinished)
        }
        if (showCheckRipple) {
            ripples.add(CheckRipple(originX, originY))
            if (ripples.size > 6) ripples.removeAt(0)
        }

        val overflow = (particles.size + PARTICLES_PER_BURST) - MAX_PARTICLES
        if (overflow > 0) {
            particles.subList(0, overflow.coerceAtMost(particles.size)).clear()
        }

        val twoPi = (2.0 * PI).toFloat()
        for (i in 0 until PARTICLES_PER_BURST) {
            val spread = (PI * 1.45) * (rng.nextDouble() - 0.5) - (PI / 2.0)
            val speed = (220f + rng.nextFloat() * 350f) * density
            val kind = when {
                i % 5 == 0 -> KIND_STAR
                i % 3 == 0 -> KIND_DOT
                else -> KIND_RIBBON
            }
            val size = if (kind == KIND_DOT) {
                (3.0f + rng.nextFloat() * 2.5f) * density
            } else {
                (5.5f + rng.nextFloat() * 4.5f) * density
            }
            particles.add(
                Particle(
                    x = originX + (rng.nextFloat() - 0.5f) * 34f * density,
                    y = originY + (rng.nextFloat() - 0.5f) * 16f * density,
                    vx = (cos(spread) * speed).toFloat(),
                    vy = (sin(spread) * speed).toFloat() - (50f + rng.nextFloat() * 115f) * density,
                    size = size,
                    ratio = 0.45f + rng.nextFloat() * 0.4f,
                    color = PALETTE[i % PALETTE.size],
                    rot = rng.nextFloat() * 360f,
                    vrot = (rng.nextFloat() - 0.5f) * 630f,
                    tilt = rng.nextFloat() * twoPi,
                    vtilt = 5f + rng.nextFloat() * 7f,
                    drag = 0.982f + rng.nextFloat() * 0.01f,
                    grav = (580f + rng.nextFloat() * 240f) * density,
                    life = 0f,
                    maxLife = 1.05f + rng.nextFloat() * 0.35f,
                    kind = kind
                )
            )
        }

        if (!running) {
            running = true
            lastFrameMs = SystemClock.uptimeMillis()
            postInvalidateOnAnimation()
        }
    }

    fun clearAnimations() {
        running = false
        particles.clear()
        ripples.clear()
        finishCallbacks.clear()
    }

    override fun onDetachedFromWindow() {
        clearAnimations()
        super.onDetachedFromWindow()
    }

    override fun onDraw(canvas: Canvas) {
        if (!running && particles.isEmpty() && ripples.isEmpty()) return

        val now = SystemClock.uptimeMillis()
        val dt = ((now - lastFrameMs) / 1000f).coerceIn(0.004f, 0.04f)
        lastFrameMs = now

        // 1. Emerald expanding glow ring & elastic checkmark badge
        for (i in ripples.size - 1 downTo 0) {
            val r = ripples[i]
            r.life += dt
            if (r.life >= r.badgeMaxLife && r.life >= r.ringMaxLife) {
                ripples.removeAt(i)
                continue
            }

            if (r.life < r.ringMaxLife) {
                val rp = (r.life / r.ringMaxLife).coerceIn(0f, 1f)
                val inv = 1f - rp
                val ease = 1f - inv * inv * inv
                val radius = (10f + 32f * ease) * density

                fillPaint.color = 0xFF34D399.toInt()
                fillPaint.alpha = (inv * inv * 52f).toInt().coerceIn(0, 255)
                canvas.drawCircle(r.x, r.y, radius * 0.85f, fillPaint)

                ringPaint.color = 0xFF34D399.toInt()
                ringPaint.alpha = (inv * 235f).toInt().coerceIn(0, 255)
                ringPaint.strokeWidth = (3.2f * (1f - rp * 0.65f)) * density
                canvas.drawCircle(r.x, r.y, radius, ringPaint)
            }

            if (r.life < r.badgeMaxLife) {
                val scale = when {
                    r.life < 0.16f -> {
                        val t = (r.life / 0.16f).coerceIn(0f, 1f)
                        val easeOut = 1f - (1f - t) * (1f - t)
                        0.40f + (1.15f - 0.40f) * easeOut
                    }
                    r.life < 0.28f -> {
                        val t = ((r.life - 0.16f) / 0.12f).coerceIn(0f, 1f)
                        1.15f + (1.00f - 1.15f) * t
                    }
                    else -> {
                        val t = ((r.life - 0.28f) / (r.badgeMaxLife - 0.28f)).coerceIn(0f, 1f)
                        1.00f - 0.08f * t
                    }
                }
                val alpha = when {
                    r.life < 0.08f -> (r.life / 0.08f).coerceIn(0f, 1f)
                    r.life < 0.34f -> 1f
                    else -> (1f - (r.life - 0.34f) / (r.badgeMaxLife - 0.34f)).coerceIn(0f, 1f)
                }
                val alphaInt = (alpha * 255f).toInt().coerceIn(0, 255)
                val badgeR = 13f * density

                canvas.save()
                canvas.translate(r.x, r.y)
                canvas.scale(scale, scale)

                fillPaint.color = 0xFF10B981.toInt()
                fillPaint.alpha = alphaInt
                canvas.drawCircle(0f, 0f, badgeR, fillPaint)

                ringPaint.color = 0xFF6EE7B7.toInt()
                ringPaint.alpha = (alphaInt * 0.85f).toInt().coerceIn(0, 255)
                ringPaint.strokeWidth = 1.4f * density
                canvas.drawCircle(0f, 0f, badgeR, ringPaint)

                checkPath.reset()
                checkPath.moveTo(-5.0f * density, 0.3f * density)
                checkPath.lineTo(-1.3f * density, 4.1f * density)
                checkPath.lineTo(5.6f * density, -3.7f * density)
                checkPaint.color = Color.WHITE
                checkPaint.alpha = alphaInt
                checkPaint.strokeWidth = 2.4f * density
                canvas.drawPath(checkPath, checkPaint)

                canvas.restore()
            }
        }

        // 2. Confetti particles (4-point stars, dots & 3D tumbling ribbons)
        val dt60 = (dt * 60f).toDouble()
        for (i in particles.size - 1 downTo 0) {
            val p = particles[i]
            p.life += dt
            if (p.life >= p.maxLife) {
                particles.removeAt(i)
                continue
            }

            val dragFactor = p.drag.toDouble().pow(dt60).toFloat()
            p.vx *= dragFactor
            p.vy = p.vy * dragFactor + p.grav * dt
            p.x += p.vx * dt + sin(p.tilt) * 26f * density * dt
            p.y += p.vy * dt
            p.rot += p.vrot * dt
            p.tilt += p.vtilt * dt

            val prog = (p.life / p.maxLife).coerceIn(0f, 1f)
            val alpha = when {
                prog < 0.12f -> prog / 0.12f
                prog <= 0.55f -> 1f
                else -> {
                    val t = (prog - 0.55f) / 0.45f
                    (1f - t * t).coerceIn(0f, 1f)
                }
            }
            val alphaInt = (alpha * 255f).toInt().coerceIn(0, 255)
            if (alphaInt <= 1) continue

            fillPaint.color = p.color
            fillPaint.alpha = alphaInt

            canvas.save()
            canvas.translate(p.x, p.y)
            canvas.rotate(p.rot)
            when (p.kind) {
                KIND_DOT -> {
                    canvas.drawCircle(0f, 0f, p.size * 0.55f, fillPaint)
                }
                KIND_STAR -> {
                    val r = p.size * 0.65f
                    starPath.reset()
                    starPath.moveTo(0f, -r)
                    starPath.quadTo(0f, 0f, r, 0f)
                    starPath.quadTo(0f, 0f, 0f, r)
                    starPath.quadTo(0f, 0f, -r, 0f)
                    starPath.quadTo(0f, 0f, 0f, -r)
                    starPath.close()
                    canvas.drawPath(starPath, fillPaint)
                }
                else -> {
                    val w = p.size
                    val h = (p.size * p.ratio * abs(cos(p.tilt))).coerceAtLeast(2f * density)
                    canvas.drawRect(-w * 0.5f, -h * 0.5f, w * 0.5f, h * 0.5f, fillPaint)
                }
            }
            canvas.restore()
        }

        if (particles.isNotEmpty() || ripples.isNotEmpty()) {
            postInvalidateOnAnimation()
        } else {
            running = false
            if (finishCallbacks.isNotEmpty()) {
                val pending = ArrayList(finishCallbacks)
                finishCallbacks.clear()
                post {
                    for (cb in pending) cb()
                }
            }
        }
    }
}

/**
 * Fully transparent, non-focusable, click-through overlay Activity used when the user
 * ticks off a task directly on an Android Home Screen AppWidget.
 * - Zero dimming, zero transition flicker, zero input blocking on Android 12-17 / Samsung One UI.
 * - singleTop + onNewIntent stacks consecutive rapid taps seamlessly on one canvas.
 */
class StarHelmWidgetCelebrateActivity : Activity() {

    companion object {
        const val EXTRA_ORIGIN_X = "extra_origin_x"
        const val EXTRA_ORIGIN_Y = "extra_origin_y"
        const val EXTRA_PLAY_FEEDBACK = "extra_play_feedback"
        private const val SAFETY_FINISH_MS = 1650L
    }

    private val mainHandler = Handler(Looper.getMainLooper())
    private lateinit var confettiOverlay: StarHelmConfettiOverlayView
    private var safetyFinishRunnable: Runnable? = null

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        @Suppress("DEPRECATION")
        overridePendingTransition(0, 0)
        configureOverlayWindow()

        confettiOverlay = StarHelmConfettiOverlayView(this).apply {
            layoutParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT,
                FrameLayout.LayoutParams.MATCH_PARENT
            )
        }
        setContentView(confettiOverlay)
        triggerFromIntent(intent)
    }

    override fun onNewIntent(intent: Intent?) {
        super.onNewIntent(intent)
        setIntent(intent)
        triggerFromIntent(intent)
    }

    override fun onDestroy() {
        safetyFinishRunnable?.let { mainHandler.removeCallbacks(it) }
        safetyFinishRunnable = null
        if (::confettiOverlay.isInitialized) {
            confettiOverlay.clearAnimations()
        }
        super.onDestroy()
    }

    override fun finish() {
        safetyFinishRunnable?.let { mainHandler.removeCallbacks(it) }
        safetyFinishRunnable = null
        super.finish()
        @Suppress("DEPRECATION")
        overridePendingTransition(0, 0)
    }

    private fun configureOverlayWindow() {
        window.setBackgroundDrawable(ColorDrawable(Color.TRANSPARENT))
        window.clearFlags(WindowManager.LayoutParams.FLAG_DIM_BEHIND)
        window.setDimAmount(0f)
        window.addFlags(
            WindowManager.LayoutParams.FLAG_NOT_TOUCHABLE or
                WindowManager.LayoutParams.FLAG_NOT_FOCUSABLE or
                WindowManager.LayoutParams.FLAG_LAYOUT_IN_SCREEN or
                WindowManager.LayoutParams.FLAG_LAYOUT_NO_LIMITS
        )
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
            val lp = window.attributes
            lp.layoutInDisplayCutoutMode = WindowManager.LayoutParams.LAYOUT_IN_DISPLAY_CUTOUT_MODE_SHORT_EDGES
            window.attributes = lp
        }
    }

    private fun scheduleSafetyFinish() {
        safetyFinishRunnable?.let { mainHandler.removeCallbacks(it) }
        val r = Runnable {
            if (!isFinishing && !isDestroyed) finish()
        }
        safetyFinishRunnable = r
        mainHandler.postDelayed(r, SAFETY_FINISH_MS)
    }

    private fun triggerFromIntent(srcIntent: Intent?) {
        scheduleSafetyFinish()
        val playFeedback = srcIntent?.getBooleanExtra(EXTRA_PLAY_FEEDBACK, true) ?: true
        val rawX = srcIntent?.getFloatExtra(EXTRA_ORIGIN_X, -1f) ?: -1f
        val rawY = srcIntent?.getFloatExtra(EXTRA_ORIGIN_Y, -1f) ?: -1f

        confettiOverlay.post {
            if (isFinishing || isDestroyed) return@post
            if (playFeedback) {
                StarHelmCelebrationFx.playSuccessFeedback(this, confettiOverlay)
            }
            val density = resources.displayMetrics.density.coerceAtLeast(1f)
            val w = if (confettiOverlay.width > 0) confettiOverlay.width.toFloat() else resources.displayMetrics.widthPixels.toFloat()
            val h = if (confettiOverlay.height > 0) confettiOverlay.height.toFloat() else resources.displayMetrics.heightPixels.toFloat()

            val originX: Float
            val originY: Float
            if (rawX > 0f && rawY > 0f) {
                val loc = IntArray(2)
                confettiOverlay.getLocationOnScreen(loc)
                originX = (rawX - loc[0]).coerceIn(16f * density, (w - 16f * density).coerceAtLeast(16f * density))
                originY = (rawY - loc[1]).coerceIn(32f * density, (h - 32f * density).coerceAtLeast(32f * density))
            } else {
                originX = w * 0.28f
                originY = h * 0.45f
            }

            confettiOverlay.burst(originX, originY, showCheckRipple = true) {
                if (!isFinishing && !isDestroyed) finish()
            }
        }
    }
}
`;

// ---------------------------------------------------------------------------
// 5. StarHelmWidgetGlass.kt — Shared Android 12+ Hardware Frosted Glass Helper
// ---------------------------------------------------------------------------
const WIDGET_GLASS_HELPER_KT = `package dev.starhelm.mobile.widget

import android.app.Activity
import android.content.Context
import android.graphics.Color
import android.graphics.drawable.ColorDrawable
import android.graphics.drawable.Drawable
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.LayerDrawable
import android.os.Build
import android.util.TypedValue
import android.view.WindowManager

/**
 * Shared Android 12+ (API 31+) hardware frosted-glass window & translucent surface styling
 * for all StarHelm widget floating popups (TaskDetail, QuickAdd, Calendar, Search, ViewPicker).
 * Falls back gracefully to atmospheric high-legibility translucent surfaces on API <= 30
 * or when cross-window blur is disabled by the system / battery saver.
 */
object StarHelmWidgetGlass {

    data class GlassWindowResult(
        val blurActive: Boolean,
        val scrimColor: Int,
    )

    private data class GlassCardPalette(
        val top: Int,
        val mid: Int,
        val bottom: Int,
        val stroke: Int,
    )

    private fun dp(context: Context, v: Int): Int = TypedValue.applyDimension(
        TypedValue.COMPLEX_UNIT_DIP, v.toFloat(), context.resources.displayMetrics
    ).toInt()

    fun applyGlassWindow(
        activity: Activity,
        blurRadiusDp: Int = 24,
        dimAmount: Float = 0.28f,
        lightTheme: Boolean = false,
    ): GlassWindowResult {
        val win = activity.window
        var blurActive = false
        try {
            win.setBackgroundDrawable(ColorDrawable(Color.TRANSPARENT))
            win.addFlags(WindowManager.LayoutParams.FLAG_DIM_BEHIND)
            win.addFlags(WindowManager.LayoutParams.FLAG_DRAWS_SYSTEM_BAR_BACKGROUNDS)
            @Suppress("DEPRECATION")
            win.statusBarColor = Color.TRANSPARENT
            @Suppress("DEPRECATION")
            win.navigationBarColor = Color.TRANSPARENT
        } catch (_: Throwable) {
        }

        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            try {
                val wm = activity.windowManager
                if (wm != null && wm.isCrossWindowBlurEnabled) {
                    val radiusPx = dp(activity, blurRadiusDp).coerceIn(24, 96)
                    win.addFlags(WindowManager.LayoutParams.FLAG_BLUR_BEHIND)
                    val lp = win.attributes
                    lp.blurBehindRadius = radiusPx
                    lp.dimAmount = dimAmount
                    win.attributes = lp
                    blurActive = true
                } else {
                    val lp = win.attributes
                    lp.dimAmount = if (lightTheme) 0.30f else 0.38f
                    win.attributes = lp
                }
            } catch (_: Throwable) {
                blurActive = false
            }
        } else {
            try {
                val lp = win.attributes
                lp.dimAmount = if (lightTheme) 0.30f else 0.38f
                win.attributes = lp
            } catch (_: Throwable) {
            }
        }

        val scrimColor = when {
            lightTheme && blurActive -> Color.parseColor("#2E080C18")
            lightTheme -> Color.parseColor("#66080C18")
            blurActive -> Color.parseColor("#4405070E")
            else -> Color.parseColor("#8805070E")
        }
        return GlassWindowResult(blurActive = blurActive, scrimColor = scrimColor)
    }

    private fun hairlinePx(context: Context): Int =
        (0.5f * context.resources.displayMetrics.density).toInt().coerceAtLeast(1)

    fun buildGlassCardBackground(
        context: Context,
        blurActive: Boolean,
        isLight: Boolean = false,
        cornerRadiusDp: Int = 26,
    ): Drawable {
        val radiusPx = dp(context, cornerRadiusDp).toFloat()
        val strokePx = hairlinePx(context)
        val palette = when {
            isLight && blurActive -> GlassCardPalette(
                Color.parseColor("#E4F6F8FF"),
                Color.parseColor("#ECF2F5FE"),
                Color.parseColor("#F2EDF1FA"),
                Color.parseColor("#28FFFFFF"),
            )
            isLight -> GlassCardPalette(
                Color.parseColor("#F2F6F8FF"),
                Color.parseColor("#F6F2F5FC"),
                Color.parseColor("#FAEDF1FA"),
                Color.parseColor("#181E293B"),
            )
            blurActive -> GlassCardPalette(
                Color.parseColor("#E2121624"),
                Color.parseColor("#EA0F1320"),
                Color.parseColor("#F00C0F1A"),
                Color.parseColor("#18FFFFFF"),
            )
            else -> GlassCardPalette(
                Color.parseColor("#EC111524"),
                Color.parseColor("#F20E1220"),
                Color.parseColor("#F60A0D18"),
                Color.parseColor("#16FFFFFF"),
            )
        }

        val base = GradientDrawable(
            GradientDrawable.Orientation.TOP_BOTTOM,
            intArrayOf(palette.top, palette.mid, palette.bottom)
        ).apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = radiusPx
            setStroke(strokePx, palette.stroke)
        }

        val sheenTop = if (isLight) Color.parseColor("#26FFFFFF") else Color.parseColor("#11A5B4FC")
        val sheenMid = if (isLight) Color.parseColor("#06FFFFFF") else Color.parseColor("#03FFFFFF")
        val sheen = GradientDrawable(
            GradientDrawable.Orientation.TOP_BOTTOM,
            intArrayOf(sheenTop, sheenMid, Color.TRANSPARENT)
        ).apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = radiusPx
        }

        return LayerDrawable(arrayOf(base, sheen)).apply {
            setLayerInset(1, strokePx, strokePx, strokePx, strokePx)
        }
    }

    fun buildGlassSurface(
        context: Context,
        cornerRadiusDp: Int = 16,
        isLight: Boolean = false,
        indigoTinted: Boolean = false,
    ): GradientDrawable {
        val fill = when {
            isLight && indigoTinted -> Color.parseColor("#146366F1")
            isLight -> Color.parseColor("#10161B26")
            indigoTinted -> Color.parseColor("#1C6366F1")
            else -> Color.parseColor("#12FFFFFF")
        }
        val stroke = when {
            isLight && indigoTinted -> Color.parseColor("#226366F1")
            isLight -> Color.parseColor("#0F161B26")
            indigoTinted -> Color.parseColor("#24818CF8")
            else -> Color.parseColor("#11FFFFFF")
        }
        return GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = dp(context, cornerRadiusDp).toFloat()
            setColor(fill)
            setStroke(hairlinePx(context), stroke)
        }
    }
}
`;

module.exports = {
  WIDGET_MARKDOWN_RENDERER_KT,
  WIDGET_IMAGE_VIEWER_ACTIVITY_KT,
  WIDGET_RICH_TASK_DETAIL_ACTIVITY_KT,
  WIDGET_CELEBRATION_FX_KT,
  WIDGET_GLASS_HELPER_KT,
};
