import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  ActivityIndicator,
  Alert,
  Animated,
  Clipboard,
  FlatList,
  type GestureResponderEvent,
  Image,
  Platform,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  useWindowDimensions,
  View,
} from 'react-native';
import { SafeAreaView, useSafeAreaInsets } from 'react-native-safe-area-context';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { usePreview } from '../context/PreviewContext';
import { OverlayPortal } from '../context/OverlayPortalContext';
import { GlassSurface } from './LiquidGlass';
import { MarkdownView } from './MarkdownView';
import { MermaidBlock } from './MermaidBlock';
import { DiffCodeView } from './AgentOutputView';
import { formatFileSize, getParentDir } from '../utils/fileRef';
import { savePreviewPayloadLocally, sharePreviewPayload } from '../utils/exportFile';
import {
  createCodeHighlighter,
  detectCodeLangFromPath,
  getSyntaxTokenColor,
  type SyntaxSpan,
} from '../utils/syntaxHighlight';
import {
  clampImagePan,
  computeDoubleTapTransform,
  computePinchTransform,
  getTouchDistance,
  getTouchMidpoint,
  type PinchAnchor,
} from '../utils/imageGesture';
import { RADIUS, type ThemePalette } from '../theme';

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
  scalesPageToFit?: boolean;
  setBuiltInZoomControls?: boolean;
  setDisplayZoomControls?: boolean;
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
    return `<!doctype html><html><head><meta charset="utf-8"/><meta name="viewport" content="width=device-width,initial-scale=1"/><style>html,body{margin:0;padding:12px;background:${safeBg};color:#888;font-family:sans-serif;font-size:13px;display:flex;align-items:center;justify-content:center;min-height:100vh;box-sizing:border-box}</style></head><body><span>不支持预览该图片地址</span></body></html>`;
  }
  const safeSrc = escapeHtmlAttr(trimmed);
  return `<!doctype html><html><head><meta charset="utf-8"/><meta name="viewport" content="width=device-width,initial-scale=1,maximum-scale=5,user-scalable=yes"/><style>html,body{margin:0;padding:12px;background:${safeBg};display:flex;align-items:center;justify-content:center;min-height:100vh;box-sizing:border-box}img{max-width:100%;height:auto;display:block}</style></head><body><img src="${safeSrc}" alt="SVG"/></body></html>`;
}

function injectResponsiveViewport(html: string): string {
  const src = String(html || '');
  if (/<meta[^>]+name=["']viewport["']/i.test(src)) return src;
  const vp = '<meta name="viewport" content="width=device-width, initial-scale=1.0, maximum-scale=5.0" />';
  if (/<head[^>]*>/i.test(src)) {
    return src.replace(/<head([^>]*)>/i, `<head$1>${vp}`);
  }
  if (/<html[^>]*>/i.test(src)) {
    return src.replace(/<html([^>]*)>/i, `<html$1><head>${vp}</head>`);
  }
  return `<!doctype html><html><head><meta charset="utf-8" />${vp}<style>body{font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;margin:14px;line-height:1.6;}</style></head><body>${src}</body></html>`;
}

/**
 * Native 60fps Gesture Image Viewer:
 * - Two-finger focal-point pinch zoom (1x – 6x) + simultaneous two-finger pan
 * - Seamless 2-finger -> 1-finger handoff without jumping or freezing
 * - One-finger pan with edge spring-back when zoomed
 * - Double-tap focal zoom (1x <-> 2.5x right where you tap)
 * - Smooth 90° rotation + 1-tap reset
 *
 * Uses direct multi-touch events (`onTouchStart`/`onTouchMove`/`onTouchEnd`) + `pointerEvents="none"`
 * on child views so Android RN Fabric never drops `onResponderMove` events on child `<Image>` hits.
 */
function InteractiveImageCanvas({
  uri,
  rotationDeg,
  resetSignal,
  zoomAction,
  onTransformDirty,
  onScaleChange,
  onImageError,
}: {
  uri: string;
  rotationDeg: number;
  resetSignal: number;
  zoomAction?: { seq: number; factor: number };
  onTransformDirty: (dirty: boolean) => void;
  onScaleChange?: (scale: number) => void;
  onImageError?: () => void;
}) {
  const win = useWindowDimensions();
  const baseW = win.width;
  const baseH = Math.max(320, win.height - 170);

  const stageSizeRef = useRef({
    w: baseW,
    h: baseH,
  });
  const rotationDegRef = useRef(rotationDeg);
  rotationDegRef.current = rotationDeg;

  const scaleAnim = useRef(new Animated.Value(1)).current;
  const txAnim = useRef(new Animated.Value(0)).current;
  const tyAnim = useRef(new Animated.Value(0)).current;
  const rotAnim = useRef(new Animated.Value(0)).current;

  const stateRef = useRef<{
    scale: number;
    tx: number;
    ty: number;
    pinchAnchor: PinchAnchor | null;
    panStartX: number;
    panStartY: number;
    panStartTx: number;
    panStartTy: number;
    tapLocalX: number;
    tapLocalY: number;
    lastTapAt: number;
    wasMultiTouch: boolean;
    moved: boolean;
    lastDirty: boolean;
    lastReportedPct: number;
  }>({
    scale: 1,
    tx: 0,
    ty: 0,
    pinchAnchor: null,
    panStartX: 0,
    panStartY: 0,
    panStartTx: 0,
    panStartTy: 0,
    tapLocalX: 0,
    tapLocalY: 0,
    lastTapAt: 0,
    wasMultiTouch: false,
    moved: false,
    lastDirty: false,
    lastReportedPct: 100,
  });

  const notifyDirty = useCallback(
    (dirty: boolean) => {
      if (stateRef.current.lastDirty !== dirty) {
        stateRef.current.lastDirty = dirty;
        onTransformDirty(dirty);
      }
    },
    [onTransformDirty],
  );

  const springTo = useCallback(
    (scale: number, tx: number, ty: number) => {
      stateRef.current.scale = scale;
      stateRef.current.tx = tx;
      stateRef.current.ty = ty;
      stateRef.current.lastReportedPct = Math.round(scale * 100);
      Animated.parallel([
        Animated.spring(scaleAnim, { toValue: scale, useNativeDriver: true, speed: 26, bounciness: 3 }),
        Animated.spring(txAnim, { toValue: tx, useNativeDriver: true, speed: 26, bounciness: 3 }),
        Animated.spring(tyAnim, { toValue: ty, useNativeDriver: true, speed: 26, bounciness: 3 }),
      ]).start();
      onScaleChange?.(scale);
      notifyDirty(Math.abs(scale - 1) > 0.04 || Math.abs(tx) > 4 || Math.abs(ty) > 4);
    },
    [scaleAnim, txAnim, tyAnim, notifyDirty, onScaleChange],
  );

  useEffect(() => {
    if (!zoomAction || zoomAction.seq === 0) return;
    const st = stateRef.current;
    const { w, h } = getStageMetrics();
    const nextScale = Math.max(0.5, Math.min(6, st.scale * zoomAction.factor));
    const settled =
      nextScale <= 1.02
        ? { tx: 0, ty: 0 }
        : clampImagePan(st.tx, st.ty, nextScale, w, h, 0, rotationDegRef.current);
    springTo(nextScale, settled.tx, settled.ty);
  }, [zoomAction?.seq, zoomAction?.factor, springTo]);

  useEffect(() => {
    Animated.spring(rotAnim, {
      toValue: rotationDeg,
      useNativeDriver: true,
      speed: 24,
      bounciness: 3,
    }).start();
  }, [rotationDeg, rotAnim]);

  useEffect(() => {
    if (resetSignal === 0) return;
    stateRef.current.pinchAnchor = null;
    springTo(1, 0, 0);
  }, [resetSignal, springTo]);

  useEffect(() => {
    stateRef.current.scale = 1;
    stateRef.current.tx = 0;
    stateRef.current.ty = 0;
    stateRef.current.pinchAnchor = null;
    stateRef.current.lastReportedPct = 100;
    scaleAnim.setValue(1);
    txAnim.setValue(0);
    tyAnim.setValue(0);
    notifyDirty(false);
    onScaleChange?.(1);
  }, [uri, scaleAnim, txAnim, tyAnim, notifyDirty, onScaleChange]);

  const toLocalPoint = (t: { locationX?: number; locationY?: number; pageX: number; pageY: number }) => ({
    pageX: typeof t.locationX === 'number' && Number.isFinite(t.locationX) ? t.locationX : t.pageX,
    pageY: typeof t.locationY === 'number' && Number.isFinite(t.locationY) ? t.locationY : t.pageY,
  });

  const getStageMetrics = () => {
    const w = stageSizeRef.current.w || baseW;
    const h = stageSizeRef.current.h || baseH;
    return { cx: w / 2, cy: h / 2, w, h };
  };

  const handleTouchStart = useCallback((evt: GestureResponderEvent) => {
    const touches = evt.nativeEvent.touches;
    const st = stateRef.current;
    if (touches.length >= 2) {
      const { cx, cy } = getStageMetrics();
      const p0 = toLocalPoint(touches[0]);
      const p1 = toLocalPoint(touches[1]);
      const mid = getTouchMidpoint(p0, p1, cx, cy);
      const dist = getTouchDistance(p0, p1);
      st.pinchAnchor = {
        startDist: Math.max(dist, 1),
        startScale: st.scale,
        startTx: st.tx,
        startTy: st.ty,
        startMidX: mid.x,
        startMidY: mid.y,
      };
      st.wasMultiTouch = true;
      st.moved = true;
      st.lastTapAt = 0;
    } else if (touches.length === 1) {
      const p0 = toLocalPoint(touches[0]);
      st.pinchAnchor = null;
      st.wasMultiTouch = false;
      st.moved = false;
      st.panStartX = touches[0].pageX;
      st.panStartY = touches[0].pageY;
      st.tapLocalX = p0.pageX;
      st.tapLocalY = p0.pageY;
      st.panStartTx = st.tx;
      st.panStartTy = st.ty;
    }
  }, []);

  const handleTouchMove = useCallback(
    (evt: GestureResponderEvent) => {
      const touches = evt.nativeEvent.touches;
      const st = stateRef.current;
      const { cx, cy, w, h } = getStageMetrics();

      if (touches.length >= 2) {
        const p0 = toLocalPoint(touches[0]);
        const p1 = toLocalPoint(touches[1]);
        const dist = getTouchDistance(p0, p1);
        const mid = getTouchMidpoint(p0, p1, cx, cy);
        if (!st.pinchAnchor) {
          st.pinchAnchor = {
            startDist: Math.max(dist, 1),
            startScale: st.scale,
            startTx: st.tx,
            startTy: st.ty,
            startMidX: mid.x,
            startMidY: mid.y,
          };
        }
        st.wasMultiTouch = true;
        st.moved = true;
        const next = computePinchTransform(
          st.pinchAnchor,
          dist,
          mid.x,
          mid.y,
          w,
          h,
          rotationDegRef.current,
        );
        st.scale = next.scale;
        st.tx = next.tx;
        st.ty = next.ty;
        scaleAnim.setValue(next.scale);
        txAnim.setValue(next.tx);
        tyAnim.setValue(next.ty);
        const pct = Math.round(next.scale * 100);
        if (pct !== st.lastReportedPct) {
          st.lastReportedPct = pct;
          onScaleChange?.(next.scale);
        }
        notifyDirty(Math.abs(next.scale - 1) > 0.04 || Math.abs(next.tx) > 4 || Math.abs(next.ty) > 4);
      } else if (touches.length === 1) {
        const t = touches[0];
        if (st.pinchAnchor) {
          // Seamless 2-finger -> 1-finger handoff
          st.pinchAnchor = null;
          st.panStartX = t.pageX;
          st.panStartY = t.pageY;
          st.panStartTx = st.tx;
          st.panStartTy = st.ty;
          return;
        }
        const rawDx = t.pageX - st.panStartX;
        const rawDy = t.pageY - st.panStartY;
        if (Math.hypot(rawDx, rawDy) > 6) {
          st.moved = true;
        }
        if (st.scale <= 1.02) {
          // Gentle rubber-band resistance at 1x, springs cleanly back on release
          const dampTx = rawDx * 0.28;
          const dampTy = rawDy * 0.28;
          st.tx = dampTx;
          st.ty = dampTy;
          txAnim.setValue(dampTx);
          tyAnim.setValue(dampTy);
        } else {
          const clamped = clampImagePan(
            st.panStartTx + rawDx,
            st.panStartTy + rawDy,
            st.scale,
            w,
            h,
            72,
            rotationDegRef.current,
          );
          st.tx = clamped.tx;
          st.ty = clamped.ty;
          txAnim.setValue(clamped.tx);
          tyAnim.setValue(clamped.ty);
          notifyDirty(true);
        }
      }
    },
    [scaleAnim, txAnim, tyAnim, notifyDirty, onScaleChange],
  );

  const handleTouchEnd = useCallback(
    (evt: GestureResponderEvent) => {
      const touches = evt.nativeEvent.touches;
      const st = stateRef.current;
      const { cx, cy, w, h } = getStageMetrics();

      if (touches.length >= 2) {
        const p0 = toLocalPoint(touches[0]);
        const p1 = toLocalPoint(touches[1]);
        const dist = getTouchDistance(p0, p1);
        const mid = getTouchMidpoint(p0, p1, cx, cy);
        st.pinchAnchor = {
          startDist: Math.max(dist, 1),
          startScale: st.scale,
          startTx: st.tx,
          startTy: st.ty,
          startMidX: mid.x,
          startMidY: mid.y,
        };
        return;
      }

      if (touches.length === 1) {
        // One finger still down after pinch: re-anchor single-finger pan cleanly
        st.pinchAnchor = null;
        st.panStartX = touches[0].pageX;
        st.panStartY = touches[0].pageY;
        st.panStartTx = st.tx;
        st.panStartTy = st.ty;
        return;
      }

      // All fingers lifted
      st.pinchAnchor = null;

      if (st.scale < 1.02) {
        if (Math.abs(st.scale - 1) > 0.005 || Math.abs(st.tx) > 1 || Math.abs(st.ty) > 1) {
          springTo(1, 0, 0);
        } else {
          notifyDirty(false);
          st.lastReportedPct = 100;
          onScaleChange?.(1);
        }
      } else {
        const settled = clampImagePan(st.tx, st.ty, st.scale, w, h, 0, rotationDegRef.current);
        if (Math.abs(settled.tx - st.tx) > 1 || Math.abs(settled.ty - st.ty) > 1) {
          springTo(st.scale, settled.tx, settled.ty);
        } else {
          st.lastReportedPct = Math.round(st.scale * 100);
          onScaleChange?.(st.scale);
        }
      }

      // Double-tap focal zoom (1x <-> 2.5x right at the tapped point)
      if (!st.wasMultiTouch && !st.moved) {
        const now = Date.now();
        if (now - st.lastTapAt < 280) {
          st.lastTapAt = 0;
          const next = computeDoubleTapTransform(
            st.scale,
            st.tapLocalX - cx,
            st.tapLocalY - cy,
            w,
            h,
            undefined,
            rotationDegRef.current,
          );
          springTo(next.scale, next.tx, next.ty);
        } else {
          st.lastTapAt = now;
        }
      }
    },
    [springTo, notifyDirty, onScaleChange],
  );

  const rotateStr = rotAnim.interpolate({
    inputRange: [-3600, 3600],
    outputRange: ['-3600deg', '3600deg'],
  });

  return (
    <View
      collapsable={false}
      onLayout={e => {
        const { width, height } = e.nativeEvent.layout;
        if (width > 0 && height > 0) {
          stageSizeRef.current = { w: width, h: height };
        }
      }}
      style={styles.imgStage}
      onStartShouldSetResponder={() => true}
      onMoveShouldSetResponder={() => true}
      onResponderTerminationRequest={() => false}
      onTouchStart={handleTouchStart}
      onTouchMove={handleTouchMove}
      onTouchEnd={handleTouchEnd}
      onTouchCancel={handleTouchEnd}
    >
      <Animated.View
        pointerEvents="none"
        style={{
          width: baseW - 16,
          height: baseH,
          alignItems: 'center',
          justifyContent: 'center',
          transform: [
            { translateX: txAnim },
            { translateY: tyAnim },
            { scale: scaleAnim },
            { rotate: rotateStr },
          ],
        }}
      >
        <Image
          source={{ uri }}
          style={{ width: baseW - 20, height: baseH - 16 }}
          resizeMode="contain"
          onError={onImageError}
        />
      </Animated.View>
    </View>
  );
}

export function FilePreviewModal({ theme }: { theme: ThemePalette }) {
  const { activePreview, closePreview, retryActivePreview, retryActiveImageWithProxy } = usePreview();
  const [viewMode, setViewMode] = useState<'render' | 'source'>('render');
  const [rotationDeg, setRotationDeg] = useState(0);
  const [resetSignal, setResetSignal] = useState(0);
  const [zoomAction, setZoomAction] = useState({ seq: 0, factor: 1 });
  const [imgScale, setImgScale] = useState(1);
  const insets = useSafeAreaInsets();
  const [imgDirty, setImgDirty] = useState(false);
  const [exportBusy, setExportBusy] = useState(false);
  const [toastMsg, setToastMsg] = useState('');
  const [sourceCopied, setSourceCopied] = useState(false);
  const toastTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const copyTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const exportSeqRef = useRef(0);
  const activeExportIdRef = useRef(0);
  const mountedRef = useRef(true);
  const previewGenRef = useRef(0);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      previewGenRef.current += 1;
      activeExportIdRef.current = 0;
      if (toastTimerRef.current) {
        clearTimeout(toastTimerRef.current);
        toastTimerRef.current = null;
      }
      if (copyTimerRef.current) {
        clearTimeout(copyTimerRef.current);
        copyTimerRef.current = null;
      }
    };
  }, []);

  useEffect(() => {
    previewGenRef.current += 1;
    activeExportIdRef.current = 0;
    setViewMode('render');
    setRotationDeg(0);
    setResetSignal(0);
    setZoomAction({ seq: 0, factor: 1 });
    setImgScale(1);
    setImgDirty(false);
    setExportBusy(false);
    setToastMsg('');
    setSourceCopied(false);
    if (toastTimerRef.current) {
      clearTimeout(toastTimerRef.current);
      toastTimerRef.current = null;
    }
    if (copyTimerRef.current) {
      clearTimeout(copyTimerRef.current);
      copyTimerRef.current = null;
    }
  }, [
    activePreview,
    activePreview?.sourceTarget,
    activePreview?.payload?.dataUrl,
    activePreview?.title,
    activePreview?.subtitle,
  ]);

  const showToast = (msg: string) => {
    if (!mountedRef.current) return;
    setToastMsg(msg);
    if (toastTimerRef.current) clearTimeout(toastTimerRef.current);
    toastTimerRef.current = setTimeout(() => {
      toastTimerRef.current = null;
      if (!mountedRef.current) return;
      setToastMsg(cur => (cur === msg ? '' : cur));
    }, 2600);
  };

  const payloadContent = activePreview?.payload?.content || '';
  const sourceFileHint =
    activePreview?.payload?.localPath ||
    activePreview?.payload?.name ||
    activePreview?.title ||
    '';
  const sourceLang = useMemo(() => {
    const byPath =
      typeof detectCodeLangFromPath === 'function' ? detectCodeLangFromPath(sourceFileHint) : '';
    if (byPath) return byPath;
    if (activePreview?.payload?.kind === 'html') return 'markup';
    if (activePreview?.payload?.kind === 'markdown') return 'markdown';
    return '';
  }, [sourceFileHint, activePreview?.payload?.kind]);

  const codeLinesInfo = useMemo(() => {
    const allLines = payloadContent.split('\n');
    const lineTruncated = allLines.length > 1200;
    const cappedLines = lineTruncated ? allLines.slice(0, 1200) : allLines;
    const hl =
      typeof createCodeHighlighter === 'function' ? createCodeHighlighter(sourceLang) : null;
    const tokenizedLines: Array<{ lineNo: number; raw: string; spans?: SyntaxSpan[] }> =
      cappedLines.map((raw, idx) => ({
        lineNo: idx + 1,
        raw,
        spans: hl && hl.lang ? hl.tokenizeLine(raw) : undefined,
      }));
    return {
      total: allLines.length,
      lineTruncated,
      tokenizedLines,
      detectedLang: hl?.lang || '',
    };
  }, [payloadContent, sourceLang]);

  const gutterWidth = codeLinesInfo.total >= 1000 ? 44 : 36;
  const colorMode: 'dark' | 'light' = theme.mode === 'light' ? 'light' : 'dark';

  const renderCodeLine = useCallback(
    ({ item }: { item: { lineNo: number; raw: string; spans?: SyntaxSpan[] } }) => (
      <View style={styles.codeRow}>
        <Text
          style={[
            styles.lnNum,
            {
              width: gutterWidth,
              color: theme.text3,
              borderRightColor: theme.border,
            },
          ]}
        >
          {item.lineNo}
        </Text>
        <Text style={[styles.codeTxt, { color: theme.codeBlockText }]} selectable>
          {item.spans && item.spans.length > 0 && typeof getSyntaxTokenColor === 'function'
            ? item.spans.map((sp, si) =>
                sp.kind ? (
                  <Text key={si} style={getSyntaxTokenColor(sp.kind, colorMode)}>
                    {sp.text}
                  </Text>
                ) : (
                  sp.text
                ),
              )
            : item.raw || ' '}
        </Text>
      </View>
    ),
    [gutterWidth, theme.text3, theme.border, theme.codeBlockText, colorMode],
  );

  const handleCopySource = useCallback(() => {
    if (!payloadContent) return;
    if (typeof Clipboard !== 'undefined' && typeof Clipboard.setString === 'function') {
      Clipboard.setString(payloadContent);
    }
    if (typeof Haptics?.selectionAsync === 'function') {
      Haptics.selectionAsync().catch(() => {});
    }
    setSourceCopied(true);
    if (copyTimerRef.current) clearTimeout(copyTimerRef.current);
    copyTimerRef.current = setTimeout(() => {
      copyTimerRef.current = null;
      if (mountedRef.current) setSourceCopied(false);
    }, 1500);
  }, [payloadContent]);

  if (!activePreview) return null;

  const { title, subtitle, loading, loadingText, error, payload } = activePreview;
  const isMermaidPreview = Boolean(payload?.name && payload.name.includes('Mermaid'));
  const canToggleSource =
    payload?.kind === 'html' ||
    payload?.kind === 'markdown' ||
    /\.(?:mmd|mermaid)$/i.test(payload?.name || '');

  const isSvgWebView = Boolean(
    payload?.kind === 'image' &&
      payload.dataUrl &&
      (/^data:image\/svg\+xml/i.test(payload.dataUrl) ||
        /\.svg(?:[?#]|$)/i.test(payload.name || payload.localPath || '')) &&
      NativeWebView,
  );

  const canExport = Boolean(
    payload &&
      (payload.dataUrl || payload.dataBase64 || typeof payload.content === 'string'),
  );

  const handleSave = async () => {
    if (!payload || activeExportIdRef.current !== 0) return;
    const opId = ++exportSeqRef.current;
    activeExportIdRef.current = opId;
    const gen = previewGenRef.current;
    setExportBusy(true);
    Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
    try {
      const msg = await savePreviewPayloadLocally(payload, title);
      if (!mountedRef.current || previewGenRef.current !== gen) return;
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      showToast(msg);
    } catch (e) {
      if (!mountedRef.current || previewGenRef.current !== gen) return;
      const msg = e instanceof Error ? e.message : String(e);
      if (!msg.includes('取消')) {
        Alert.alert('保存失败', msg);
      }
    } finally {
      if (activeExportIdRef.current === opId) {
        activeExportIdRef.current = 0;
      }
      if (mountedRef.current && previewGenRef.current === gen) {
        setExportBusy(false);
      }
    }
  };

  const handleShare = async () => {
    if (!payload || activeExportIdRef.current !== 0) return;
    const opId = ++exportSeqRef.current;
    activeExportIdRef.current = opId;
    const gen = previewGenRef.current;
    setExportBusy(true);
    Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
    try {
      await sharePreviewPayload(payload, title);
    } catch (e) {
      if (!mountedRef.current || previewGenRef.current !== gen) return;
      Alert.alert('分享失败', e instanceof Error ? e.message : String(e));
    } finally {
      if (activeExportIdRef.current === opId) {
        activeExportIdRef.current = 0;
      }
      if (mountedRef.current && previewGenRef.current === gen) {
        setExportBusy(false);
      }
    }
  };

  return (
    <OverlayPortal visible={Boolean(activePreview)} zIndex={300} onRequestClose={closePreview}>
      <View style={[styles.root, { backgroundColor: theme.bg }]}>
        <SafeAreaView style={styles.safe} edges={['top', 'bottom']}>
          {/* Top Bar */}
          <View style={[styles.nav, { borderBottomColor: theme.border }]}>
            <Pressable
              accessibilityLabel="关闭预览"
              onPress={closePreview}
              hitSlop={10}
              style={[styles.closeCircle, { backgroundColor: theme.sub, borderColor: theme.border }]}
            >
              <Ionicons name="close" size={18} color={theme.text1} />
            </Pressable>

            <View style={styles.titleCol}>
              <Text style={[styles.title, { color: theme.text1 }]} numberOfLines={1}>
                {title}
              </Text>
              {subtitle ? (
                <Text style={[styles.subtitle, { color: theme.text3 }]} numberOfLines={1}>
                  {subtitle}
                  {payload?.size ? ` · ${formatFileSize(payload.size)}` : ''}
                </Text>
              ) : null}
            </View>

            {canToggleSource ? (
              <Pressable
                onPress={() => setViewMode(m => (m === 'render' ? 'source' : 'render'))}
                hitSlop={8}
              >
                <GlassSurface theme={theme} blur={false} radius={RADIUS.pill}>
                  <View style={styles.modePill}>
                    <Ionicons
                      name={viewMode === 'render' ? 'code-slash-outline' : 'eye-outline'}
                      size={14}
                      color={theme.accent}
                    />
                    <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '700' }}>
                      {viewMode === 'render' ? '源码' : '预览'}
                    </Text>
                  </View>
                </GlassSurface>
              </Pressable>
            ) : (
              <View style={{ width: 34 }} />
            )}
          </View>

          {/* Content Area */}
          {loading ? (
            <View style={styles.center}>
              <ActivityIndicator size="large" color={theme.accent} />
              <Text style={{ color: theme.text3, fontSize: 13.5, marginTop: 12 }}>
                {loadingText || '正在从桌面端安全读取文件…'}
              </Text>
            </View>
          ) : error ? (
            <View style={styles.center}>
              <View style={[styles.errIcon, { backgroundColor: theme.errSoft }]}>
                <Ionicons name="alert-circle-outline" size={28} color={theme.err} />
              </View>
              <Text style={[styles.errTxt, { color: theme.text2 }]}>{error}</Text>
              {activePreview.sourceTarget ? (
                <Pressable
                  accessibilityLabel="重试加载"
                  onPress={() => {
                    Haptics.selectionAsync().catch(() => {});
                    retryActivePreview();
                  }}
                  style={[
                    styles.retryBtn,
                    { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                  ]}
                >
                  <Ionicons name="refresh-outline" size={15} color={theme.accent} />
                  <Text style={{ color: theme.accent, fontSize: 13, fontWeight: '700' }}>重试</Text>
                </Pressable>
              ) : null}
            </View>
          ) : !payload ? (
            <View style={styles.center}>
              <Text style={{ color: theme.text3, fontSize: 13.5 }}>暂无可预览内容</Text>
            </View>
          ) : payload.kind === 'image' && payload.dataUrl ? (
            <View style={styles.flex1}>
              {isSvgWebView && NativeWebView ? (
                <NativeWebView
                  source={{
                    html: buildSvgPreviewHtml(payload.dataUrl, theme.bg),
                  }}
                  originWhitelist={['*']}
                  javaScriptEnabled={false}
                  scalesPageToFit
                  setBuiltInZoomControls
                  setDisplayZoomControls={false}
                  style={[styles.webview, { backgroundColor: theme.bg }]}
                />
              ) : (
                <InteractiveImageCanvas
                  uri={payload.dataUrl}
                  rotationDeg={rotationDeg}
                  resetSignal={resetSignal}
                  zoomAction={zoomAction}
                  onTransformDirty={setImgDirty}
                  onScaleChange={setImgScale}
                  onImageError={retryActiveImageWithProxy}
                />
              )}
            </View>
          ) : payload.kind === 'html' && viewMode === 'render' ? (
            <View style={styles.flex1}>
              {payload.truncated && (
                <View style={[styles.truncBar, { backgroundColor: theme.warnSoft }]}>
                  <Text style={{ color: theme.warn, fontSize: 12 }}>
                    HTML 体积较大，已截取前 1.5 MB 进行预览
                  </Text>
                </View>
              )}
              {Platform.OS === 'web' ? (
                <View style={styles.flex1}>
                  {React.createElement('iframe', {
                    srcDoc: injectResponsiveViewport(payload.content || ''),
                    sandbox: 'allow-scripts',
                    style: {
                      width: '100%',
                      height: '100%',
                      border: 'none',
                      backgroundColor: isMermaidPreview ? theme.mermaid.bg : '#FFFFFF',
                    },
                  })}
                </View>
              ) : NativeWebView ? (
                <NativeWebView
                  source={{
                    html: injectResponsiveViewport(payload.content || ''),
                    baseUrl: isMermaidPreview
                      ? Platform.OS === 'android'
                        ? 'file:///android_asset/'
                        : Platform.OS === 'ios' && IOS_BUNDLE_DIR
                          ? IOS_BUNDLE_DIR
                          : ''
                      : '',
                  }}
                  originWhitelist={['*']}
                  javaScriptEnabled
                  domStorageEnabled
                  allowFileAccess={isMermaidPreview}
                  allowingReadAccessToURL={
                    isMermaidPreview && Platform.OS === 'ios' && IOS_BUNDLE_DIR ? IOS_BUNDLE_DIR : undefined
                  }
                  scalesPageToFit
                  setBuiltInZoomControls
                  setDisplayZoomControls={false}
                  style={[
                    styles.webview,
                    { backgroundColor: isMermaidPreview ? theme.mermaid.bg : '#FFFFFF' },
                  ]}
                />
              ) : (
                <ScrollView contentContainerStyle={styles.padBody}>
                  <Text style={{ color: theme.warn, fontSize: 13, marginBottom: 10 }}>
                    当前运行环境未加载 WebView，已切换源码视图：
                  </Text>
                  <Text style={[styles.codeTxt, { color: theme.text2 }]} selectable>
                    {payload.content || ''}
                  </Text>
                </ScrollView>
              )}
            </View>
          ) : payload.kind === 'markdown' && viewMode === 'render' ? (
            <ScrollView contentContainerStyle={styles.padBody} showsVerticalScrollIndicator={false}>
              {payload.truncated && (
                <View style={[styles.truncBar, { backgroundColor: theme.warnSoft, marginBottom: 12 }]}>
                  <Text style={{ color: theme.warn, fontSize: 12 }}>文件较大，仅展示前 512 KB</Text>
                </View>
              )}
              <MarkdownView
                theme={theme}
                content={payload.content || ''}
                taskId={activePreview.taskId}
                baseDir={getParentDir(payload.localPath) || activePreview.baseDir}
              />
            </ScrollView>
          ) : /\.(?:mmd|mermaid)$/i.test(payload.name || '') && viewMode === 'render' ? (
            <ScrollView contentContainerStyle={styles.padBody} showsVerticalScrollIndicator={false}>
              <MermaidBlock theme={theme} code={payload.content || ''} />
            </ScrollView>
          ) : payload.kind === 'diff' ? (
            <ScrollView contentContainerStyle={styles.padBody} showsVerticalScrollIndicator={false}>
              <DiffCodeView
                theme={theme}
                diff={payload.content || ''}
                filePath={payload.localPath || payload.name}
                maxLines={500}
              />
            </ScrollView>
          ) : payload.kind === 'binary' ? (
            <View style={styles.center}>
              <View style={[styles.errIcon, { backgroundColor: theme.sub }]}>
                <Ionicons name="document-outline" size={28} color={theme.text2} />
              </View>
              <Text style={{ color: theme.text1, fontSize: 15, fontWeight: '700', marginTop: 10 }}>
                {payload.name}
              </Text>
              <Text style={{ color: theme.text3, fontSize: 12.5, marginTop: 4 }}>
                {payload.mimeType || '二进制文件'}
                {payload.size ? ` · ${formatFileSize(payload.size)}` : ''}
              </Text>
              <Text style={{ color: theme.text3, fontSize: 12, marginTop: 8, textAlign: 'center', paddingHorizontal: 28 }}>
                {payload.dataBase64
                  ? '可点击下方「保存本地」或「分享」用手机其他应用打开查看'
                  : '该文件超过 2.2 MB 移动端直传上限，请在桌面端打开查看'}
              </Text>
            </View>
          ) : (() => {
            const { total, lineTruncated, tokenizedLines, detectedLang } = codeLinesInfo;
            const extMatch = (payload.name || '').match(/\.([A-Za-z0-9]+)$/);
            const langLabel = extMatch?.[1]?.toLowerCase() || detectedLang || 'text';
            const headerEl =
              payload.truncated || lineTruncated ? (
                <View>
                  {payload.truncated && (
                    <View style={[styles.truncBar, { backgroundColor: theme.warnSoft }]}>
                      <Text style={{ color: theme.warn, fontSize: 12 }}>文件较大，仅展示前 512 KB</Text>
                    </View>
                  )}
                  {lineTruncated && (
                    <View style={[styles.truncBar, { backgroundColor: theme.warnSoft }]}>
                      <Text style={{ color: theme.warn, fontSize: 12 }}>
                        共 {total} 行，仅展示前 1200 行，可通过下方「保存本地」或「分享」查看完整内容
                      </Text>
                    </View>
                  )}
                </View>
              ) : null;

            return (
              <View style={[styles.flex1, { backgroundColor: theme.codeBlockBg }]}>
                {/* Compact code viewer bar: language badge + line count + copy */}
                <View
                  style={[
                    styles.sourceBar,
                    { backgroundColor: theme.sub, borderBottomColor: theme.border },
                  ]}
                >
                  <View style={styles.sourceBarLeft}>
                    <Text style={[styles.sourceLangBadge, { color: theme.accent }]}>
                      {langLabel}
                    </Text>
                    <Text style={[styles.sourceMetaTxt, { color: theme.text3 }]}>
                      {`${total} 行`}
                    </Text>
                  </View>
                  <Pressable
                    accessibilityLabel="复制源码"
                    onPress={handleCopySource}
                    style={({ pressed }) => [
                      styles.sourceCopyBtn,
                      {
                        backgroundColor: sourceCopied ? theme.okSoft : theme.card,
                        borderColor: sourceCopied ? theme.okBorder : theme.border,
                        opacity: pressed ? 0.72 : 1,
                      },
                    ]}
                    hitSlop={6}
                  >
                    <Ionicons
                      name={sourceCopied ? 'checkmark-outline' : 'copy-outline'}
                      size={12.5}
                      color={sourceCopied ? theme.ok : theme.text2}
                    />
                    <Text
                      style={{
                        color: sourceCopied ? theme.ok : theme.text2,
                        fontSize: 11.5,
                        fontWeight: '600',
                      }}
                    >
                      {sourceCopied ? '已复制' : '复制'}
                    </Text>
                  </Pressable>
                </View>

                {headerEl}

                {tokenizedLines.length > 80 ? (
                  <ScrollView
                    horizontal
                    nestedScrollEnabled
                    showsHorizontalScrollIndicator
                    persistentScrollbar
                    style={styles.flex1}
                    contentContainerStyle={{ minWidth: '100%' }}
                  >
                    <FlatList
                      style={styles.flex1}
                      data={tokenizedLines}
                      keyExtractor={item => String(item.lineNo)}
                      renderItem={renderCodeLine}
                      initialNumToRender={40}
                      windowSize={5}
                      maxToRenderPerBatch={40}
                      nestedScrollEnabled
                      showsVerticalScrollIndicator
                      contentContainerStyle={styles.codeWrap}
                    />
                  </ScrollView>
                ) : (
                  <ScrollView
                    style={styles.flex1}
                    showsVerticalScrollIndicator
                    nestedScrollEnabled
                  >
                    <ScrollView
                      horizontal
                      nestedScrollEnabled
                      showsHorizontalScrollIndicator
                      persistentScrollbar
                      contentContainerStyle={{ minWidth: '100%' }}
                    >
                      <View style={styles.codeWrap}>
                        {tokenizedLines.map(item => (
                          <View key={item.lineNo} style={styles.codeRow}>
                            <Text
                              style={[
                                styles.lnNum,
                                {
                                  width: gutterWidth,
                                  color: theme.text3,
                                  borderRightColor: theme.border,
                                },
                              ]}
                            >
                              {item.lineNo}
                            </Text>
                            <Text
                              style={[styles.codeTxt, { color: theme.codeBlockText }]}
                              selectable
                            >
                              {item.spans &&
                              item.spans.length > 0 &&
                              typeof getSyntaxTokenColor === 'function'
                                ? item.spans.map((sp, si) =>
                                    sp.kind ? (
                                      <Text
                                        key={si}
                                        style={getSyntaxTokenColor(sp.kind, colorMode)}
                                      >
                                        {sp.text}
                                      </Text>
                                    ) : (
                                      sp.text
                                    ),
                                  )
                                : item.raw || ' '}
                            </Text>
                          </View>
                        ))}
                      </View>
                    </ScrollView>
                  </ScrollView>
                )}
              </View>
            );
          })()}

          {/* Toast feedback banner */}
          {toastMsg ? (
            <View style={styles.toastWrap} pointerEvents="none">
              <View style={[styles.toastPill, { backgroundColor: theme.glassBgStrong, borderColor: theme.ok }]}>
                <Ionicons name="checkmark-circle" size={15} color={theme.ok} />
                <Text style={{ color: theme.text1, fontSize: 12.5, fontWeight: '600' }}>{toastMsg}</Text>
              </View>
            </View>
          ) : null}

          {/* Bottom Toolbar: Desktop-Aligned Image Zoom/Rotate/Reset + Save Locally + Share */}
          {!loading && !error && payload && ((payload.kind === 'image' && !isSvgWebView) || canExport) && (
            <View
              style={[
                styles.footBar,
                {
                  borderTopColor: theme.border,
                  paddingBottom: Math.max(insets.bottom, 12) + 4,
                  gap: 8,
                },
              ]}
            >
              {payload.kind === 'image' && !isSvgWebView && (
                <GlassSurface theme={theme} strong blur={false} radius={RADIUS.pill}>
                  <View style={styles.imgCtrlRow}>
                    <Pressable
                      accessibilityLabel="缩小图片"
                      onPress={() => {
                        Haptics.selectionAsync().catch(() => {});
                        setZoomAction(prev => ({ seq: prev.seq + 1, factor: 1 / 1.35 }));
                      }}
                      style={styles.imgCtrlBtn}
                    >
                      <Ionicons name="remove-circle-outline" size={18} color={theme.text1} />
                    </Pressable>
                    <Pressable
                      accessibilityLabel="重置缩放"
                      onPress={() => {
                        Haptics.selectionAsync().catch(() => {});
                        setRotationDeg(0);
                        setResetSignal(n => n + 1);
                      }}
                      style={styles.imgZoomBadge}
                    >
                      <Text style={{ color: theme.text1, fontSize: 12, fontWeight: '700', fontVariant: ['tabular-nums'] }}>
                        {Math.round(imgScale * 100)}%
                      </Text>
                    </Pressable>
                    <Pressable
                      accessibilityLabel="放大图片"
                      onPress={() => {
                        Haptics.selectionAsync().catch(() => {});
                        setZoomAction(prev => ({ seq: prev.seq + 1, factor: 1.35 }));
                      }}
                      style={styles.imgCtrlBtn}
                    >
                      <Ionicons name="add-circle-outline" size={18} color={theme.text1} />
                    </Pressable>
                    <View style={[styles.imgCtrlSep, { backgroundColor: theme.border }]} />
                    <Pressable
                      accessibilityLabel="逆时针旋转90度"
                      onPress={() => {
                        Haptics.selectionAsync().catch(() => {});
                        setRotationDeg(d => d - 90);
                      }}
                      style={styles.imgCtrlBtn}
                    >
                      <Ionicons name="arrow-undo-outline" size={17} color={theme.text1} />
                    </Pressable>
                    <Pressable
                      accessibilityLabel="顺时针旋转90度"
                      onPress={() => {
                        Haptics.selectionAsync().catch(() => {});
                        setRotationDeg(d => d + 90);
                      }}
                      style={styles.imgCtrlBtn}
                    >
                      <Ionicons name="arrow-redo-outline" size={17} color={theme.text1} />
                    </Pressable>
                    {(imgDirty || rotationDeg % 360 !== 0) && (
                      <Pressable
                        accessibilityLabel="恢复原状"
                        onPress={() => {
                          Haptics.selectionAsync().catch(() => {});
                          setRotationDeg(0);
                          setResetSignal(n => n + 1);
                        }}
                        style={[styles.imgResetPill, { backgroundColor: theme.accentSoft }]}
                      >
                        <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700' }}>复位</Text>
                      </Pressable>
                    )}
                  </View>
                </GlassSurface>
              )}
              {canExport && (
                <GlassSurface theme={theme} strong blur={false} radius={RADIUS.pill}>
                  <View style={styles.footRow}>
                    <Pressable
                      disabled={exportBusy}
                      onPress={() => void handleSave()}
                      style={[styles.footBtn, { opacity: exportBusy ? 0.45 : 1 }]}
                    >
                      <Ionicons name="download-outline" size={16} color={theme.accent} />
                      <Text style={[styles.footLbl, { color: theme.text1 }]}>
                        {payload.kind === 'image' ? '保存相册' : '保存本地'}
                      </Text>
                    </Pressable>
                    <Pressable
                      disabled={exportBusy}
                      onPress={() => void handleShare()}
                      style={[styles.footBtn, { opacity: exportBusy ? 0.45 : 1 }]}
                    >
                      <Ionicons name="share-outline" size={16} color={theme.text1} />
                      <Text style={[styles.footLbl, { color: theme.text1 }]}>分享</Text>
                    </Pressable>
                  </View>
                </GlassSurface>
              )}
            </View>
          )}
        </SafeAreaView>
      </View>
    </OverlayPortal>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1 },
  safe: { flex: 1 },
  flex1: { flex: 1 },
  nav: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    paddingHorizontal: 14,
    paddingVertical: 10,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  closeCircle: {
    width: 34,
    height: 34,
    borderRadius: 17,
    alignItems: 'center',
    justifyContent: 'center',
  },
  modePill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 10,
    paddingVertical: 6,
  },
  titleCol: { flex: 1, alignItems: 'center' },
  title: { fontSize: 14.5, fontWeight: '700' },
  subtitle: { fontSize: 11, marginTop: 1 },
  center: {
    flex: 1,
    alignItems: 'center',
    justifyContent: 'center',
    padding: 28,
  },
  errIcon: {
    width: 54,
    height: 54,
    borderRadius: 27,
    alignItems: 'center',
    justifyContent: 'center',
    marginBottom: 10,
  },
  errTxt: { fontSize: 13.5, lineHeight: 20, textAlign: 'center' },
  retryBtn: {
    marginTop: 16,
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 18,
    paddingVertical: 9,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  imgStage: {
    flex: 1,
    alignItems: 'center',
    justifyContent: 'center',
    overflow: 'hidden',
  },
  webview: { flex: 1, backgroundColor: '#FFFFFF' },
  padBody: { padding: 16, paddingBottom: 40 },
  truncBar: { paddingHorizontal: 14, paddingVertical: 7 },
  sourceBar: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 12,
    paddingVertical: 6,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  sourceBarLeft: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
  },
  sourceLangBadge: {
    fontFamily: MONO,
    fontSize: 11.5,
    fontWeight: '700',
    textTransform: 'lowercase',
  },
  sourceMetaTxt: {
    fontSize: 11,
    fontVariant: ['tabular-nums'],
  },
  sourceCopyBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 9,
    paddingVertical: 3.5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  sourceMoreBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 5,
    paddingVertical: 11,
    paddingHorizontal: 14,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  codeWrap: { paddingVertical: 10, paddingRight: 18, minWidth: '100%' },
  codeRow: { flexDirection: 'row', alignItems: 'flex-start' },
  lnNum: {
    width: 36,
    textAlign: 'right',
    paddingRight: 8,
    paddingLeft: 4,
    marginRight: 10,
    borderRightWidth: StyleSheet.hairlineWidth,
    fontFamily: MONO,
    fontSize: 11,
    lineHeight: 19,
    fontVariant: ['tabular-nums'],
    opacity: 0.65,
  },
  codeTxt: {
    fontFamily: MONO,
    fontSize: 12,
    lineHeight: 19,
  },
  toastWrap: {
    position: 'absolute',
    bottom: 82,
    left: 20,
    right: 20,
    alignItems: 'center',
  },
  toastPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 14,
    paddingVertical: 8,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  footBar: {
    paddingHorizontal: 16,
    paddingTop: 8,
    paddingBottom: 10,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  footRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-around',
    paddingVertical: 6,
    paddingHorizontal: 6,
  },
  footBtn: {
    flex: 1,
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 5,
    paddingVertical: 7,
  },
  footLbl: {
    fontSize: 12.5,
    fontWeight: '600',
  },
  imgCtrlRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 4,
    paddingVertical: 5,
    paddingHorizontal: 10,
  },
  imgCtrlBtn: {
    width: 36,
    height: 32,
    borderRadius: 16,
    alignItems: 'center',
    justifyContent: 'center',
  },
  imgZoomBadge: {
    minWidth: 46,
    height: 28,
    alignItems: 'center',
    justifyContent: 'center',
    paddingHorizontal: 6,
  },
  imgCtrlSep: {
    width: 1,
    height: 16,
    marginHorizontal: 4,
  },
  imgResetPill: {
    paddingHorizontal: 10,
    paddingVertical: 5,
    borderRadius: 12,
    marginLeft: 2,
  },
});
