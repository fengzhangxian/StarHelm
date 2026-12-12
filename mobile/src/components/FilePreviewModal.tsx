import React, { useEffect, useRef, useState } from 'react';
import {
  ActivityIndicator,
  Alert,
  Animated,
  Dimensions,
  Image,
  Modal,
  PanResponder,
  Platform,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  View,
} from 'react-native';
import { SafeAreaView } from 'react-native-safe-area-context';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { usePreview } from '../context/PreviewContext';
import { GlassSurface } from './LiquidGlass';
import { MarkdownView } from './MarkdownView';
import { MermaidBlock } from './MermaidBlock';
import { DiffCodeView } from './AgentOutputView';
import { formatFileSize, getParentDir } from '../utils/fileRef';
import { savePreviewPayloadLocally, sharePreviewPayload } from '../utils/exportFile';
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
  allowUniversalAccessFromFileURLs?: boolean;
  scalesPageToFit?: boolean;
  setBuiltInZoomControls?: boolean;
  setDisplayZoomControls?: boolean;
}> | null = null;

if (Platform.OS !== 'web') {
  try {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const mod = require('react-native-webview');
    NativeWebView = mod?.WebView || mod?.default || null;
  } catch {
    NativeWebView = null;
  }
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

function touchDist(touches: ReadonlyArray<{ pageX: number; pageY: number }>): number {
  if (touches.length < 2) return 0;
  const dx = touches[0].pageX - touches[1].pageX;
  const dy = touches[0].pageY - touches[1].pageY;
  return Math.hypot(dx, dy);
}

/**
 * Native 60fps Gesture Image Viewer:
 * - Two-finger pinch zoom (1x – 5x)
 * - One-finger pan/drag when zoomed (or freely)
 * - Double-tap to toggle 1x ↔ 2.5x zoom
 * - Smooth 90° rotation + 1-tap reset
 */
function InteractiveImageCanvas({
  uri,
  rotationDeg,
  resetSignal,
  onTransformDirty,
  onImageError,
}: {
  uri: string;
  rotationDeg: number;
  resetSignal: number;
  onTransformDirty: (dirty: boolean) => void;
  onImageError?: () => void;
}) {
  const win = Dimensions.get('window');
  const baseW = win.width;
  const baseH = Math.max(320, win.height - 170);

  const scaleAnim = useRef(new Animated.Value(1)).current;
  const txAnim = useRef(new Animated.Value(0)).current;
  const tyAnim = useRef(new Animated.Value(0)).current;
  const rotAnim = useRef(new Animated.Value(0)).current;

  const stateRef = useRef({
    scale: 1,
    tx: 0,
    ty: 0,
    pinchStartDist: 0,
    pinchStartScale: 1,
    panStartX: 0,
    panStartY: 0,
    panStartTx: 0,
    panStartTy: 0,
    lastTapAt: 0,
    wasPinching: false,
  });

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
    stateRef.current.scale = 1;
    stateRef.current.tx = 0;
    stateRef.current.ty = 0;
    Animated.parallel([
      Animated.spring(scaleAnim, { toValue: 1, useNativeDriver: true, speed: 26, bounciness: 4 }),
      Animated.spring(txAnim, { toValue: 0, useNativeDriver: true, speed: 26, bounciness: 4 }),
      Animated.spring(tyAnim, { toValue: 0, useNativeDriver: true, speed: 26, bounciness: 4 }),
    ]).start();
    onTransformDirty(false);
  }, [resetSignal, scaleAnim, txAnim, tyAnim, onTransformDirty]);

  const clampPan = (tx: number, ty: number, sc: number) => {
    const maxX = (baseW * Math.max(0, sc - 1)) / 2 + 80;
    const maxY = (baseH * Math.max(0, sc - 1)) / 2 + 80;
    return {
      x: Math.max(-maxX, Math.min(maxX, tx)),
      y: Math.max(-maxY, Math.min(maxY, ty)),
    };
  };

  const pan = useRef(
    PanResponder.create({
      onStartShouldSetPanResponder: () => true,
      onMoveShouldSetPanResponder: () => true,
      onPanResponderGrant: evt => {
        const touches = evt.nativeEvent.touches;
        const st = stateRef.current;
        st.wasPinching = false;
        if (touches.length >= 2) {
          st.pinchStartDist = touchDist(touches);
          st.pinchStartScale = st.scale;
          st.wasPinching = true;
        } else if (touches.length === 1) {
          st.panStartX = touches[0].pageX;
          st.panStartY = touches[0].pageY;
          st.panStartTx = st.tx;
          st.panStartTy = st.ty;
        }
      },
      onPanResponderMove: evt => {
        const touches = evt.nativeEvent.touches;
        const st = stateRef.current;
        if (touches.length >= 2) {
          const dist = touchDist(touches);
          if (!st.pinchStartDist) {
            st.pinchStartDist = dist;
            st.pinchStartScale = st.scale;
          }
          st.wasPinching = true;
          if (st.pinchStartDist > 0) {
            const nextScale = Math.max(0.85, Math.min(5, st.pinchStartScale * (dist / st.pinchStartDist)));
            st.scale = nextScale;
            scaleAnim.setValue(nextScale);
            onTransformDirty(Math.abs(nextScale - 1) > 0.05 || Math.abs(st.tx) > 4 || Math.abs(st.ty) > 4);
          }
        } else if (touches.length === 1 && !st.wasPinching) {
          const dx = touches[0].pageX - st.panStartX;
          const dy = touches[0].pageY - st.panStartY;
          const clamped = clampPan(st.panStartTx + dx, st.panStartTy + dy, st.scale);
          st.tx = clamped.x;
          st.ty = clamped.y;
          txAnim.setValue(clamped.x);
          tyAnim.setValue(clamped.y);
          if (Math.abs(clamped.x) > 4 || Math.abs(clamped.y) > 4) {
            onTransformDirty(true);
          }
        }
      },
      onPanResponderRelease: (evt, gs) => {
        const st = stateRef.current;
        st.pinchStartDist = 0;

        // Snap back cleanly if pinched below 1x
        if (st.scale < 1) {
          st.scale = 1;
          st.tx = 0;
          st.ty = 0;
          Animated.parallel([
            Animated.spring(scaleAnim, { toValue: 1, useNativeDriver: true, speed: 26, bounciness: 4 }),
            Animated.spring(txAnim, { toValue: 0, useNativeDriver: true, speed: 26, bounciness: 4 }),
            Animated.spring(tyAnim, { toValue: 0, useNativeDriver: true, speed: 26, bounciness: 4 }),
          ]).start();
          onTransformDirty(false);
          return;
        }

        // Double-tap toggles 1x ↔ 2.5x zoom smoothly
        const moved = Math.hypot(gs.dx, gs.dy);
        if (!st.wasPinching && moved < 10) {
          const now = Date.now();
          if (now - st.lastTapAt < 280) {
            st.lastTapAt = 0;
            const nextScale = st.scale > 1.3 ? 1 : 2.5;
            st.scale = nextScale;
            if (nextScale === 1) {
              st.tx = 0;
              st.ty = 0;
            }
            Animated.parallel([
              Animated.spring(scaleAnim, { toValue: nextScale, useNativeDriver: true, speed: 26, bounciness: 4 }),
              Animated.spring(txAnim, { toValue: st.tx, useNativeDriver: true, speed: 26, bounciness: 4 }),
              Animated.spring(tyAnim, { toValue: st.ty, useNativeDriver: true, speed: 26, bounciness: 4 }),
            ]).start();
            onTransformDirty(nextScale > 1.05);
          } else {
            st.lastTapAt = now;
          }
        }
      },
    }),
  ).current;

  const rotateStr = rotAnim.interpolate({
    inputRange: [-3600, 3600],
    outputRange: ['-3600deg', '3600deg'],
  });

  return (
    <View style={styles.imgStage} {...pan.panHandlers}>
      <Animated.View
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
  const { activePreview, closePreview, retryActiveImageWithProxy } = usePreview();
  const [viewMode, setViewMode] = useState<'render' | 'source'>('render');
  const [rotationDeg, setRotationDeg] = useState(0);
  const [resetSignal, setResetSignal] = useState(0);
  const [imgDirty, setImgDirty] = useState(false);
  const [exportBusy, setExportBusy] = useState(false);
  const [toastMsg, setToastMsg] = useState('');

  useEffect(() => {
    setViewMode('render');
    setRotationDeg(0);
    setResetSignal(0);
    setImgDirty(false);
    setToastMsg('');
  }, [activePreview?.title, activePreview?.subtitle]);

  const showToast = (msg: string) => {
    setToastMsg(msg);
    setTimeout(() => {
      setToastMsg(cur => (cur === msg ? '' : cur));
    }, 2600);
  };

  if (!activePreview) return null;

  const { title, subtitle, loading, error, payload } = activePreview;
  const canToggleSource =
    payload?.kind === 'html' ||
    payload?.kind === 'markdown' ||
    /\.(?:mmd|mermaid)$/i.test(payload?.name || '');

  const canExport = Boolean(
    payload &&
      (payload.dataUrl || payload.dataBase64 || typeof payload.content === 'string'),
  );

  const handleSave = async () => {
    if (!payload || exportBusy) return;
    setExportBusy(true);
    Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
    try {
      const msg = await savePreviewPayloadLocally(payload, title);
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      showToast(msg);
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      if (!msg.includes('取消')) {
        Alert.alert('保存失败', msg);
      }
    } finally {
      setExportBusy(false);
    }
  };

  const handleShare = async () => {
    if (!payload || exportBusy) return;
    setExportBusy(true);
    Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
    try {
      await sharePreviewPayload(payload, title);
    } catch (e) {
      Alert.alert('分享失败', e instanceof Error ? e.message : String(e));
    } finally {
      setExportBusy(false);
    }
  };

  return (
    <Modal
      visible={Boolean(activePreview)}
      animationType="slide"
      presentationStyle="fullScreen"
      onRequestClose={closePreview}
    >
      <View style={[styles.root, { backgroundColor: theme.bg }]}>
        <SafeAreaView style={styles.safe} edges={['top', 'bottom']}>
          {/* Top Bar */}
          <View style={[styles.nav, { borderBottomColor: theme.border }]}>
            <Pressable onPress={closePreview} hitSlop={10}>
              <GlassSurface theme={theme} strong radius={RADIUS.pill}>
                <View style={styles.closePill}>
                  <Ionicons name="close" size={17} color={theme.text1} />
                  <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '600' }}>关闭</Text>
                </View>
              </GlassSurface>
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
                <GlassSurface theme={theme} radius={RADIUS.pill}>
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
              <View style={{ width: 64 }} />
            )}
          </View>

          {/* Content Area */}
          {loading ? (
            <View style={styles.center}>
              <ActivityIndicator size="large" color={theme.accent} />
              <Text style={{ color: theme.text3, fontSize: 13.5, marginTop: 12 }}>
                正在从桌面端安全读取文件…
              </Text>
            </View>
          ) : error ? (
            <View style={styles.center}>
              <View style={[styles.errIcon, { backgroundColor: theme.errSoft }]}>
                <Ionicons name="alert-circle-outline" size={28} color={theme.err} />
              </View>
              <Text style={[styles.errTxt, { color: theme.text2 }]}>{error}</Text>
            </View>
          ) : !payload ? (
            <View style={styles.center}>
              <Text style={{ color: theme.text3, fontSize: 13.5 }}>暂无可预览内容</Text>
            </View>
          ) : payload.kind === 'image' && payload.dataUrl ? (
            <View style={styles.flex1}>
              {(/^data:image\/svg\+xml/i.test(payload.dataUrl) ||
                /\.svg(?:[?#]|$)/i.test(payload.name || payload.localPath || '')) &&
              NativeWebView ? (
                <NativeWebView
                  source={{
                    html: `<!doctype html><html><head><meta charset="utf-8"/><meta name="viewport" content="width=device-width,initial-scale=1,maximum-scale=5,user-scalable=yes"/><style>html,body{margin:0;padding:12px;background:${theme.bg};display:flex;align-items:center;justify-content:center;min-height:100vh;box-sizing:border-box}img{max-width:100%;height:auto;display:block}</style></head><body><img id="s"/><script>document.getElementById('s').src=${JSON.stringify(payload.dataUrl)};</script></body></html>`,
                  }}
                  originWhitelist={['*']}
                  javaScriptEnabled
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
                  onTransformDirty={setImgDirty}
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
                      backgroundColor: payload.name?.includes('Mermaid') ? theme.mermaid.bg : '#FFFFFF',
                    },
                  })}
                </View>
              ) : NativeWebView ? (
                <NativeWebView
                  source={{
                    html: injectResponsiveViewport(payload.content || ''),
                    baseUrl: Platform.OS === 'android' ? 'file:///android_asset/' : '',
                  }}
                  originWhitelist={['*']}
                  javaScriptEnabled
                  domStorageEnabled
                  allowFileAccess
                  allowUniversalAccessFromFileURLs
                  scalesPageToFit
                  setBuiltInZoomControls
                  setDisplayZoomControls={false}
                  style={[
                    styles.webview,
                    { backgroundColor: payload.name?.includes('Mermaid') ? theme.mermaid.bg : '#FFFFFF' },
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
              <DiffCodeView theme={theme} diff={payload.content || ''} maxLines={500} />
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
          ) : (
            <ScrollView
              style={[styles.flex1, { backgroundColor: theme.codeBlockBg }]}
              showsVerticalScrollIndicator
            >
              {payload.truncated && (
                <View style={[styles.truncBar, { backgroundColor: theme.warnSoft }]}>
                  <Text style={{ color: theme.warn, fontSize: 12 }}>文件较大，仅展示前 512 KB</Text>
                </View>
              )}
              <ScrollView horizontal showsHorizontalScrollIndicator={false}>
                <View style={styles.codeWrap}>
                  {(payload.content || '').split('\n').slice(0, 1200).map((ln, idx) => (
                    <View key={idx} style={styles.codeRow}>
                      <Text style={[styles.lnNum, { color: theme.text3 }]}>{idx + 1}</Text>
                      <Text style={[styles.codeTxt, { color: theme.codeBlockText }]} selectable>
                        {ln || ' '}
                      </Text>
                    </View>
                  ))}
                </View>
              </ScrollView>
            </ScrollView>
          )}

          {/* Toast feedback banner */}
          {toastMsg ? (
            <View style={styles.toastWrap} pointerEvents="none">
              <View style={[styles.toastPill, { backgroundColor: theme.glassBgStrong, borderColor: theme.ok }]}>
                <Ionicons name="checkmark-circle" size={15} color={theme.ok} />
                <Text style={{ color: theme.text1, fontSize: 12.5, fontWeight: '600' }}>{toastMsg}</Text>
              </View>
            </View>
          ) : null}

          {/* Bottom Toolbar: Image Rotate/Reset + Save Locally + Share to Other Apps */}
          {!loading && !error && payload && (payload.kind === 'image' || canExport) && (
            <View style={[styles.footBar, { borderTopColor: theme.border }]}>
              <GlassSurface theme={theme} strong radius={RADIUS.pill}>
                <View style={styles.footRow}>
                  {payload.kind === 'image' && (
                    <>
                      <Pressable
                        onPress={() => {
                          Haptics.selectionAsync().catch(() => {});
                          setRotationDeg(d => d + 90);
                        }}
                        style={styles.footBtn}
                      >
                        <Ionicons name="refresh-outline" size={16} color={theme.text1} />
                        <Text style={[styles.footLbl, { color: theme.text1 }]}>旋转</Text>
                      </Pressable>
                      {(imgDirty || rotationDeg % 360 !== 0) && (
                        <Pressable
                          onPress={() => {
                            Haptics.selectionAsync().catch(() => {});
                            setRotationDeg(0);
                            setResetSignal(n => n + 1);
                          }}
                          style={styles.footBtn}
                        >
                          <Ionicons name="contract-outline" size={16} color={theme.text2} />
                          <Text style={[styles.footLbl, { color: theme.text2 }]}>复位</Text>
                        </Pressable>
                      )}
                    </>
                  )}
                  {canExport && (
                    <>
                      <Pressable
                        disabled={exportBusy}
                        onPress={() => void handleSave()}
                        style={[styles.footBtn, { opacity: exportBusy ? 0.45 : 1 }]}
                      >
                        <Ionicons name="download-outline" size={16} color={theme.accent} />
                        <Text style={[styles.footLbl, { color: theme.accent }]}>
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
                    </>
                  )}
                </View>
              </GlassSurface>
            </View>
          )}
        </SafeAreaView>
      </View>
    </Modal>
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
  closePill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3,
    paddingHorizontal: 10,
    paddingVertical: 6,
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
  imgStage: {
    flex: 1,
    alignItems: 'center',
    justifyContent: 'center',
    overflow: 'hidden',
  },
  webview: { flex: 1, backgroundColor: '#FFFFFF' },
  padBody: { padding: 16, paddingBottom: 40 },
  truncBar: { paddingHorizontal: 14, paddingVertical: 7 },
  codeWrap: { paddingVertical: 12, paddingHorizontal: 10 },
  codeRow: { flexDirection: 'row', alignItems: 'flex-start' },
  lnNum: {
    width: 40,
    textAlign: 'right',
    paddingRight: 10,
    fontFamily: MONO,
    fontSize: 11.5,
    lineHeight: 19,
    opacity: 0.6,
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
    borderWidth: 1,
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
});
