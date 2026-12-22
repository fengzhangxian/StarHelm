import React, { useEffect, useMemo, useState } from 'react';
import { Platform, Pressable, ScrollView, StyleSheet, Text, View } from 'react-native';
import { Ionicons } from '@expo/vector-icons';
import { usePreviewActions } from '../context/PreviewContext';
import { RADIUS, type ThemePalette } from '../theme';
import { getGlobalTypography, resolveCssFontFamily } from '../typography';

const MONO = Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' });

// Lazy-require react-native-webview on native platforms so web builds & Node tests stay clean
let NativeWebView: React.ComponentType<{
  source: { html: string; baseUrl?: string };
  style?: object;
  originWhitelist?: string[];
  javaScriptEnabled?: boolean;
  domStorageEnabled?: boolean;
  allowFileAccess?: boolean;
  allowingReadAccessToURL?: string;
  scrollEnabled?: boolean;
  nestedScrollEnabled?: boolean;
  showsHorizontalScrollIndicator?: boolean;
  showsVerticalScrollIndicator?: boolean;
  scalesPageToFit?: boolean;
  setBuiltInZoomControls?: boolean;
  setDisplayZoomControls?: boolean;
  onMessage?: (ev: { nativeEvent: { data: string } }) => void;
}> | null = null;

let IOS_BUNDLE_DIR = '';

if (Platform.OS !== 'web') {
  try {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const mod = require('react-native-webview');
    NativeWebView = mod?.WebView || mod?.default || null;
  } catch {
    NativeWebView = null;
  }
  if (Platform.OS === 'ios') {
    try {
      // eslint-disable-next-line @typescript-eslint/no-require-imports
      const fs = require('expo-file-system');
      if (typeof fs?.bundleDirectory === 'string') {
        IOS_BUNDLE_DIR = fs.bundleDirectory;
      }
    } catch {}
  }
}

/**
 * Escapes a JSON-serialized value so it can be safely embedded inside an inline HTML `<script>`
 * tag without allowing `</script>` breakout or JS line-separator syntax errors.
 */
export function safeJsonForScript(val: unknown): string {
  return JSON.stringify(val)
    .replace(/</g, '\\u003c')
    .replace(/>/g, '\\u003e')
    .replace(/&/g, '\\u0026')
    .replace(/\u2028/g, '\\u2028')
    .replace(/\u2029/g, '\\u2029');
}

function safeCssValue(val: string): string {
  return String(val || '').replace(/[<>]/g, '');
}

/**
 * Generates a self-contained HTML page that renders a Mermaid diagram using the offline bundled
 * `mermaid.min.js` asset on Android/Web (with CDN fallback for iOS/dev), matching StarHelm's theme.
 */
export function buildMermaidHtml(code: string, theme: ThemePalette, fullScreen = false): string {
  const dark = theme.mode === 'dark';
  const { bg, fg, nodeBg, nodeBorder, lineColor, secondaryBg } = theme.mermaid;
  const typo = getGlobalTypography();
  const cssFont = safeCssValue(resolveCssFontFamily(typo.fontPreset));
  const baseFontPx = Math.round(14 * (typo.fontScale / 100) * 10) / 10;
  const errFg = safeCssValue(theme.err);
  const safeBgCss = safeCssValue(bg);
  const safeFgCss = safeCssValue(fg);
  const payload = safeJsonForScript(String(code || ''));

  const scriptSrcs =
    Platform.OS === 'android'
      ? [
          'file:///android_asset/mermaid.min.js',
          'https://registry.npmmirror.com/mermaid/11.4.1/files/dist/mermaid.min.js',
        ]
      : Platform.OS === 'ios'
        ? [
            ...(IOS_BUNDLE_DIR ? [`${IOS_BUNDLE_DIR}mermaid.min.js`] : ['mermaid.min.js']),
            'https://registry.npmmirror.com/mermaid/11.4.1/files/dist/mermaid.min.js',
            'https://cdn.jsdelivr.net/npm/mermaid@11/dist/mermaid.min.js',
          ]
        : Platform.OS === 'web'
          ? [
              '/mermaid.min.js',
              'https://registry.npmmirror.com/mermaid/11.4.1/files/dist/mermaid.min.js',
            ]
          : [
              'https://registry.npmmirror.com/mermaid/11.4.1/files/dist/mermaid.min.js',
              'https://cdn.jsdelivr.net/npm/mermaid@11/dist/mermaid.min.js',
            ];

  return `<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1.0, maximum-scale=${fullScreen ? '5.0' : '2.0'}, user-scalable=${fullScreen ? 'yes' : 'no'}" />
<style>
  * { box-sizing: border-box; }
  html, body {
    margin: 0;
    padding: ${fullScreen ? '14px' : '8px 10px'};
    background: ${safeBgCss};
    color: ${safeFgCss};
    font-family: ${cssFont};
    font-size: ${baseFontPx}px;
    overflow-x: auto;
    overflow-y: ${fullScreen ? 'auto' : 'hidden'};
    -webkit-overflow-scrolling: touch;
  }
  #stage {
    display: flex;
    justify-content: center;
    align-items: ${fullScreen ? 'center' : 'flex-start'};
    min-height: ${fullScreen ? 'calc(100vh - 28px)' : '44px'};
    width: 100%;
  }
  #stage.wide {
    justify-content: flex-start;
    width: max-content;
    padding-right: 12px;
  }
  #stage svg {
    ${fullScreen ? 'max-width: none;' : 'max-width: 100%;'}
    height: auto !important;
    display: block;
  }
  #err {
    display: none;
    color: ${errFg};
    font-size: 12px;
    line-height: 1.5;
    padding: 8px;
    white-space: pre-wrap;
    word-break: break-word;
  }
</style>
</head>
<body>
  <div id="stage"></div>
  <div id="err"></div>
  <script>
    (function() {
      var srcs = ${safeJsonForScript(scriptSrcs)};
      var code = ${payload};
      function post(obj) {
        try {
          if (window.ReactNativeWebView && window.ReactNativeWebView.postMessage) {
            window.ReactNativeWebView.postMessage(JSON.stringify(obj));
          }
        } catch (e) {}
      }
      function showErr(msg) {
        var el = document.getElementById('err');
        el.style.display = 'block';
        el.textContent = msg;
        post({ type: 'error', message: msg });
      }
      function renderDiagram() {
        try {
          window.mermaid.initialize({
            startOnLoad: false,
            securityLevel: 'strict',
            theme: '${dark ? 'dark' : 'default'}',
            themeVariables: {
              darkMode: ${dark ? 'true' : 'false'},
              background: ${safeJsonForScript(bg)},
              primaryColor: ${safeJsonForScript(nodeBg)},
              primaryTextColor: ${safeJsonForScript(fg)},
              primaryBorderColor: ${safeJsonForScript(nodeBorder)},
              lineColor: ${safeJsonForScript(lineColor)},
              secondaryColor: ${safeJsonForScript(secondaryBg)},
              tertiaryColor: ${safeJsonForScript(secondaryBg)},
              fontSize: '13px'
            }
          });
          var id = 'mmd_' + Math.random().toString(36).slice(2, 9);
          window.mermaid.render(id, code).then(function(res) {
            var stage = document.getElementById('stage');
            stage.innerHTML = res.svg;
            setTimeout(function() {
              var svgEl = stage.querySelector('svg');
              var isFullScreen = ${fullScreen ? 'true' : 'false'};
              var vpW = Math.max(
                240,
                ((document.documentElement && document.documentElement.clientWidth) || 340) - (isFullScreen ? 28 : 20)
              );
              var isWide = false;
              var vbW = 0;
              var vbH = 0;
              if (svgEl) {
                if (svgEl.viewBox && svgEl.viewBox.baseVal && svgEl.viewBox.baseVal.width > 0 && svgEl.viewBox.baseVal.height > 0) {
                  vbW = svgEl.viewBox.baseVal.width;
                  vbH = svgEl.viewBox.baseVal.height;
                } else {
                  var rawRect = svgEl.getBoundingClientRect ? svgEl.getBoundingClientRect() : null;
                  if (rawRect && rawRect.width > 0 && rawRect.height > 0) {
                    vbW = rawRect.width;
                    vbH = rawRect.height;
                  }
                }
                var aspect = vbW > 0 && vbH > 0 ? vbW / vbH : 0;
                if (aspect > 2.2 && vbW > vpW) {
                  isWide = true;
                  if (stage.classList && stage.classList.add) stage.classList.add('wide');
                  var targetScale = isFullScreen
                    ? Math.max(0.85, Math.min(1.0, 320 / vbH))
                    : Math.max(0.72, Math.min(1.0, 220 / vbH));
                  var renderW = Math.min(2600, Math.max(Math.round(vbW * targetScale), Math.round(vpW * 1.35)));
                  var renderH = Math.max(48, Math.round(renderW / aspect));
                  svgEl.style.width = renderW + 'px';
                  svgEl.style.maxWidth = 'none';
                  svgEl.style.height = renderH + 'px';
                  svgEl.style.flexShrink = '0';
                }
              }
              var rectH = svgEl && svgEl.getBoundingClientRect ? Math.ceil(svgEl.getBoundingClientRect().height) : 0;
              var pad = isWide ? 24 : 20;
              var h = rectH > 20 ? rectH + pad : Math.ceil(stage.scrollHeight || 120);
              post({ type: 'height', height: Math.max(58, Math.min(h, 500)), wide: isWide });
            }, 60);
          }).catch(function(err) {
            showErr('Mermaid 语法暂无法渲染：' + (err && err.message ? err.message : String(err)));
          });
        } catch (err) {
          showErr('Mermaid 初始化失败：' + (err && err.message ? err.message : String(err)));
        }
      }
      function loadAt(idx) {
        if (window.mermaid) { renderDiagram(); return; }
        if (idx >= srcs.length) { showErr('未加载到 Mermaid 渲染脚本'); return; }
        var s = document.createElement('script');
        s.src = srcs[idx];
        s.onload = function() {
          if (window.mermaid) renderDiagram();
          else loadAt(idx + 1);
        };
        s.onerror = function() { loadAt(idx + 1); };
        document.head.appendChild(s);
      }
      function bindTapToFullscreen() {
        if (${fullScreen ? 'true' : 'false'}) return;
        var stage = document.getElementById('stage');
        if (!stage || !stage.addEventListener) return;
        var sx = 0, sy = 0, moved = false;
        stage.addEventListener('touchstart', function(ev) {
          var t = ev.touches && ev.touches[0];
          if (t) { sx = t.clientX; sy = t.clientY; moved = false; }
        }, { passive: true });
        stage.addEventListener('touchmove', function(ev) {
          var t = ev.touches && ev.touches[0];
          if (t && (Math.abs(t.clientX - sx) > 8 || Math.abs(t.clientY - sy) > 8)) moved = true;
        }, { passive: true });
        stage.addEventListener('click', function() {
          if (!moved) post({ type: 'tap' });
        });
      }
      bindTapToFullscreen();
      loadAt(0);
    })();
  </script>
</body>
</html>`;
}

export function MermaidBlock({
  theme,
  code,
  compact = false,
}: {
  theme: ThemePalette;
  code: string;
  compact?: boolean;
}) {
  const { openHtmlPreview } = usePreviewActions();
  const [showCode, setShowCode] = useState(false);
  const [height, setHeight] = useState(compact ? 116 : 136);
  const [isWide, setIsWide] = useState(false);
  const [renderErr, setRenderErr] = useState('');

  useEffect(() => {
    setRenderErr('');
    setIsWide(false);
    setHeight(compact ? 116 : 136);
  }, [code, theme.mode, compact]);

  const inlineHtml = useMemo(() => buildMermaidHtml(code, theme, false), [code, theme]);
  const fullHtml = useMemo(() => buildMermaidHtml(code, theme, true), [code, theme]);

  const webViewEl = NativeWebView ? (
    <NativeWebView
      source={{
        html: inlineHtml,
        baseUrl:
          Platform.OS === 'android'
            ? 'file:///android_asset/'
            : Platform.OS === 'ios' && IOS_BUNDLE_DIR
              ? IOS_BUNDLE_DIR
              : '',
      }}
      originWhitelist={['*']}
      javaScriptEnabled
      domStorageEnabled
      allowFileAccess
      allowingReadAccessToURL={Platform.OS === 'ios' && IOS_BUNDLE_DIR ? IOS_BUNDLE_DIR : undefined}
      scrollEnabled={isWide}
      nestedScrollEnabled={isWide}
      showsHorizontalScrollIndicator={isWide}
      showsVerticalScrollIndicator={false}
      style={{ flex: 1, backgroundColor: theme.mermaid.bg }}
      onMessage={ev => {
        try {
          const msg = JSON.parse(ev.nativeEvent.data) as {
            type?: string;
            height?: number;
            wide?: boolean;
            message?: string;
          };
          if (msg.type === 'height' && typeof msg.height === 'number' && msg.height > 40) {
            setHeight(msg.height);
            setIsWide(Boolean(msg.wide));
          } else if (msg.type === 'tap') {
            openHtmlPreview(fullHtml, 'Mermaid 图表');
          } else if (msg.type === 'error' && msg.message) {
            setRenderErr(msg.message);
          }
        } catch {}
      }}
    />
  ) : null;

  return (
    <View
      style={[
        styles.card,
        {
          backgroundColor: theme.mermaid.bg,
          borderColor: theme.border,
        },
      ]}
    >
      <View style={[styles.head, { borderBottomColor: theme.border }]}>
        <View style={{ flexDirection: 'row', alignItems: 'center', gap: 5 }}>
          <Ionicons name="git-network-outline" size={13} color={theme.accent} />
          <Text style={[styles.lang, { color: theme.text2 }]}>Mermaid 图表</Text>
        </View>
        <View style={styles.headActs}>
          <Pressable
            onPress={() => setShowCode(v => !v)}
            style={[styles.pillBtn, { backgroundColor: theme.sub }]}
            hitSlop={6}
          >
            <Text style={{ color: theme.text2, fontSize: 11, fontWeight: '600' }}>
              {showCode ? '看图表' : '源码'}
            </Text>
          </Pressable>
          <Pressable
            onPress={() => openHtmlPreview(fullHtml, 'Mermaid 图表')}
            style={[styles.pillBtn, { backgroundColor: theme.accentSoft }]}
            hitSlop={6}
          >
            <Ionicons name="expand-outline" size={11.5} color={theme.accent} />
            <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }}>全屏</Text>
          </Pressable>
        </View>
      </View>

      {showCode || renderErr ? (
        <View style={styles.codeBox}>
          {renderErr ? (
            <Text style={{ color: theme.warn, fontSize: 11.5, marginBottom: 6 }}>{renderErr}</Text>
          ) : null}
          <ScrollView horizontal showsHorizontalScrollIndicator={false}>
            <Text style={[styles.codeTxt, { color: theme.codeText }]} selectable>
              {code}
            </Text>
          </ScrollView>
        </View>
      ) : Platform.OS === 'web' ? (
        <View style={{ height }}>
          {React.createElement('iframe', {
            srcDoc: inlineHtml,
            sandbox: 'allow-scripts',
            style: { width: '100%', height: '100%', border: 'none', backgroundColor: theme.mermaid.bg },
          })}
        </View>
      ) : webViewEl ? (
        isWide ? (
          <View style={{ height }}>{webViewEl}</View>
        ) : (
          <Pressable onPress={() => openHtmlPreview(fullHtml, 'Mermaid 图表')}>
            <View pointerEvents="none" style={{ height }}>
              {webViewEl}
            </View>
          </Pressable>
        )
      ) : (
        <View style={styles.codeBox}>
          <Text style={[styles.codeTxt, { color: theme.codeText }]} selectable>
            {code}
          </Text>
        </View>
      )}

      {isWide && !showCode && !renderErr && (
        <Pressable
          onPress={() => openHtmlPreview(fullHtml, 'Mermaid 图表')}
          style={[styles.wideCaptionBar, { borderTopColor: theme.border, backgroundColor: theme.sub }]}
        >
          <Ionicons name="swap-horizontal-outline" size={11.5} color={theme.text3} />
          <Text style={[styles.wideCaptionTxt, { color: theme.text3 }]}>左右滑动 · 点击全屏</Text>
        </Pressable>
      )}
    </View>
  );
}

const styles = StyleSheet.create({
  card: {
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    overflow: 'hidden',
  },
  head: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 11,
    paddingVertical: 6,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  lang: {
    fontSize: 11.5,
    fontWeight: '600',
  },
  headActs: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
  },
  pillBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3,
    paddingHorizontal: 8,
    paddingVertical: 3,
    borderRadius: RADIUS.pill,
  },
  codeBox: {
    padding: 11,
  },
  codeTxt: {
    fontFamily: MONO,
    fontSize: 12,
    lineHeight: 18,
  },
  wideCaptionBar: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 5,
    paddingVertical: 5,
    paddingHorizontal: 10,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  wideCaptionTxt: {
    fontSize: 11,
    fontWeight: '500',
  },
});
