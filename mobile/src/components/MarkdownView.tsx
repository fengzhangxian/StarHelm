import React, { useEffect, useRef, useState } from 'react';
import {
  ActivityIndicator,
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
import { Ionicons } from '@expo/vector-icons';
import { usePreviewActions } from '../context/PreviewContext';
import { MermaidBlock } from './MermaidBlock';
import {
  computeTableColumnWidths,
  parseInlineTokens,
  parseMarkdownBlocks,
  stripMarkdownPreview,
  type InlineToken,
  type MarkdownBlock,
  type MarkdownListItem,
} from '../utils/markdownParser';
import { RADIUS, type ThemePalette } from '../theme';
import { getGlobalTypography } from '../typography';

export { stripMarkdownPreview };

export const DIFF_INITIAL_LINE_CAP = 160;
export const DIFF_PAGE_STEP = 150;

const DiffCodeBlock = React.memo(function DiffCodeBlock({
  code,
  theme,
}: {
  code: string;
  theme: ThemePalette;
}) {
  const [visibleCount, setVisibleCount] = useState(DIFF_INITIAL_LINE_CAP);
  useEffect(() => {
    setVisibleCount(DIFF_INITIAL_LINE_CAP);
  }, [code]);
  const lines = React.useMemo(() => code.split('\n'), [code]);
  const hiddenCount = Math.max(0, lines.length - visibleCount);
  const visibleLines = hiddenCount > 0 ? lines.slice(0, visibleCount) : lines;

  return (
    <>
      <ScrollView horizontal showsHorizontalScrollIndicator={false}>
        <View style={styles.codeBody}>
          {visibleLines.map((ln, li) => {
            const isAdd = ln.startsWith('+') && !ln.startsWith('+++');
            const isDel = ln.startsWith('-') && !ln.startsWith('---');
            const isHunk = ln.startsWith('@@');
            return (
              <Text
                key={li}
                style={[
                  styles.codeTxt,
                  {
                    color: isAdd
                      ? theme.ok
                      : isDel
                        ? theme.err
                        : isHunk
                          ? theme.accent
                          : theme.text2,
                    backgroundColor: isAdd
                      ? theme.okSoft
                      : isDel
                        ? theme.errSoft
                        : 'transparent',
                  },
                ]}
                selectable
              >
                {ln || ' '}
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

interface MarkdownViewProps {
  theme: ThemePalette;
  content?: string | null;
  compact?: boolean;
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
        if (matchedRef && ctx.onFilePress) {
          return (
            <Text
              key={key}
              style={[
                baseStyle,
                {
                  fontFamily: MONO,
                  fontSize: Math.max(10.5, (baseStyle.fontSize || 14) - 1.5),
                  color: theme.accent,
                  backgroundColor: theme.accentSoft,
                  textDecorationLine: 'underline',
                },
              ]}
              onPress={() => {
                ctx.onFilePress?.(matchedRef);
              }}
            >
              {`\u200A${safeCode}\u200A`}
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
                fontSize: Math.max(10.5, (baseStyle.fontSize || 14) - 1.5),
                color: theme.codeText,
                backgroundColor: theme.codeBg,
              },
            ]}
          >
            {`\u200A${safeCode}\u200A`}
          </Text>
        );
      }

      case 'bold': {
        const boldStyle: TextStyle = { ...baseStyle, fontWeight: '700', color: theme.text1 };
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
                color: theme.mentionText,
                fontWeight: '600',
                backgroundColor: theme.mentionBg,
              },
            ]}
          >
            {` ${tk.text} `}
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
                  fontSize: Math.max(11, (baseStyle.fontSize || 14) - 1),
                  color: theme.text2,
                  backgroundColor: theme.codeBg,
                },
              ]}
              onPress={() => {
                if (ctx.onFilePress && ctx.onFilePress(tk.path) === true) return;
                openFilePreview(tk.path, { title: tk.label, taskId, baseDir });
              }}
            >
              {`\u200A${tk.label}\u200A`}
            </Text>
          );
        }
        const prefix = tk.isHtml ? 'HTML · ' : tk.isImage ? '图 · ' : '↗ ';
        const bg = tk.isHtml ? theme.okSoft : theme.codeBg;
        const fg = tk.isHtml ? theme.ok : theme.accent;
        return (
          <Text
            key={key}
            style={[
              baseStyle,
              {
                color: fg,
                backgroundColor: bg,
                fontWeight: '500',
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
            {`\u00A0${prefix}${tk.label}\u00A0`}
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
                backgroundColor: theme.codeBg,
                fontWeight: '500',
              },
            ]}
            onPress={() => openImagePreview(tk.target, { title: tk.alt, taskId, baseDir })}
          >
            {` ↗ ${tk.alt || '图片'} `}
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
  return (
    <Text style={baseStyle} numberOfLines={numberOfLines} selectable={selectable}>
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
  const tokens = parseInlineTokens(text);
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
                  backgroundColor: f.isHtml ? ctx.theme.okSoft : ctx.theme.accentSoft,
                  borderColor: f.isHtml ? ctx.theme.okBorder : ctx.theme.accentBorder,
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
                  fontSize: 12,
                  fontWeight: '600',
                  flexShrink: 1,
                }}
                numberOfLines={1}
              >
                {f.label}
              </Text>
              <Text
                style={{
                  color: f.isHtml ? ctx.theme.ok : ctx.theme.accent,
                  fontSize: 11,
                  fontWeight: '700',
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
  const itemTextStyle: TextStyle = isSub
    ? { ...baseStyle, color: theme.text2 }
    : { ...baseStyle, color: theme.text1 };
  return (
    <View key={idx} style={{ gap: isSub ? 5 : 6 }}>
      <View style={[styles.listRow, isSub && styles.subListRow]}>
        {typeof it.checked === 'boolean' ? (
          <Ionicons
            name={it.checked ? 'checkbox' : 'square-outline'}
            size={15}
            color={it.checked ? theme.ok : theme.text3}
            style={{ marginTop: 3 }}
          />
        ) : ordered && it.num ? (
          <Text style={[styles.listNum, { color: theme.accent }]}>{it.num}.</Text>
        ) : (
          <View
            style={[
              isSub ? styles.subBulletDot : styles.bulletDot,
              { backgroundColor: isSub ? theme.text3 : theme.accent },
            ]}
          />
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
          ? compact ? 17 : 19
          : b.level === 2
            ? compact ? 15.5 : 16.5
            : b.level === 3
              ? compact ? 14.5 : 15
              : 14;
      const topGap = idx === 0 ? 0 : b.level <= 2 ? (compact ? 8 : 14) : compact ? 6 : 10;
      const headStyle: TextStyle = { color: theme.text1, fontSize: sz, fontWeight: '700', lineHeight: sz + 8 };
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
            {renderTokens(parseInlineTokens(b.text), headStyle, ctx, `h${idx}`)}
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
      const isDiff = lowLang === 'diff';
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
          {(b.lang || isHtmlCode) && (
            <View style={[styles.codeHead, { borderBottomColor: theme.border }]}>
              <Text style={[styles.codeLang, { color: theme.text3 }]}>{b.lang || 'code'}</Text>
              {isHtmlCode && (
                <Pressable
                  onPress={() => openHtmlPreview(b.code, lowLang === 'svg' ? 'SVG 预览' : 'HTML 预览')}
                  style={[styles.previewHtmlPill, { backgroundColor: theme.okSoft }]}
                  hitSlop={6}
                >
                  <Ionicons name="globe-outline" size={12} color={theme.ok} />
                  <Text style={{ color: theme.ok, fontSize: 11, fontWeight: '700' }}>预览网页</Text>
                </Pressable>
              )}
            </View>
          )}
          {isDiff ? (
            <DiffCodeBlock code={b.code} theme={theme} />
          ) : (
            <ScrollView horizontal showsHorizontalScrollIndicator={false}>
              <View style={styles.codeBody}>
                <Text
                  style={[
                    styles.codeTxt,
                    { color: theme.codeBlockText },
                  ]}
                  selectable
                >
                  {b.code}
                </Text>
              </View>
            </ScrollView>
          )}
        </View>
      );
    }

    if (b.type === 'quote') {
      return (
        <View
          key={idx}
          style={[
            styles.quoteBox,
            {
              borderLeftColor: theme.accent,
              backgroundColor: theme.accentSoft,
            },
          ]}
        >
          <View style={{ gap: 6 }}>
            {renderBlockList(
              b.blocks,
              { ...baseText, color: theme.text1 },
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
      const headCellStyle: TextStyle = { color: theme.text1, fontSize: 12.5, lineHeight: 18, fontWeight: '700' };
      const bodyCellStyle: TextStyle = { color: theme.text2, fontSize: 12.5, lineHeight: 19 };
      const rawColWidths = computeTableColumnWidths(b.headers, b.rows, getGlobalTypography().fontScale);
      const rawTotal = rawColWidths.reduce((a, w) => a + w, 0);
      const minTableWidth = compact ? 320 : 352;
      const colWidths =
        rawTotal > 0 && rawTotal < minTableWidth
          ? rawColWidths.map((w, i) =>
              i === rawColWidths.length - 1
                ? minTableWidth -
                  rawColWidths
                    .slice(0, -1)
                    .reduce((acc, cw) => acc + Math.floor((cw / rawTotal) * minTableWidth), 0)
                : Math.floor((w / rawTotal) * minTableWidth),
            )
          : rawColWidths;
      const totalWidth = colWidths.reduce((a, w) => a + w, 0);
      return (
        <ScrollView
          key={idx}
          horizontal
          nestedScrollEnabled
          showsHorizontalScrollIndicator={totalWidth > minTableWidth}
          contentContainerStyle={{ flexGrow: 1 }}
          style={[styles.tableScroll, { borderColor: theme.border, backgroundColor: theme.codeBlockBg }]}
        >
          <View style={{ width: totalWidth, minWidth: '100%' }}>
            {/* Header Row — exact synchronized column widths */}
            <View style={[styles.tableRow, { backgroundColor: theme.sub }]}>
              {b.headers.map((h, hi) => (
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
                    {renderTokens(parseInlineTokens(h), headCellStyle, ctx, `th_${idx}_${hi}`)}
                  </Text>
                </View>
              ))}
            </View>
            {/* Body Rows — exact synchronized column widths + crisp column dividers */}
            {b.rows.map((r, ri) => (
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
                {b.headers.map((_, ci) => {
                  const cellTokens = parseInlineTokens(r[ci] || '');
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
                        {renderTokens(cellTokens, bodyCellStyle, ctx, `td_${idx}_${ri}_${ci}`)}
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
  taskId,
  baseDir,
  onFilePress,
  resolveCodeFileRef,
}: MarkdownViewProps) {
  const { openFilePreview, openImagePreview, openHtmlPreview, defaultTaskId } = usePreviewActions();
  const src = String(content || '').trim();
  const blocks = React.useMemo(() => (src ? parseMarkdownBlocks(src) : []), [src]);
  if (!src) return null;

  const bodySize = compact ? 13 : 14;
  const bodyLH = compact ? 22 : 24.5;
  const baseText: TextStyle = { color: theme.text2, fontSize: bodySize, lineHeight: bodyLH };
  const ctx: InlineRenderContext = {
    theme,
    taskId: taskId || defaultTaskId,
    baseDir,
    onFilePress,
    resolveCodeFileRef,
    openFilePreview,
    openImagePreview,
  };

  return (
    <View style={[styles.wrap, compact && { gap: 7 }]}>
      {renderBlockList(blocks, baseText, ctx, openHtmlPreview, compact)}
    </View>
  );
});

const styles = StyleSheet.create({
  wrap: { gap: 11 },
  hr: { height: StyleSheet.hairlineWidth, marginVertical: 6 },
  heading: { fontWeight: '700', letterSpacing: -0.2 },
  codeCard: {
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    overflow: 'hidden',
  },
  codeHead: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 12,
    paddingVertical: 5,
    borderBottomWidth: StyleSheet.hairlineWidth,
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
    borderLeftWidth: 3,
    borderRadius: RADIUS.sm,
    paddingHorizontal: 12,
    paddingVertical: 9,
  },
  listBox: { gap: 7 },
  listRow: { flexDirection: 'row', alignItems: 'flex-start', gap: 6 },
  subListWrap: { paddingLeft: 8, gap: 5 },
  subListRow: { gap: 5 },
  bulletDot: { width: 5, height: 5, borderRadius: 2.5, marginTop: 9.5 },
  subBulletDot: { width: 3.5, height: 3.5, borderRadius: 2, marginTop: 10 },
  listNum: { fontSize: 12.5, fontWeight: '700', minWidth: 14, marginTop: 1, fontVariant: ['tabular-nums'] },
  tableScroll: { borderRadius: RADIUS.md, borderWidth: StyleSheet.hairlineWidth, overflow: 'hidden' },
  tableRow: { flexDirection: 'row', alignItems: 'stretch' },
  tableCell: {
    flexShrink: 0,
    flexGrow: 0,
    paddingHorizontal: 10,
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
  },
  fileActionPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 10,
    paddingVertical: 6,
    borderRadius: RADIUS.pill,
    maxWidth: '100%',
  },
});
