import React, { useEffect, useRef, useState } from 'react';
import {
  ActivityIndicator,
  Clipboard,
  Image,
  Linking,
  Platform,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  View,
  type TextStyle,
} from 'react-native';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { LinearGradient } from 'expo-linear-gradient';
import { usePreviewActions } from '../context/PreviewContext';
import { MermaidBlock } from './MermaidBlock';
import {
  parseInlineTokens,
  parseMarkdownBlocks,
  stripMarkdownPreview,
  type InlineToken,
  type MarkdownBlock,
  type MarkdownListItem,
} from '../utils/markdownParser';
import {
  createCodeHighlighter,
  detectCodeLangFromPath,
  getSyntaxTokenColor,
  parseAndHighlightDiff,
  type SyntaxSpan,
} from '../utils/syntaxHighlight';
import { RADIUS, type ThemePalette } from '../theme';
import { getGlobalTypography } from '../typography';

export { stripMarkdownPreview };

export const DIFF_INITIAL_LINE_CAP = 160;
export const DIFF_PAGE_STEP = 150;
const CODE_BLOCK_INITIAL_LINES = 220;
const CODE_BLOCK_PAGE_STEP = 200;

function renderCodeSpans(
  spans: SyntaxSpan[] | undefined,
  fallbackText: string,
  mode: 'dark' | 'light',
): React.ReactNode {
  if (!spans || spans.length === 0) return fallbackText || ' ';
  return spans.map((sp, i) => {
    if (!sp.kind) return sp.text;
    return (
      <Text key={i} style={getSyntaxTokenColor(sp.kind, mode)}>
        {sp.text}
      </Text>
    );
  });
}

const DiffCodeBlock = React.memo(function DiffCodeBlock({
  code,
  theme,
}: {
  code: string;
  theme: ThemePalette;
}) {
  const [visibleCount, setVisibleCount] = useState(DIFF_INITIAL_LINE_CAP);
  const prevCodeRef = useRef(code);
  useEffect(() => {
    const prev = prevCodeRef.current;
    prevCodeRef.current = code;
    const prefix = prev.slice(0, 120);
    if (prefix.length > 0 && code.startsWith(prefix)) {
      setVisibleCount(cur => Math.max(cur, DIFF_INITIAL_LINE_CAP));
    } else {
      setVisibleCount(DIFF_INITIAL_LINE_CAP);
    }
  }, [code]);
  const parsedLines = React.useMemo(() => parseAndHighlightDiff(code), [code]);
  const hiddenCount = Math.max(0, parsedLines.length - visibleCount);
  const visibleLines = hiddenCount > 0 ? parsedLines.slice(0, visibleCount) : parsedLines;
  const isDark = theme.mode === 'dark';

  return (
    <>
      <ScrollView horizontal nestedScrollEnabled showsHorizontalScrollIndicator={false}>
        <View style={[styles.codeBody, { minWidth: '100%' }]}>
          {visibleLines.map((ln, li) => {
            const isAdd = ln.kind === 'add';
            const isDel = ln.kind === 'del';
            const isHunk = ln.kind === 'hunk';
            const isFile = ln.kind === 'file';
            const rowBg = isFile
              ? theme.sub
              : isHunk
                ? theme.accentSoft
                : isAdd
                  ? isDark
                    ? 'rgba(34, 197, 94, 0.11)'
                    : 'rgba(22, 163, 74, 0.10)'
                  : isDel
                    ? isDark
                      ? 'rgba(239, 68, 68, 0.11)'
                      : 'rgba(220, 38, 38, 0.09)'
                    : 'transparent';

            return (
              <Text
                key={li}
                style={[
                  styles.codeTxt,
                  {
                    color: isFile
                      ? theme.text1
                      : isHunk
                        ? theme.accent
                        : theme.codeBlockText,
                    fontWeight: isFile ? '700' : '400',
                    backgroundColor: rowBg,
                  },
                ]}
                selectable
              >
                {isFile || isHunk ? (
                  ln.raw || ' '
                ) : (
                  <>
                    <Text
                      style={{
                        color: isAdd ? theme.ok : isDel ? theme.err : theme.text3,
                        fontWeight: isAdd || isDel ? '700' : '400',
                      }}
                    >
                      {ln.sign}
                    </Text>
                    {renderCodeSpans(ln.tokens, ln.code, theme.mode)}
                  </>
                )}
              </Text>
            );
          })}
        </View>
      </ScrollView>
      {hiddenCount > 0 && (
        <Pressable
          onPress={() => setVisibleCount(prev => prev + DIFF_PAGE_STEP)}
          style={({ pressed }) => [
            styles.diffExpandBtn,
            {
              borderTopColor: theme.border,
              backgroundColor: theme.sub,
              opacity: pressed ? 0.72 : 1,
            },
          ]}
        >
          <Ionicons name="chevron-down-outline" size={13} color={theme.accent} />
          <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
            {hiddenCount <= DIFF_PAGE_STEP ? (
              <>展开剩余 {hiddenCount} 行</>
            ) : (
              <>展开更多 {Math.min(DIFF_PAGE_STEP, hiddenCount)} 行（剩余 {hiddenCount} 行）</>
            )}
          </Text>
        </Pressable>
      )}
    </>
  );
});

const HighlightedCodeBody = React.memo(function HighlightedCodeBody({
  code,
  lang,
  theme,
}: {
  code: string;
  lang: string;
  theme: ThemePalette;
}) {
  const [visibleCount, setVisibleCount] = useState(CODE_BLOCK_INITIAL_LINES);
  const prevCodeRef = useRef(code);
  const prevLangRef = useRef(lang);
  useEffect(() => {
    const prevCode = prevCodeRef.current;
    const prevLang = prevLangRef.current;
    prevCodeRef.current = code;
    prevLangRef.current = lang;
    const prefix = prevCode.slice(0, 120);
    if (prevLang === lang && prefix.length > 0 && code.startsWith(prefix)) {
      setVisibleCount(cur => Math.max(cur, CODE_BLOCK_INITIAL_LINES));
    } else {
      setVisibleCount(CODE_BLOCK_INITIAL_LINES);
    }
  }, [code, lang]);

  const lines = React.useMemo(() => String(code || '').split('\n'), [code]);
  const hiddenCount = Math.max(0, lines.length - visibleCount);
  const { detectedLang, visibleLines } = React.useMemo(() => {
    const hl = createCodeHighlighter(lang);
    const slice = hiddenCount > 0 ? lines.slice(0, visibleCount) : lines;
    if (!hl.lang) {
      return {
        detectedLang: '',
        visibleLines: slice.map(raw => ({ raw, spans: undefined as SyntaxSpan[] | undefined })),
      };
    }
    return {
      detectedLang: hl.lang,
      visibleLines: slice.map(raw => ({ raw, spans: hl.tokenizeLine(raw) })),
    };
  }, [lines, lang, visibleCount, hiddenCount]);

  return (
    <>
      <ScrollView horizontal nestedScrollEnabled showsHorizontalScrollIndicator={false}>
        <View style={styles.codeBody}>
          <Text style={[styles.codeTxt, { color: theme.codeBlockText }]} selectable>
            {!detectedLang
              ? visibleLines.map(l => l.raw).join('\n')
              : visibleLines.map((ln, li) => (
                  <React.Fragment key={li}>
                    {li > 0 ? '\n' : null}
                    {ln.spans && ln.spans.length > 0
                      ? ln.spans.map((sp, si) =>
                          sp.kind ? (
                            <Text key={si} style={getSyntaxTokenColor(sp.kind, theme.mode)}>
                              {sp.text}
                            </Text>
                          ) : (
                            sp.text
                          ),
                        )
                      : ln.raw}
                  </React.Fragment>
                ))}
          </Text>
        </View>
      </ScrollView>
      {hiddenCount > 0 && (
        <Pressable
          onPress={() => setVisibleCount(prev => prev + CODE_BLOCK_PAGE_STEP)}
          style={({ pressed }) => [
            styles.diffExpandBtn,
            {
              borderTopColor: theme.border,
              backgroundColor: theme.sub,
              opacity: pressed ? 0.72 : 1,
            },
          ]}
        >
          <Ionicons name="chevron-down-outline" size={13} color={theme.accent} />
          <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
            {hiddenCount <= CODE_BLOCK_PAGE_STEP
              ? `展开剩余 ${hiddenCount} 行`
              : `展开更多 ${Math.min(CODE_BLOCK_PAGE_STEP, hiddenCount)} 行（剩余 ${hiddenCount} 行）`}
          </Text>
        </Pressable>
      )}
    </>
  );
});

const CodeBlockHeader = React.memo(function CodeBlockHeader({
  lang,
  code,
  theme,
  isHtmlCode,
  lowLang,
  openHtmlPreview,
}: {
  lang: string;
  code: string;
  theme: ThemePalette;
  isHtmlCode: boolean;
  lowLang: string;
  openHtmlPreview: (html: string, title?: string) => void;
}) {
  const [copied, setCopied] = useState(false);
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    return () => {
      if (timerRef.current) {
        clearTimeout(timerRef.current);
        timerRef.current = null;
      }
    };
  }, []);

  const label = (lang || '').trim().toLowerCase() || detectCodeLangFromPath(lang) || 'code';

  const handleCopy = () => {
    Clipboard.setString(code);
    Haptics.selectionAsync().catch(() => {});
    setCopied(true);
    if (timerRef.current) clearTimeout(timerRef.current);
    timerRef.current = setTimeout(() => {
      timerRef.current = null;
      setCopied(false);
    }, 1500);
  };

  return (
    <View style={[styles.codeHead, { borderBottomColor: theme.border, backgroundColor: theme.sub }]}>
      <Text style={[styles.codeLang, { color: theme.text3 }]}>{label}</Text>
      <View style={styles.codeHeadActions}>
        {isHtmlCode && (
          <Pressable
            onPress={() => openHtmlPreview(code, lowLang === 'svg' ? 'SVG 预览' : 'HTML 预览')}
            style={[styles.previewHtmlPill, { backgroundColor: theme.okSoft }]}
            hitSlop={6}
          >
            <Ionicons name="globe-outline" size={12} color={theme.ok} />
            <Text style={{ color: theme.ok, fontSize: 11, fontWeight: '700' }}>预览网页</Text>
          </Pressable>
        )}
        <Pressable
          accessibilityLabel="复制代码"
          onPress={handleCopy}
          style={({ pressed }) => [
            styles.copyCodePill,
            {
              backgroundColor: copied ? theme.okSoft : theme.card,
              borderColor: copied ? theme.okBorder : theme.border,
              opacity: pressed ? 0.72 : 1,
            },
          ]}
          hitSlop={6}
        >
          <Ionicons
            name={copied ? 'checkmark-outline' : 'copy-outline'}
            size={12}
            color={copied ? theme.ok : theme.text2}
          />
          <Text
            style={{
              color: copied ? theme.ok : theme.text2,
              fontSize: 11,
              fontWeight: '600',
            }}
          >
            {copied ? '已复制' : '复制'}
          </Text>
        </Pressable>
      </View>
    </View>
  );
});

interface MarkdownViewProps {
  theme: ThemePalette;
  content?: string | null;
  compact?: boolean;
  streaming?: boolean;
  taskId?: string;
  baseDir?: string;
  onFilePress?: (filePath: string) => boolean | void;
  resolveCodeFileRef?: (code: string) => string | null;
}

const MONO = Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' });

// Lazy-require react-native-webview for SVG images (Android Fresco <Image> cannot decode image/svg+xml)
let NativeSvgWebView: React.ComponentType<{
  source: { html: string };
  style?: object;
  originWhitelist?: string[];
  javaScriptEnabled?: boolean;
  scrollEnabled?: boolean;
}> | null = null;
if (Platform.OS !== 'web') {
  try {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const mod = require('react-native-webview');
    NativeSvgWebView = mod?.WebView || mod?.default || null;
  } catch {
    NativeSvgWebView = null;
  }
}

function isSvgImageUri(uri: string, target: string): boolean {
  if (/^data:image\/svg\+xml/i.test(uri)) return true;
  const cleanTarget = String(target || '').split(/[?#]/)[0].toLowerCase();
  return cleanTarget.endsWith('.svg');
}

function escapeHtmlAttr(val: string): string {
  return String(val)
    .replace(/&/g, '&amp;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;');
}

function isAllowedSvgPreviewUri(uri: string): boolean {
  const trimmed = String(uri || '').trim();
  if (!trimmed) return false;
  return /^(?:data:image\/svg\+xml[;,]|https?:|file:)/i.test(trimmed);
}

export function buildSvgPreviewHtml(uri: string, bg: string): string {
  const trimmed = String(uri || '').trim();
  const safeBg = escapeHtmlAttr(bg || '#ffffff');
  if (!isAllowedSvgPreviewUri(trimmed)) {
    return `<!doctype html><html><head><meta charset="utf-8"/><meta name="viewport" content="width=device-width,initial-scale=1"/><style>html,body{margin:0;padding:8px;background:${safeBg};color:#888;font-family:sans-serif;font-size:12px;display:flex;align-items:center;justify-content:center;width:100%;height:100%;box-sizing:border-box;overflow:hidden}</style></head><body><span>不支持预览该图片地址</span></body></html>`;
  }
  const safeSrc = escapeHtmlAttr(trimmed);
  return `<!doctype html><html><head><meta charset="utf-8"/><meta name="viewport" content="width=device-width,initial-scale=1"/><style>html,body{margin:0;padding:6px;background:${safeBg};display:flex;align-items:center;justify-content:center;width:100%;height:100%;box-sizing:border-box;overflow:hidden}img{max-width:100%;max-height:100%;object-fit:contain;display:block}</style></head><body><img src="${safeSrc}" alt="SVG"/></body></html>`;
}

/**
 * Loads and displays an inline image (local file via desktop E2EE RPC, DingTalk/Yunxiao proxied URL,
 * SVG via WebView, or direct HTTPS URL), tappable to open full-screen zoom lightbox.
 */
export function InlinePreviewImage({
  theme,
  target,
  alt,
  taskId,
  baseDir,
  compact = false,
  speculative = false,
}: {
  theme: ThemePalette;
  target: string;
  alt?: string;
  taskId?: string;
  baseDir?: string;
  compact?: boolean;
  /** True for heuristic file-path mentions (not explicit `![alt](...)`); hides cleanly if file doesn't exist. */
  speculative?: boolean;
}) {
  const { resolveImageUri, openImagePreview, online } = usePreviewActions();
  const [uri, setUri] = useState<string | null>(
    /^data:image\//i.test(target) ? target : null,
  );
  const [loading, setLoading] = useState(!uri);
  const [failed, setFailed] = useState(false);
  const [proxyTried, setProxyTried] = useState(false);
  const [aspectRatio, setAspectRatio] = useState<number | null>(null);
  const mountedRef = useRef(true);
  const resolveSeqRef = useRef(0);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    let alive = true;
    const reqSeq = ++resolveSeqRef.current;
    setFailed(false);
    setProxyTried(false);
    setAspectRatio(null);
    if (/^data:image\//i.test(target)) {
      setUri(target);
      setLoading(false);
      return;
    }
    setLoading(true);
    void resolveImageUri(target, taskId, false, false, baseDir)
      .then(res => {
        if (!alive || !mountedRef.current || resolveSeqRef.current !== reqSeq) return;
        if (res) {
          setUri(res);
          setFailed(false);
        } else {
          setUri(null);
          setFailed(true);
        }
        setLoading(false);
      })
      .catch(() => {
        if (!alive || !mountedRef.current || resolveSeqRef.current !== reqSeq) return;
        setUri(null);
        setFailed(true);
        setLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [target, taskId, baseDir, online, resolveImageUri]);

  const handleImgError = () => {
    if (!proxyTried && /^https?:\/\//i.test(target) && online) {
      const reqSeq = ++resolveSeqRef.current;
      setProxyTried(true);
      setLoading(true);
      void resolveImageUri(target, taskId, false, true, baseDir)
        .then(res => {
          if (!mountedRef.current || resolveSeqRef.current !== reqSeq) return;
          if (res) {
            setUri(res);
            setFailed(false);
          } else {
            setUri(null);
            setFailed(true);
          }
          setLoading(false);
        })
        .catch(() => {
          if (!mountedRef.current || resolveSeqRef.current !== reqSeq) return;
          setUri(null);
          setFailed(true);
          setLoading(false);
        });
      return;
    }
    setFailed(true);
  };

  const caption = (alt || '').trim() || '图片';
  const renderAsSvg = Boolean(uri && !failed && isSvgImageUri(uri, target) && NativeSvgWebView);

  // Heuristic file-path mentions in prose/specs (e.g. `docs/example.png`) should NOT pollute
  // the document with empty loading/error boxes when no such local file actually exists.
  if (speculative && (loading || failed || !uri)) {
    return null;
  }

  return (
    <Pressable
      onPress={() => openImagePreview(target, { title: caption, taskId, baseDir })}
      style={({ pressed }) => [
        styles.imgCard,
        {
          borderColor: theme.border,
          backgroundColor: theme.codeBlockBg,
          opacity: pressed ? 0.92 : 1,
        },
      ]}
    >
      {loading ? (
        <View style={[styles.imgPlaceholder, compact && { height: 110 }]}>
          <ActivityIndicator size="small" color={theme.accent} />
        </View>
      ) : renderAsSvg && uri && NativeSvgWebView ? (
        <View pointerEvents="none" style={[styles.imgView, compact && { height: 180 }]}>
          <NativeSvgWebView
            source={{ html: buildSvgPreviewHtml(uri, theme.bg) }}
            originWhitelist={['*']}
            javaScriptEnabled={false}
            scrollEnabled={false}
            style={{ flex: 1, backgroundColor: theme.bg }}
          />
        </View>
      ) : uri && !failed ? (
        <Image
          source={{ uri }}
          style={
            aspectRatio
              ? {
                  width: '100%',
                  aspectRatio,
                  maxHeight: compact ? 280 : 420,
                  backgroundColor: 'rgba(0,0,0,0.06)',
                }
              : [styles.imgView, compact && { height: 180 }]
          }
          resizeMode="contain"
          onLoad={e => {
            const w = e?.nativeEvent?.source?.width || 0;
            const h = e?.nativeEvent?.source?.height || 0;
            if (w > 0 && h > 0) {
              setAspectRatio(Math.max(0.45, Math.min(3.2, w / h)));
            }
          }}
          onError={handleImgError}
        />
      ) : (
        <View style={[styles.imgPlaceholder, compact && { height: 76 }]}>
          <Ionicons name="image-outline" size={20} color={theme.text3} />
          <Text style={{ color: theme.text3, fontSize: 12, marginTop: 4 }} numberOfLines={1}>
            {online ? '图片加载失败' : '离线暂无法拉取图片'}
          </Text>
        </View>
      )}
    </Pressable>
  );
}

/**
 * Extracts all inline image tokens embedded inside a token tree so they render as real visual
 * thumbnails right beneath the paragraph/list line instead of plain path strings.
 */
function collectImages(
  tokens: InlineToken[],
  out: Array<{ alt: string; target: string; speculative?: boolean }>,
) {
  for (const tk of tokens) {
    if (tk.type === 'image') {
      out.push({ alt: tk.alt, target: tk.target, speculative: Boolean(tk.speculative) });
    } else if (tk.type === 'file' && tk.isImage) {
      out.push({ alt: tk.label, target: tk.path, speculative: true });
    } else if (tk.type === 'bold' || tk.type === 'italic' || tk.type === 'strike') {
      collectImages(tk.children, out);
    } else if (tk.type === 'link') {
      collectImages(tk.label, out);
    }
  }
}

function hasInteractiveToken(tokens: InlineToken[], resolveCodeFileRef?: (code: string) => string | null): boolean {
  for (const tk of tokens) {
    if (tk.type === 'link' || tk.type === 'file' || tk.type === 'image') return true;
    if (tk.type === 'code' && resolveCodeFileRef && Boolean(resolveCodeFileRef(tk.code))) return true;
    if ((tk.type === 'bold' || tk.type === 'italic' || tk.type === 'strike') && hasInteractiveToken(tk.children, resolveCodeFileRef)) {
      return true;
    }
  }
  return false;
}

function collectActionableFiles(
  tokens: InlineToken[],
  out: Array<{ label: string; path: string; isHtml: boolean }>,
  seen: Set<string>,
) {
  for (const tk of tokens) {
    if (tk.type === 'file' && !tk.isImage && !seen.has(tk.path)) {
      seen.add(tk.path);
      out.push({ label: tk.label, path: tk.path, isHtml: Boolean(tk.isHtml) });
    } else if (tk.type === 'bold' || tk.type === 'italic' || tk.type === 'strike') {
      collectActionableFiles(tk.children, out, seen);
    } else if (tk.type === 'link') {
      collectActionableFiles(tk.label, out, seen);
    }
  }
}

interface InlineRenderContext {
  theme: ThemePalette;
  taskId?: string;
  baseDir?: string;
  streaming?: boolean;
  hasFilePills?: boolean;
  hideInlineImageTokens?: boolean;
  onFilePress?: (filePath: string) => boolean | void;
  resolveCodeFileRef?: (code: string) => string | null;
  openFilePreview: (path: string, opts?: { title?: string; taskId?: string; baseDir?: string }) => void;
  openImagePreview: (target: string, opts?: { title?: string; taskId?: string; baseDir?: string }) => void;
}

function hasVisibleNonImageContent(tokens: InlineToken[]): boolean {
  for (const tk of tokens) {
    if (tk.type === 'image') continue;
    if (tk.type === 'file' && tk.isImage) continue;
    if (tk.type === 'text') {
      if (tk.text.trim().length > 0) return true;
      continue;
    }
    if (tk.type === 'bold' || tk.type === 'italic' || tk.type === 'strike') {
      if (hasVisibleNonImageContent(tk.children)) return true;
      continue;
    }
    if (tk.type === 'link') {
      if (hasVisibleNonImageContent(tk.label)) return true;
      continue;
    }
    return true;
  }
  return false;
}

function renderTokens(
  tokens: InlineToken[],
  baseStyle: TextStyle,
  ctx: InlineRenderContext,
  keyPrefix = 't',
): React.ReactNode[] {
  const { theme, taskId, baseDir, openFilePreview, openImagePreview } = ctx;
  return tokens.map((tk, idx) => {
    const key = `${keyPrefix}_${idx}`;
    switch (tk.type) {
      case 'text':
        return tk.text;

      case 'code': {
        // Prevent awkward mid-token breaks right after a leading `/` (e.g. `/actuator/prometheus`),
        // and allow long URLs / identifiers (>=20 chars) to wrap gracefully at `/`, `.`, `_`, `?`, `&`.
        let safeCode = tk.code.replace(/^\//, '/\u2060');
        if (safeCode.length >= 20) {
          safeCode = safeCode.replace(/(?!^)([/._?&])(?=\S)/g, '$1\u200B');
        }
        const matchedRef = ctx.resolveCodeFileRef ? ctx.resolveCodeFileRef(tk.code) : null;
        const codeFontSize = Math.max(12, (baseStyle.fontSize || 14) - 0.7);
        if (matchedRef && ctx.onFilePress) {
          return (
            <Text
              key={key}
              style={[
                baseStyle,
                {
                  fontFamily: MONO,
                  fontSize: codeFontSize,
                  fontWeight: '500',
                  color: theme.accent,
                  textDecorationLine: 'underline',
                },
              ]}
              onPress={() => {
                ctx.onFilePress?.(matchedRef);
              }}
            >
              {safeCode}
            </Text>
          );
        }
        return (
          <Text
            key={key}
            style={[
              baseStyle,
              {
                fontFamily: MONO,
                fontSize: codeFontSize,
                fontWeight: '500',
                color: theme.codeText,
              },
            ]}
          >
            {safeCode}
          </Text>
        );
      }

      case 'bold': {
        const boldStyle: TextStyle = { ...baseStyle, fontWeight: '600', color: theme.text1 };
        return (
          <Text key={key} style={boldStyle}>
            {renderTokens(tk.children, boldStyle, ctx, key)}
          </Text>
        );
      }

      case 'italic': {
        const italicStyle: TextStyle = { ...baseStyle, fontStyle: 'italic' };
        return (
          <Text key={key} style={italicStyle}>
            {renderTokens(tk.children, italicStyle, ctx, key)}
          </Text>
        );
      }

      case 'strike': {
        const strikeStyle: TextStyle = {
          ...baseStyle,
          textDecorationLine: 'line-through',
          color: theme.text3,
        };
        return (
          <Text key={key} style={strikeStyle}>
            {renderTokens(tk.children, strikeStyle, ctx, key)}
          </Text>
        );
      }

      case 'mention':
        return (
          <Text
            key={key}
            style={[
              baseStyle,
              {
                color: theme.accent,
                fontWeight: '600',
              },
            ]}
          >
            {tk.text}
          </Text>
        );

      case 'link': {
        const linkStyle: TextStyle = {
          ...baseStyle,
          color: theme.accent,
          textDecorationLine: 'underline',
        };
        return (
          <Text
            key={key}
            style={linkStyle}
            onPress={() => {
              if (/^https?:\/\//i.test(tk.href)) {
                void Linking.openURL(tk.href).catch(() => {});
              } else {
                openFilePreview(tk.href, { taskId, baseDir });
              }
            }}
          >
            {renderTokens(tk.label, linkStyle, ctx, key)}
          </Text>
        );
      }

      case 'file': {
        if (ctx.hideInlineImageTokens && tk.isImage) {
          return null;
        }
        // When a dedicated native Pressable preview pill is rendered right below this line,
        // display the inline reference cleanly as subtle monospace text so we don't duplicate
        // fake button chips or mislead Android users into tapping nested Text spans.
        if (ctx.hasFilePills && !tk.isImage) {
          return (
            <Text
              key={key}
              style={[
                baseStyle,
                {
                  fontFamily: MONO,
                  fontSize: Math.max(12, (baseStyle.fontSize || 14) - 0.7),
                  fontWeight: '500',
                  color: theme.codeText,
                },
              ]}
              onPress={() => {
                if (ctx.onFilePress && ctx.onFilePress(tk.path) === true) return;
                openFilePreview(tk.path, { title: tk.label, taskId, baseDir });
              }}
            >
              {tk.label}
            </Text>
          );
        }
        const prefix = tk.isHtml ? 'HTML · ' : tk.isImage ? '图 · ' : '↗ ';
        const fg = tk.isHtml ? theme.ok : theme.accent;
        return (
          <Text
            key={key}
            style={[
              baseStyle,
              {
                color: fg,
                fontWeight: '500',
                textDecorationLine: 'underline',
              },
            ]}
            onPress={() => {
              if (tk.isImage) {
                openImagePreview(tk.path, { title: tk.label, taskId, baseDir });
              } else {
                if (ctx.onFilePress && ctx.onFilePress(tk.path) === true) return;
                openFilePreview(tk.path, { title: tk.label, taskId, baseDir });
              }
            }}
          >
            {`${prefix}${tk.label}`}
          </Text>
        );
      }

      case 'image':
        if (ctx.hideInlineImageTokens) {
          return null;
        }
        return (
          <Text
            key={key}
            style={[
              baseStyle,
              {
                color: theme.accent,
                fontWeight: '500',
                textDecorationLine: 'underline',
              },
            ]}
            onPress={() => openImagePreview(tk.target, { title: tk.alt, taskId, baseDir })}
          >
            {`↗ ${tk.alt || '图片'}`}
          </Text>
        );
    }
  });
}

/**
 * Single-line / inline Markdown renderer (ideal for card titles, finding titles, checkpoint options).
 */
export function InlineMarkdownText({
  theme,
  content,
  style,
  taskId,
  numberOfLines,
  selectable = false,
}: {
  theme: ThemePalette;
  content?: string | null;
  style?: TextStyle;
  taskId?: string;
  numberOfLines?: number;
  selectable?: boolean;
}) {
  const { openFilePreview, openImagePreview } = usePreviewActions();
  const src = String(content || '');
  if (!src) return null;
  const baseStyle: TextStyle = { color: theme.text1, fontSize: 14, lineHeight: 20, ...style };
  const tokens = parseInlineTokens(src);
  const allowSelectable = selectable && (!hasInteractiveToken(tokens) || Platform.OS === 'ios');
  return (
    <Text style={baseStyle} numberOfLines={numberOfLines} selectable={allowSelectable}>
      {renderTokens(tokens, baseStyle, { theme, taskId, openFilePreview, openImagePreview }, 'in')}
    </Text>
  );
}

function RichLineWithImages({
  text,
  baseStyle,
  ctx,
  compact,
  textStyleExtra,
}: {
  text: string;
  baseStyle: TextStyle;
  ctx: InlineRenderContext;
  compact: boolean;
  textStyleExtra?: TextStyle;
}) {
  const tokens = parseInlineTokens(text, 0, ctx.streaming ? { skipCache: true } : undefined);
  const embeddedImgs: Array<{ alt: string; target: string; speculative?: boolean }> = [];
  collectImages(tokens, embeddedImgs);
  const actionableFiles: Array<{ label: string; path: string; isHtml: boolean }> = [];
  collectActionableFiles(tokens, actionableFiles, new Set());
  const allowSelectable = !hasInteractiveToken(tokens, ctx.resolveCodeFileRef) || Platform.OS === 'ios';

  const hideImagesInText = embeddedImgs.length > 0;
  const lineCtx: InlineRenderContext = {
    ...ctx,
    ...(actionableFiles.length > 0 ? { hasFilePills: true } : {}),
    ...(hideImagesInText ? { hideInlineImageTokens: true } : {}),
  };
  const showTextLine = !hideImagesInText || hasVisibleNonImageContent(tokens);

  return (
    <View style={{ flex: 1, gap: 6 }}>
      {showTextLine && (
        <Text style={[baseStyle, textStyleExtra]} selectable={allowSelectable}>
          {renderTokens(tokens, baseStyle, lineCtx, 'p')}
        </Text>
      )}
      {actionableFiles.length > 0 && (
        <View style={styles.fileChipList}>
          {actionableFiles.map((f, fi) => (
            <Pressable
              key={`${f.path}_${fi}`}
              onPress={() => {
                if (ctx.onFilePress && ctx.onFilePress(f.path) === true) return;
                ctx.openFilePreview(f.path, { title: f.label, taskId: ctx.taskId, baseDir: ctx.baseDir });
              }}
              style={({ pressed }) => [
                styles.fileActionPill,
                {
                  backgroundColor: f.isHtml ? ctx.theme.okSoft : ctx.theme.sub,
                  borderColor: f.isHtml ? ctx.theme.okBorder : ctx.theme.glassBorder,
                  opacity: pressed ? 0.78 : 1,
                },
              ]}
            >
              <Ionicons
                name={f.isHtml ? 'globe-outline' : 'document-text-outline'}
                size={13}
                color={f.isHtml ? ctx.theme.ok : ctx.theme.accent}
              />
              <Text
                style={{
                  color: ctx.theme.text1,
                  fontSize: 12.2,
                  fontWeight: '500',
                  flexShrink: 1,
                }}
                numberOfLines={1}
              >
                {f.label}
              </Text>
              <Text
                style={{
                  color: f.isHtml ? ctx.theme.ok : ctx.theme.accent,
                  fontSize: 11.2,
                  fontWeight: '600',
                }}
              >
                {f.isHtml ? '网页预览' : '预览'}
              </Text>
            </Pressable>
          ))}
        </View>
      )}
      {embeddedImgs.length > 0 && (
        <View style={{ gap: 8 }}>
          {embeddedImgs.map((im, i) => (
            <InlinePreviewImage
              key={`${im.target}_${i}`}
              theme={ctx.theme}
              target={im.target}
              alt={im.alt}
              taskId={ctx.taskId}
              baseDir={ctx.baseDir}
              compact={compact}
              speculative={im.speculative}
            />
          ))}
        </View>
      )}
    </View>
  );
}

function renderListItemRow(
  it: MarkdownListItem,
  ordered: boolean,
  idx: number,
  baseStyle: TextStyle,
  ctx: InlineRenderContext,
  compact: boolean,
  isSub = false,
): React.ReactNode {
  const { theme } = ctx;
  const lh = Number(baseStyle.lineHeight) || (compact ? 22.5 : 25);
  const fz = Number(baseStyle.fontSize) || (compact ? 13.5 : 14.5);
  const itemTextStyle: TextStyle = isSub
    ? { ...baseStyle, color: theme.text2 }
    : { ...baseStyle, color: theme.text1 };
  const dotSize = isSub ? 1.5 : 4.5;
  return (
    <View key={idx} style={{ gap: isSub ? 5 : 6 }}>
      <View style={[styles.listRow, isSub && styles.subListRow]}>
        {typeof it.checked === 'boolean' ? (
          <View style={[styles.listMarkerSlot, { height: lh }]}>
            <Ionicons
              name={it.checked ? 'checkbox' : 'square-outline'}
              size={15}
              color={it.checked ? theme.ok : theme.text3}
            />
          </View>
        ) : ordered && it.num ? (
          <Text
            style={[
              styles.listNum,
              {
                color: theme.text3,
                fontSize: Math.max(12, fz - 1),
                lineHeight: lh,
              },
            ]}
          >
            {it.num}.
          </Text>
        ) : (
          <View style={[styles.listMarkerSlot, { height: lh }]}>
            <View
              style={[
                isSub ? styles.subBulletDash : styles.bulletDot,
                {
                  backgroundColor: theme.text3,
                  opacity: isSub ? 0.72 : 0.85,
                  height: dotSize,
                },
              ]}
            />
          </View>
        )}
        <RichLineWithImages
          text={it.text}
          baseStyle={itemTextStyle}
          ctx={ctx}
          compact={compact}
          textStyleExtra={it.checked ? { color: theme.text1 } : undefined}
        />
      </View>
      {it.sub && it.sub.length > 0 && (
        <View style={styles.subListWrap}>
          {it.sub.map((s, si) => renderListItemRow(s, Boolean(s.num), si, baseStyle, ctx, compact, true))}
        </View>
      )}
    </View>
  );
}

function measureVisualUnits(raw: string): number {
  const plain = stripMarkdownPreview(raw).replace(/\s+/g, ' ').trim();
  let units = 0;
  for (let i = 0; i < plain.length; i++) {
    units += plain.charCodeAt(i) > 0x2e7f ? 1.72 : 1;
  }
  return units;
}

function computeWeightedTableWidths(
  headers: string[],
  rows: string[][],
  fontScale: number,
  targetViewportWidth: number,
): number[] {
  const colCount = headers.length;
  if (colCount === 0) return [];
  const scale = Math.max(0.85, Math.min(1.3, (Number(fontScale) || 100) / 100));

  const metrics = headers.map((h, ci) => {
    const headerUnits = measureVisualUnits(h);
    const bodyUnitsList: number[] = [];
    let maxBodyUnits = 0;
    for (let ri = 0; ri < rows.length; ri++) {
      const u = measureVisualUnits(rows[ri]?.[ci] || '');
      bodyUnitsList.push(u);
      if (u > maxBodyUnits) maxBodyUnits = u;
    }
    bodyUnitsList.sort((a, b) => a - b);
    const p80Units =
      bodyUnitsList.length > 0
        ? bodyUnitsList[Math.min(bodyUnitsList.length - 1, Math.floor(bodyUnitsList.length * 0.8))]
        : 0;
    const peak = Math.max(headerUnits, maxBodyUnits);
    const typical = Math.max(headerUnits, p80Units);
    const isCompact = peak <= 6.2;

    let base: number;
    if (isCompact) {
      base = Math.min(76, Math.max(52, Math.round(peak * 8.2 + 20)));
    } else if (peak <= 14) {
      base = Math.min(138, Math.max(80, Math.round(peak * 7.6 + 22)));
    } else if (peak <= 28) {
      const blended = typical * 0.55 + maxBodyUnits * 0.45;
      base = Math.min(216, Math.max(142, Math.round(blended * 6.8 + 26)));
    } else {
      const blended = typical * 0.5 + maxBodyUnits * 0.5;
      base = Math.min(258, Math.max(176, Math.round(blended * 5.8 + 30)));
    }
    const headerFloor = Math.min(132, Math.max(50, Math.round(headerUnits * 8.0 + 18)));
    return {
      width: Math.round(Math.max(base, headerFloor) * scale),
      peak,
      isCompact,
    };
  });

  const sum = metrics.reduce((acc, m) => acc + m.width, 0);
  if (sum > 0 && sum < targetViewportWidth) {
    const extra = targetViewportWidth - sum;
    const weights = metrics.map(m => (m.isCompact ? 0.25 : Math.max(1, m.peak)));
    const totalWeight = weights.reduce((a, b) => a + b, 0) || 1;
    let distributed = 0;
    return metrics.map((m, i) => {
      if (i === metrics.length - 1) {
        return m.width + (extra - distributed);
      }
      const add = Math.floor((weights[i] / totalWeight) * extra);
      distributed += add;
      return m.width + add;
    });
  }
  return metrics.map(m => m.width);
}

const MarkdownTableBlock = React.memo(function MarkdownTableBlock({
  headers,
  rows,
  blockIdx,
  ctx,
  compact,
}: {
  headers: string[];
  rows: string[][];
  blockIdx: number;
  ctx: InlineRenderContext;
  compact: boolean;
}) {
  const { theme, taskId } = ctx;
  const [viewportWidth, setViewportWidth] = useState(0);
  const [scrolledToEnd, setScrolledToEnd] = useState(false);

  const fallbackMinWidth = compact ? 304 : 336;
  const targetWidth = viewportWidth > 0 ? viewportWidth : fallbackMinWidth;
  const fontScale = getGlobalTypography().fontScale;
  const colWidths = React.useMemo(
    () => computeWeightedTableWidths(headers, rows, fontScale, targetWidth),
    [headers, rows, fontScale, targetWidth],
  );
  const totalWidth = colWidths.reduce((a, w) => a + w, 0);
  const isOverflowing = totalWidth > targetWidth + 2;

  const headCellStyle: TextStyle = { color: theme.text1, fontSize: 12.5, lineHeight: 18, fontWeight: '700' };
  const bodyCellStyle: TextStyle = { color: theme.text2, fontSize: 12.5, lineHeight: 19 };
  const fadeBg = theme.modalBg || theme.bg;

  return (
    <View
      style={styles.tableOuter}
      onLayout={e => {
        const w = Math.floor(e.nativeEvent.layout.width);
        if (w > 40 && Math.abs(w - viewportWidth) > 2) {
          setViewportWidth(w);
        }
      }}
    >
      <View style={[styles.tableBox, { borderColor: theme.border, backgroundColor: theme.codeBlockBg }]}>
        <ScrollView
          horizontal
          nestedScrollEnabled
          showsHorizontalScrollIndicator={isOverflowing}
          scrollEventThrottle={32}
          onScroll={e => {
            if (!isOverflowing) return;
            const { contentOffset, layoutMeasurement, contentSize } = e.nativeEvent;
            const atEnd = contentOffset.x + layoutMeasurement.width >= contentSize.width - 8;
            if (atEnd !== scrolledToEnd) setScrolledToEnd(atEnd);
          }}
          contentContainerStyle={{ flexGrow: 1 }}
        >
          <View style={{ width: totalWidth, minWidth: '100%' }}>
            {/* Header Row — exact synchronized column widths */}
            <View style={[styles.tableRow, { backgroundColor: theme.sub }]}>
              {headers.map((h, hi) => (
                <View
                  key={hi}
                  style={[
                    styles.tableCell,
                    {
                      width: colWidths[hi],
                      borderLeftWidth: hi > 0 ? StyleSheet.hairlineWidth : 0,
                      borderLeftColor: theme.border,
                    },
                  ]}
                >
                  <Text style={headCellStyle} selectable>
                    {renderTokens(
                      parseInlineTokens(h, 0, ctx.streaming ? { skipCache: true } : undefined),
                      headCellStyle,
                      ctx,
                      `th_${blockIdx}_${hi}`,
                    )}
                  </Text>
                </View>
              ))}
            </View>
            {/* Body Rows — exact synchronized column widths + crisp column dividers */}
            {rows.map((r, ri) => (
              <View
                key={ri}
                style={[
                  styles.tableRow,
                  {
                    borderTopColor: theme.border,
                    borderTopWidth: StyleSheet.hairlineWidth,
                    backgroundColor: ri % 2 === 1 ? theme.sub : 'transparent',
                  },
                ]}
              >
                {headers.map((_, ci) => {
                  const cellTokens = parseInlineTokens(
                    r[ci] || '',
                    0,
                    ctx.streaming ? { skipCache: true } : undefined,
                  );
                  const cellImgs: Array<{ alt: string; target: string; speculative?: boolean }> = [];
                  collectImages(cellTokens, cellImgs);
                  return (
                    <View
                      key={ci}
                      style={[
                        styles.tableCell,
                        {
                          width: colWidths[ci],
                          borderLeftWidth: ci > 0 ? StyleSheet.hairlineWidth : 0,
                          borderLeftColor: theme.border,
                          gap: 6,
                        },
                      ]}
                    >
                      <Text
                        style={bodyCellStyle}
                        selectable={!hasInteractiveToken(cellTokens) || Platform.OS === 'ios'}
                      >
                        {renderTokens(cellTokens, bodyCellStyle, ctx, `td_${blockIdx}_${ri}_${ci}`)}
                      </Text>
                      {cellImgs.map((im, ii) => (
                        <InlinePreviewImage
                          key={`${im.target}_${ii}`}
                          theme={theme}
                          target={im.target}
                          alt={im.alt}
                          taskId={taskId}
                          baseDir={ctx.baseDir}
                          compact
                          speculative={im.speculative}
                        />
                      ))}
                    </View>
                  );
                })}
              </View>
            ))}
          </View>
        </ScrollView>
        {isOverflowing && !scrolledToEnd && (
          <LinearGradient
            pointerEvents="none"
            colors={['transparent', fadeBg]}
            start={{ x: 0, y: 0.5 }}
            end={{ x: 1, y: 0.5 }}
            style={styles.tableRightFade}
          />
        )}
      </View>
      {isOverflowing && (
        <View style={styles.tableHintRow}>
          <Ionicons name="swap-horizontal-outline" size={12} color={theme.text3} />
          <Text style={[styles.tableHintTxt, { color: theme.text3 }]}>左右滑动查看完整表格</Text>
        </View>
      )}
    </View>
  );
});

function renderBlockList(
  blocks: MarkdownBlock[],
  baseText: TextStyle,
  ctx: InlineRenderContext,
  openHtmlPreview: (html: string, title?: string) => void,
  compact: boolean,
): React.ReactNode[] {
  const { theme, taskId } = ctx;
  return blocks.map((b, idx) => {
    if (b.type === 'hr') {
      return <View key={idx} style={[styles.hr, { backgroundColor: theme.border }]} />;
    }

    if (b.type === 'heading') {
      const sz =
        b.level === 1
          ? compact ? 17.5 : 19.5
          : b.level === 2
            ? compact ? 16 : 17
            : b.level === 3
              ? compact ? 15 : 15.5
              : 14.5;
      const topGap = idx === 0 ? 0 : b.level <= 2 ? (compact ? 10 : 18) : compact ? 8 : 14;
      const headStyle: TextStyle = {
        color: theme.text1,
        fontSize: sz,
        fontWeight: b.level <= 2 ? '700' : '600',
        lineHeight: sz + 8,
      };
      const showRule = !compact && b.level <= 2;
      return (
        <View
          key={idx}
          style={[
            { marginTop: topGap },
            showRule && {
              paddingBottom: 6,
              marginBottom: 2,
              borderBottomWidth: StyleSheet.hairlineWidth,
              borderBottomColor: theme.border,
            },
          ]}
        >
          <Text style={[styles.heading, headStyle]} selectable>
            {renderTokens(
              parseInlineTokens(b.text, 0, ctx.streaming ? { skipCache: true } : undefined),
              headStyle,
              ctx,
              `h${idx}`,
            )}
          </Text>
        </View>
      );
    }

    if (b.type === 'image') {
      return (
        <InlinePreviewImage
          key={idx}
          theme={theme}
          target={b.target}
          alt={b.alt}
          taskId={taskId}
          baseDir={ctx.baseDir}
          compact={compact}
        />
      );
    }

    if (b.type === 'code') {
      const lowLang = b.lang.toLowerCase();
      if (lowLang === 'mermaid') {
        return <MermaidBlock key={idx} theme={theme} code={b.code} compact={compact} />;
      }
      const isDiff = lowLang === 'diff' || lowLang === 'patch';
      const isHtmlCode = lowLang === 'html' || lowLang === 'htm' || lowLang === 'svg';
      return (
        <View
          key={idx}
          style={[
            styles.codeCard,
            {
              backgroundColor: theme.codeBlockBg,
              borderColor: theme.border,
            },
          ]}
        >
          <CodeBlockHeader
            lang={b.lang}
            code={b.code}
            theme={theme}
            isHtmlCode={isHtmlCode}
            lowLang={lowLang}
            openHtmlPreview={openHtmlPreview}
          />
          {isDiff ? (
            <DiffCodeBlock code={b.code} theme={theme} />
          ) : (
            <HighlightedCodeBody code={b.code} lang={b.lang} theme={theme} />
          )}
        </View>
      );
    }

    if (b.type === 'quote') {
      const qSize = compact ? 13 : 13.8;
      const qLH = compact ? 21.5 : 23.5;
      return (
        <View
          key={idx}
          style={[
            styles.quoteBox,
            {
              borderLeftColor: theme.accentBorder,
              backgroundColor: theme.sub,
            },
          ]}
        >
          <View style={{ gap: 8 }}>
            {renderBlockList(
              b.blocks,
              { ...baseText, fontSize: qSize, lineHeight: qLH, color: theme.text1 },
              ctx,
              openHtmlPreview,
              true,
            )}
          </View>
        </View>
      );
    }

    if (b.type === 'list') {
      return (
        <View key={idx} style={styles.listBox}>
          {b.items.map((it, li) => renderListItemRow(it, b.ordered, li, baseText, ctx, compact, false))}
        </View>
      );
    }

    if (b.type === 'table') {
      return (
        <MarkdownTableBlock
          key={idx}
          headers={b.headers}
          rows={b.rows}
          blockIdx={idx}
          ctx={ctx}
          compact={compact}
        />
      );
    }

    return (
      <View key={idx} style={{ flexDirection: 'row' }}>
        <RichLineWithImages text={b.text} baseStyle={baseText} ctx={ctx} compact={compact} />
      </View>
    );
  });
}

export const MarkdownView = React.memo(function MarkdownView({
  theme,
  content,
  compact = false,
  streaming = false,
  taskId,
  baseDir,
  onFilePress,
  resolveCodeFileRef,
}: MarkdownViewProps) {
  const { openFilePreview, openImagePreview, openHtmlPreview, defaultTaskId } = usePreviewActions();
  const rawStr = String(content || '');
  const src = rawStr.trim() ? rawStr.replace(/^(?:[ \t]*\n)+/, '').trimEnd() : '';
  const blocks = React.useMemo(
    () => (src ? parseMarkdownBlocks(src, streaming ? { skipCache: true } : undefined) : []),
    [src, streaming],
  );
  const resolvedTaskId = taskId || defaultTaskId;
  const ctx = React.useMemo<InlineRenderContext>(
    () => ({
      theme,
      taskId: resolvedTaskId,
      baseDir,
      streaming,
      onFilePress,
      resolveCodeFileRef,
      openFilePreview,
      openImagePreview,
    }),
    [theme, resolvedTaskId, baseDir, streaming, onFilePress, resolveCodeFileRef, openFilePreview, openImagePreview],
  );
  if (!src) return null;

  const bodySize = compact ? 13.5 : 14.5;
  const bodyLH = compact ? 22.5 : 25;
  const baseText: TextStyle = { color: theme.text1, fontSize: bodySize, lineHeight: bodyLH };

  return (
    <View style={[styles.wrap, compact && { gap: 7 }]}>
      {renderBlockList(blocks, baseText, ctx, openHtmlPreview, compact)}
    </View>
  );
});

const styles = StyleSheet.create({
  wrap: { gap: 12 },
  hr: { height: StyleSheet.hairlineWidth, marginVertical: 8 },
  heading: { fontWeight: '600', letterSpacing: -0.15 },
  codeCard: {
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    overflow: 'hidden',
  },
  codeHead: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 11,
    paddingVertical: 5,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  codeHeadActions: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
  },
  codeLang: {
    fontSize: 11,
    fontWeight: '600',
    fontFamily: MONO,
    textTransform: 'lowercase',
  },
  previewHtmlPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 8,
    paddingVertical: 3,
    borderRadius: RADIUS.pill,
  },
  copyCodePill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 8,
    paddingVertical: 3,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  codeBody: { padding: 12 },
  codeTxt: {
    fontFamily: MONO,
    fontSize: 12,
    lineHeight: 18,
  },
  diffExpandBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 5,
    paddingVertical: 8,
    paddingHorizontal: 12,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  quoteBox: {
    borderLeftWidth: 2.5,
    borderTopLeftRadius: 2,
    borderBottomLeftRadius: 2,
    borderTopRightRadius: RADIUS.md,
    borderBottomRightRadius: RADIUS.md,
    paddingHorizontal: 14,
    paddingVertical: 11,
  },
  listBox: { gap: 8 },
  listRow: { flexDirection: 'row', alignItems: 'flex-start', gap: 7 },
  subListWrap: { paddingLeft: 18, gap: 6 },
  subListRow: { gap: 6 },
  listMarkerSlot: { width: 18, alignItems: 'center', justifyContent: 'center', flexShrink: 0 },
  bulletDot: { width: 4.5, height: 4.5, borderRadius: 2.25 },
  subBulletDash: { width: 6, height: 1.5, borderRadius: 1 },
  listNum: {
    fontFamily: MONO,
    fontWeight: '600',
    minWidth: 18,
    textAlign: 'left',
    fontVariant: ['tabular-nums'],
    flexShrink: 0,
  },
  tableOuter: { gap: 4 },
  tableBox: {
    position: 'relative',
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    overflow: 'hidden',
  },
  tableRightFade: {
    position: 'absolute',
    top: 0,
    right: 0,
    bottom: 0,
    width: 24,
  },
  tableHintRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'flex-end',
    gap: 4,
    paddingHorizontal: 2,
  },
  tableHintTxt: {
    fontSize: 11,
    fontWeight: '500',
  },
  tableRow: { flexDirection: 'row', alignItems: 'stretch' },
  tableCell: {
    flexShrink: 0,
    flexGrow: 0,
    paddingHorizontal: 9,
    paddingVertical: 8,
    justifyContent: 'flex-start',
  },
  imgCard: {
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    overflow: 'hidden',
  },
  imgView: {
    width: '100%',
    height: 200,
    backgroundColor: 'rgba(0,0,0,0.06)',
  },
  imgPlaceholder: {
    height: 120,
    alignItems: 'center',
    justifyContent: 'center',
    padding: 12,
  },
  imgBar: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 10,
    paddingVertical: 6,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  imgCap: {
    flex: 1,
    fontSize: 11.5,
    fontWeight: '500',
  },
  fileChipList: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    gap: 6,
    marginTop: 2,
  },
  fileActionPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 10,
    paddingVertical: 5.5,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    maxWidth: '100%',
  },
});
